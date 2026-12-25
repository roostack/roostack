package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/usererr"
)

// Home Assistant (SPEC.md §8.7): choosing how to have it, setting it up in
// a virtual machine, and what's different about its page. Owners only, as
// it puts a computer on the home network and gives it USB devices.

// MachineServices is what the pages need of the manager for it.
type MachineServices interface {
	MachineServers(ctx context.Context) ([]manager.MachineServer, error)
	AddMachine(ctx context.Context, req manager.MachineRequest) (string, error)
	ChangeMachine(ctx context.Context, name string, req manager.MachineRequest) error
	MachineService(ctx context.Context, name string) *manager.MachineInfo
	CheckMachine(ctx context.Context, name string) (node.ExistingCheck, error)
}

// machineName is the Home Assistant that Roostack runs, or "".
func machineName(services []ServiceView) string {
	for _, sv := range services {
		if sv.Machine {
			return sv.Name
		}
	}
	return ""
}

// homeAssistantPage says how to have Home Assistant in the lab.
func (s *Server) homeAssistantPage(w http.ResponseWriter, r *http.Request) {
	data, ok := s.pageDataWithServices(w, r)
	if !ok {
		return
	}
	if name := machineName(data["Services"].([]ServiceView)); name != "" {
		data["Name"] = name
	} else {
		servers, err := s.Manager.MachineServers(r.Context())
		if err != nil {
			s.serverError(w, err)
			return
		}
		data["Servers"] = servers
		data["Can"] = len(servers) > 0 && servers[0].Can()
	}
	s.render(w, homeAssistant, data)
}

// machineForm is the form's values.
type machineForm struct {
	Host, Subdomain string
	MemoryMB        int
	USB             []string
}

func machineFormOf(r *http.Request) machineForm {
	r.ParseForm()
	mb, _ := strconv.Atoi(r.Form.Get("memory"))
	return machineForm{Host: r.Form.Get("host"), Subdomain: r.Form.Get("subdomain"), MemoryMB: mb, USB: r.Form["usb"]}
}

func (f machineForm) request() manager.MachineRequest {
	return manager.MachineRequest{Host: f.Host, MemoryMB: f.MemoryMB, USB: f.USB, Subdomain: f.Subdomain}
}

// machineUSBChoice is a USB device in the form.
type machineUSBChoice struct {
	Key, Name string
	Chosen    bool
	// Away: it's one of Home Assistant's that isn't plugged in.
	Away bool
}

// machineUSB lists the devices to choose from: those it has, then the
// others that are plugged in.
func machineUSB(s manager.MachineServer, had []instance.MachineUSB, chosen []string) []machineUSBChoice {
	var out []machineUSBChoice
	seen := map[string]bool{}
	plugged := map[string]bool{}
	for _, u := range s.USB {
		plugged[manager.USBKey(u.Device)] = true
	}
	add := func(key, name string) {
		if !seen[key] {
			seen[key] = true
			out = append(out, machineUSBChoice{Key: key, Name: name, Chosen: slices.Contains(chosen, key), Away: !plugged[key]})
		}
	}
	for _, u := range had {
		add(manager.USBKey(u.Device), u.Name)
	}
	for _, u := range s.USB {
		add(manager.USBKey(u.Device), u.Name)
	}
	return out
}

// machineMemory are the sizes offered, in MB, that a server has room for.
func machineMemory(total int64, now int) []int {
	var out []int
	for _, mb := range []int{2048, 3072, 4096, 6144, 8192, 12288, 16384} {
		if mb == now || int64(mb)<<20 <= total/2+(512<<20) {
			out = append(out, mb)
		}
	}
	return out
}

func (s *Server) machineAddPage(w http.ResponseWriter, r *http.Request) {
	f := machineFormOf(r)
	if f.MemoryMB == 0 {
		f.MemoryMB = instance.MachineMemoryDefault
	}
	if !r.Form.Has("subdomain") {
		f.Subdomain = "home"
	}
	s.renderMachineForm(w, r, f, http.StatusOK, "")
}

func (s *Server) machineChangePage(w http.ResponseWriter, r *http.Request) {
	info := s.Manager.MachineService(r.Context(), r.PathValue("name"))
	if info == nil {
		http.NotFound(w, r)
		return
	}
	f := machineForm{Host: info.Server.ID, MemoryMB: info.MemoryMB}
	for _, u := range info.USB {
		f.USB = append(f.USB, manager.USBKey(u.Device))
	}
	// The list of devices asks again as they're plugged in.
	if asked := machineFormOf(r); asked.MemoryMB != 0 {
		f.MemoryMB, f.USB = asked.MemoryMB, asked.USB
	}
	s.renderMachineForm(w, r, f, http.StatusOK, "")
}

// renderMachineForm shows the form, for a new one or (with a name in the
// path) the one that's there.
func (s *Server) renderMachineForm(w http.ResponseWriter, r *http.Request, f machineForm, status int, errMsg string) {
	data := s.pageData(r)
	var on manager.MachineServer
	var had []instance.MachineUSB
	if name := r.PathValue("name"); name != "" {
		info := s.Manager.MachineService(r.Context(), name)
		if info == nil {
			http.NotFound(w, r)
			return
		}
		data["Name"], on, had = name, info.Server, info.USB
	} else {
		servers, err := s.Manager.MachineServers(r.Context())
		if err != nil {
			s.serverError(w, err)
			return
		}
		if len(servers) == 0 || !servers[0].Can() {
			// The page before says why none can.
			redirect(w, r, "/catalog/home-assistant")
			return
		}
		on = servers[0]
		for _, sv := range servers {
			if sv.ID == f.Host && sv.Can() {
				on = sv
			}
		}
		data["Servers"] = servers
	}
	f.Host = on.ID
	data["Form"], data["Server"], data["Error"], data["Domain"] = f, on, errMsg, s.Domain
	data["Devices"], data["Memory"] = machineUSB(on, had, f.USB), machineMemory(on.Total, f.MemoryMB)
	data["Least"], data["Default"] = instance.MachineMemoryMin, instance.MachineMemoryDefault
	data["Download"], data["Disk"] = machine.Image.Size, machine.DiskSize>>20
	w.WriteHeader(status)
	s.render(w, "machine", data)
}

func (s *Server) machineAddSubmit(w http.ResponseWriter, r *http.Request) {
	f := machineFormOf(r)
	name, err := s.Manager.AddMachine(r.Context(), f.request())
	if msg, ok := usererr.Message(err); ok {
		s.renderMachineForm(w, r, f, http.StatusBadRequest, msg)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "install", name+": Home Assistant, in a virtual machine")
	redirect(w, r, "/services/"+url.PathEscape(name))
}

func (s *Server) machineChangeSubmit(w http.ResponseWriter, r *http.Request) {
	name, f := r.PathValue("name"), machineFormOf(r)
	err := s.Manager.ChangeMachine(r.Context(), name, f.request())
	if errors.Is(err, manager.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if msg, ok := usererr.Message(err); ok {
		s.renderMachineForm(w, r, f, http.StatusBadRequest, msg)
		return
	}
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.Store.Audit(r.Context(), currentUser(r), "services", name+": virtual machine changed")
	redirect(w, r, "/services/"+url.PathEscape(name))
}

// machineCheckSubmit is Check on its page and on the public access page:
// whether Home Assistant trusts Roostack now.
func (s *Server) machineCheckSubmit(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	check, err := s.Manager.CheckMachine(r.Context(), name)
	if errors.Is(err, manager.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	found := "refused"
	switch {
	case err != nil:
		s.Log.Warn("checking whether Home Assistant trusts Roostack", "err", err)
		found = "unknown"
	case !check.HomeAssistant:
		found = "unknown"
	case !check.RefusesProxy:
		found = "ok"
		s.Store.Audit(r.Context(), currentUser(r), "public access", name+": trusts Roostack, so it's told each visitor's address")
	}
	redirect(w, r, "/services/"+url.PathEscape(name)+"/public/"+manager.MainRoute(pkgspec.HomeAssistant())+"?trust="+found)
}

// addMachineTrust adds what the public access page needs to say what Home
// Assistant has to be told first (SPEC.md §8.7).
func (s *Server) addMachineTrust(data map[string]any, r *http.Request, name string) {
	info := s.Manager.MachineService(r.Context(), name)
	if info == nil {
		return
	}
	data["Machine"], data["ProxyAddress"] = info, agent.MachineProxy
	data["Trust"] = r.URL.Query().Get("trust")
}
