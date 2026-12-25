package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/usb"
	"roostack.cloud/roostack/internal/usererr"
)

// fakeMachine is the manager's Home Assistant.
type fakeMachine struct {
	machineServers []manager.MachineServer
	machine        *manager.MachineInfo
	machineAdded   []manager.MachineRequest
	machineChanged []manager.MachineRequest
	machineCheck   node.ExistingCheck
}

func (f *fakeMachine) MachineServers(context.Context) ([]manager.MachineServer, error) {
	return f.machineServers, nil
}
func (f *fakeMachine) AddMachine(_ context.Context, req manager.MachineRequest) (string, error) {
	if req.Subdomain == "taken" {
		return "", usererr.New("Another service is already using that address.")
	}
	f.machineAdded = append(f.machineAdded, req)
	return "home-assistant", nil
}
func (f *fakeMachine) ChangeMachine(_ context.Context, _ string, req manager.MachineRequest) error {
	f.machineChanged = append(f.machineChanged, req)
	return nil
}
func (f *fakeMachine) MachineService(_ context.Context, name string) *manager.MachineInfo {
	if name != "home-assistant" {
		return nil
	}
	return f.machine
}
func (f *fakeMachine) CheckMachine(context.Context, string) (node.ExistingCheck, error) {
	if f.machineCheck.HomeAssistant && !f.machineCheck.RefusesProxy {
		f.machine.TrustsProxy = true
	}
	return f.machineCheck, nil
}

var (
	zigbee    = usb.Device{Vendor: "10c4", Product: "ea60", Serial: "abc123"}
	zigbeeKey = "10c4:ea60:abc123"
	homeSrv   = manager.MachineServer{ID: "n-0123456789", Name: "home-server", This: true, MachineHost: node.MachineHost{
		Total: 16 << 30, Free: 9 << 30, USB: []usb.Plugged{{Device: zigbee, Name: "SONOFF Zigbee 3.0", Node: "/dev/bus/usb/001/002"}}}}
)

func TestHomeAssistantChoices(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.machineServers = []manager.MachineServer{homeSrv}
	if _, body := h.get("/catalog/home-assistant"); !strings.Contains(body, `href="/catalog/home-assistant/set-up"`) || !strings.Contains(body, "Connect it") {
		t.Error("the page doesn't offer the virtual machine and the others")
	}
	// None can: it says why, and the form isn't there.
	fm.machineServers = []manager.MachineServer{{ID: "n-0123456789", Name: "home-server", Why: "home-server is on Wi-Fi."}}
	if _, body := h.get("/catalog/home-assistant"); strings.Contains(body, "/set-up") || !strings.Contains(body, "home-server is on Wi-Fi.") {
		t.Error("a server on Wi-Fi is offered")
	}
}

func TestHomeAssistantForm(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	small := manager.MachineServer{ID: "n-aaaaaaaaaa", Name: "pi", Why: "pi has 2.0 GB of memory."}
	fm.machineServers = []manager.MachineServer{homeSrv, small}
	_, body := h.get("/catalog/home-assistant/set-up")
	for _, want := range []string{"SONOFF Zigbee 3.0", zigbeeKey, `<option value="4096" selected>4 GB (recommended)`, "2 GB (the least it can use)", "pi has 2.0 GB of memory.", `value="home"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the form has no %q", want)
		}
	}
	if strings.Contains(body, `value="n-aaaaaaaaaa"`) || strings.Contains(body, `value="12288"`) {
		t.Error("the form offers a server that can't, or more memory than half")
	}
	form := url.Values{"host": {"n-0123456789"}, "memory": {"4096"}, "usb": {zigbeeKey}, "subdomain": {"taken"}}
	if code, body := h.post("/catalog/home-assistant/set-up", form, h.srv.URL); code != http.StatusBadRequest ||
		!strings.Contains(body, "already using that address") || !strings.Contains(body, zigbeeKey+`" checked`) {
		t.Errorf("a refused form: %d, without its error or choices", code)
	}
	form.Set("subdomain", "home")
	h.post("/catalog/home-assistant/set-up", form, h.srv.URL)
	if len(fm.machineAdded) != 1 || fm.machineAdded[0].MemoryMB != 4096 || len(fm.machineAdded[0].USB) != 1 || fm.machineAdded[0].Subdomain != "home" {
		t.Errorf("added %+v", fm.machineAdded)
	}
}

func TestHomeAssistantNotForAdmins(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleAdmin)
	fm.machineServers = []manager.MachineServer{homeSrv}
	h.get("/catalog/home-assistant/set-up")
	h.post("/catalog/home-assistant/set-up", url.Values{"memory": {"4096"}, "subdomain": {"home"}}, h.srv.URL)
	h.post("/services/home-assistant/machine", url.Values{"memory": {"4096"}}, h.srv.URL)
	if len(fm.machineAdded)+len(fm.machineChanged) != 0 {
		t.Error("an Admin set it up or changed it")
	}
}

func TestHomeAssistantPage(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.machine = &manager.MachineInfo{Machine: instance.Machine{MemoryMB: 4096, USB: []instance.MachineUSB{{Device: zigbee, Name: "SONOFF Zigbee 3.0"}}},
		Server: homeSrv, Supervisor: "roostack-home-assistant-machine.service", Dir: "/srv/roostack/services/home-assistant/machine"}
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "home-assistant", Title: "Home Assistant", Package: "home-assistant", Machine: true,
			URLs: []string{"https://home.example.com"}, Status: "running"}}, nil
	}
	for _, c := range []struct {
		name  string
		st    machine.Status
		has   []string
		hasnt []string
	}{
		{"downloading", machine.Status{Stage: machine.Downloading, Percent: 42}, []string{"Downloading Home Assistant OS: 42%"}, []string{"Open Home Assistant"}},
		{"failed", machine.Status{Stage: machine.Failed, Error: "no room"}, []string{"isn't running", "no room"}, []string{"Open Home Assistant"}},
		{"new", machine.Status{Stage: machine.Running, NoAccount: true, HomeIP: "192.168.1.50"}, []string{"Create your account", "http://192.168.1.50"}, nil},
		{"running", machine.Status{Stage: machine.Running, Version: "2026.12.1", Latest: "2026.12.3", USB: []machine.USBStatus{{Device: zigbee, Connected: true}}},
			[]string{"Open Home Assistant", "2026.12.3 is available", "Connected", "4 GB"}, []string{"Create your account", `id="machine-status"`}},
	} {
		fm.machine.Status = c.st
		_, body := h.get("/services/home-assistant")
		body = strings.ReplaceAll(body, "&#39;", "'")
		for _, w := range c.has {
			if !strings.Contains(body, w) {
				t.Errorf("%s: the page has no %q", c.name, w)
			}
		}
		for _, w := range c.hasnt {
			if strings.Contains(body, w) {
				t.Errorf("%s: the page has %q", c.name, w)
			}
		}
	}
	// A device that isn't plugged in stays chosen.
	fm.machine.Server.USB = nil
	if _, body := h.get("/services/home-assistant/machine"); !strings.Contains(body, zigbeeKey+`" checked`) || !strings.Contains(body, "Not plugged in to home-server now") {
		t.Error("the form drops a device that isn't plugged in")
	}
	h.post("/services/home-assistant/machine", url.Values{"memory": {"6144"}, "usb": {zigbeeKey}}, h.srv.URL)
	if len(fm.machineChanged) != 1 || fm.machineChanged[0].MemoryMB != 6144 {
		t.Errorf("changed %+v", fm.machineChanged)
	}
	if pkgspec.HomeAssistant().Name != homeAssistant {
		t.Error("the catalog's name for it isn't the package's")
	}
}

// Making it public asks for Home Assistant's trust first, with the address
// to give it, and Check says what it found.
func TestHomeAssistantTrust(t *testing.T) {
	h, fm := loggedIn(t, auth.RoleOwner)
	fm.machine = &manager.MachineInfo{Machine: instance.Machine{MemoryMB: 4096}, Server: homeSrv, Status: machine.Status{Stage: machine.Running}}
	h.server.Services = func(context.Context) ([]ServiceView, error) {
		return []ServiceView{{Name: "home-assistant", Title: "Home Assistant", Package: "home-assistant", Machine: true,
			URLs: []string{"https://home.example.com"}, Status: "running"}}, nil
	}
	const page, check = "/services/home-assistant/public/web", "/services/home-assistant/machine/check"
	if _, body := h.get(page); !strings.Contains(body, agent.MachineProxy) || !strings.Contains(body, check) || strings.Contains(body, `name="public" value="on"`) {
		t.Error("it can be made public before it trusts the lab, or the page doesn't say how")
	}
	for want, c := range map[string]node.ExistingCheck{
		"refused": {Answered: true, HomeAssistant: true, RefusesProxy: true},
		"ok":      {Answered: true, HomeAssistant: true},
	} {
		fm.machine.TrustsProxy, fm.machineCheck = false, c
		if _, loc := h.sent(http.MethodPost, check, nil); !strings.HasPrefix(loc, page) || !strings.HasSuffix(loc, "trust="+want) {
			t.Errorf("%s: sent to %q", want, loc)
		}
		_, body := h.get(page)
		if public := strings.Contains(body, `name="public" value="on"`); public != (want == "ok") {
			t.Errorf("%s: can be made public: %v", want, public)
		}
	}
}
