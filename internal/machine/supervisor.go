package machine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/usb"
	"roostack.cloud/roostack/units"
)

// Agent is what the supervisor needs of roostack-agent (*agent.Client).
type Agent interface {
	MachineStatus(ctx context.Context) (agent.MachineStatus, error)
	InstallMachine(ctx context.Context) error
	StartMachine(ctx context.Context, m agent.Machine) error
	StopMachine(ctx context.Context) error
	GiveUSB(ctx context.Context, d usb.Device) (path string, err error)
}

// Supervisor runs the machine in Dir for as long as Run does.
type Supervisor struct {
	Dir      string
	MemoryMB int
	USB      []usb.Device
	Agent    Agent
	Log      *slog.Logger

	// Replaced by tests.
	every    time.Duration // between looks at the machine
	web      string        // Home Assistant's address on this server
	fetch    *http.Client
	devices  func() ([]usb.Plugged, error)
	template string // the firmware settings a new machine starts with

	st      Status
	written Status
	// given is where each USB device the machine has is, by its place in
	// USB, and lost the ones that have been unplugged since.
	given map[int]string
}

// stopWait is how long Home Assistant may take to shut down. The unit's
// own TimeoutStopSec is a little longer (generate's machine.go).
const stopWait = 90 * time.Second

// StopTimeout is what the supervisor's unit must allow it to stop in.
const StopTimeout = 110 * time.Second

// errShutDown is Home Assistant having been shut down from inside.
var errShutDown = errors.New("Home Assistant was shut down from its own settings")

// Run sets the machine up if it's new, starts it, and looks after it until
// ctx ends, when it shuts Home Assistant down. An error is one that trying
// again may put right: systemd starts it again.
func (s *Supervisor) Run(ctx context.Context) error {
	s.defaults()
	if err := openDir(s.Dir); err != nil {
		return err
	}
	release, err := s.takeLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	// Kept from the last run: it's shown until it's known again.
	if last, err := ReadStatus(s.Dir); err == nil {
		s.st = Status{Version: last.Version, Latest: last.Latest, HomeIP: last.HomeIP, NoAccount: last.NoAccount}
	}
	err = s.run(ctx)
	switch {
	case ctx.Err() != nil:
		s.shutDown(context.WithoutCancel(ctx))
		s.stage(Stopped)
		return nil
	case errors.Is(err, errShutDown):
		s.Log.Info("Home Assistant was shut down from inside")
		s.Agent.StopMachine(ctx)
		s.stage(Stopped)
		return nil
	}
	s.Agent.StopMachine(ctx)
	s.st.Error = plain(err)
	s.stage(Failed)
	return err
}

func (s *Supervisor) defaults() {
	if s.every == 0 {
		s.every = 3 * time.Second
	}
	if s.web == "" {
		s.web = fmt.Sprintf("http://127.0.0.1:%d", agent.MachinePort)
	}
	if s.fetch == nil {
		s.fetch = http.DefaultClient
	}
	if s.devices == nil {
		s.devices = usb.Devices
	}
	if s.template == "" {
		s.template = agent.MachineVarsTemplate
	}
	s.given = map[int]string{}
}

// takeLock waits for a backup that's copying the disk of a machine that
// wasn't running.
func (s *Supervisor) takeLock(ctx context.Context) (func(), error) {
	for {
		release, ok, err := lock(s.Dir)
		if err != nil || ok {
			return release, err
		}
		s.Log.Info("waiting for a backup to finish copying the disk")
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.every):
		}
	}
}

func (s *Supervisor) run(ctx context.Context) error {
	if err := s.disk(ctx); err != nil {
		return err
	}
	st, err := s.Agent.MachineStatus(ctx)
	if err != nil {
		return err
	}
	if !st.Installed {
		s.stage(Installing)
		if err := s.Agent.InstallMachine(ctx); err != nil {
			return err
		}
	}
	vars := filepath.Join(s.Dir, agent.MachineVars)
	if _, err := os.Lstat(vars); errors.Is(err, fs.ErrNotExist) {
		if err := fsutil.CopyFile(s.template, vars, 0o666); err != nil {
			return err
		}
	}
	for _, f := range []string{agent.MachineDisk, agent.MachineVars} {
		if err := open(filepath.Join(s.Dir, f)); err != nil {
			return err
		}
	}
	mac, err := s.mac()
	if err != nil {
		return err
	}
	s.stage(Starting)
	if err := s.Agent.StartMachine(ctx, agent.Machine{Dir: s.Dir, MemoryMB: s.MemoryMB, CPUs: cpus(), MAC: mac}); err != nil {
		return err
	}
	return s.watch(ctx)
}

// open lets QEMU, another user, write a file (agent.MachineRoot). A
// restored one may not be this user's to change, and is right already.
func open(file string) error {
	fi, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a file", file)
	}
	if fi.Mode().Perm()&0o006 == 0o006 {
		return nil
	}
	return os.Chmod(file, 0o666)
}

// cpus is how many processors the machine gets: half the server's, from
// one to four. They're shared, not set aside.
func cpus() int { return min(max(runtime.NumCPU()/2, 1), 4) }

// mac is the machine's address on the home network, made once: it's how
// the router knows it, so it stays the same after a restore.
func (s *Supervisor) mac() (string, error) {
	file := filepath.Join(s.Dir, macFile)
	data, err := os.ReadFile(file)
	if err == nil {
		return strings.TrimSpace(string(data)), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	var b [3]byte
	rand.Read(b[:])
	mac := fmt.Sprintf("52:54:00:%02x:%02x:%02x", b[0], b[1], b[2])
	return mac, fsutil.WriteFile(file, []byte(mac+"\n"), 0o644)
}

// disk downloads Home Assistant OS for a machine that has no disk yet.
func (s *Supervisor) disk(ctx context.Context) error {
	disk := filepath.Join(s.Dir, agent.MachineDisk)
	if _, err := os.Lstat(disk); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// A backup's copies and no disk: a restore that was cut short before
	// they went into place. Starting afresh would hide them.
	if _, err := os.Lstat(filepath.Join(CopyDir(s.Dir), agent.MachineDisk)); err == nil {
		return errors.New("a backup's copy of Home Assistant is here but hasn't been put in place: restore it again")
	}
	s.stage(Downloading)
	if have, err := free(s.Dir); err != nil {
		return err
	} else if have < FreeForNew {
		return fmt.Errorf("Home Assistant needs %s free on this server, and there's %s", units.Bytes(FreeForNew), units.Bytes(have))
	}
	tmp := filepath.Join(s.Dir, download)
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	// Closed to QEMU, unlike the folder it's in.
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	packed := filepath.Join(tmp, "haos.qcow2.xz")
	if err := s.download(ctx, packed); err != nil {
		return fmt.Errorf("downloading Home Assistant OS: %w", err)
	}
	if out, err := exec.CommandContext(ctx, "xz", "--decompress", "--", packed).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking Home Assistant OS: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return os.Rename(strings.TrimSuffix(packed, ".xz"), disk)
}

// download fetches Image to file, and checks that it's the release
// Roostack knows.
func (s *Supervisor) download(ctx context.Context, file string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", Image.URL, nil)
	if err != nil {
		return err
	}
	resp, err := s.fetch.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	var done int64
	body := io.TeeReader(io.LimitReader(resp.Body, Image.Size+1), writerFunc(func(p []byte) (int, error) {
		done += int64(len(p))
		if pct := int(done * 100 / Image.Size); pct != s.st.Percent {
			s.st.Percent = pct
			s.save()
		}
		return len(p), nil
	}))
	if _, err := io.Copy(io.MultiWriter(f, sum), body); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != Image.SHA256 {
		return errors.New("what was downloaded isn't the release Roostack expected, so it won't be used")
	}
	return f.Close()
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// watch looks after a machine that's running, until ctx ends or it stops.
func (s *Supervisor) watch(ctx context.Context) error {
	var detailsAt time.Time
	for {
		st, err := s.Agent.MachineStatus(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// An agent that doesn't answer (Roostack is being updated) says
		// nothing about the machine.
		if err == nil && !st.Running {
			if !st.Failed {
				return errShutDown
			}
			return fmt.Errorf("the virtual machine stopped: %s", st.Log)
		}
		if q, err := dialQMP(ctx, filepath.Join(s.Dir, agent.MachineQMP)); err == nil {
			s.grow(ctx, q)
			s.giveUSB(ctx, q)
			q.Close()
		}
		ready, noAccount := s.look(ctx)
		switch {
		case ready:
			s.st.Stage, s.st.NoAccount, s.st.Error = Running, noAccount, ""
		case s.st.Stage == Starting && s.setUpPage(ctx):
			s.st.Stage = SettingUp
		}
		s.save() // the questions below can take a while
		if time.Since(detailsAt) > time.Minute || ready && s.st.Version == "" {
			detailsAt = time.Now()
			s.details(ctx, ready)
		}
		s.save()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.every):
		}
	}
}

// grow gives the disk its full size, which the downloaded one may not
// have. Home Assistant OS fills it as it starts.
func (s *Supervisor) grow(ctx context.Context, q *conn) {
	if size, err := diskSize(ctx, q); err == nil && size < DiskSize {
		if err := q.call(ctx, "block_resize", map[string]any{"device": "disk", "size": int64(DiskSize)}, nil); err != nil {
			s.Log.Warn("giving the disk its full size", "err", err)
		}
	}
}

// giveUSB gives the machine its USB devices that are plugged in and that
// it doesn't have. QEMU forgets one that's unplugged and won't take it
// again by itself, so one that's back, or in another socket, is given
// again (the prototype).
func (s *Supervisor) giveUSB(ctx context.Context, q *conn) {
	if len(s.USB) == 0 {
		return
	}
	all, err := s.devices()
	if err != nil {
		s.Log.Warn("reading which USB devices are plugged in", "err", err)
		return
	}
	s.st.USB = make([]USBStatus, len(s.USB))
	for i, d := range s.USB {
		st := &s.st.USB[i]
		st.Device = d
		node := ""
		for _, u := range all {
			if u.Device == d {
				node = u.Node
			}
		}
		id := fmt.Sprintf("usb-device-%d", i)
		if old, has := s.given[i]; has && old == node {
			st.Connected = true
			continue
		}
		// Also one a supervisor before this one gave: it can't be told
		// whether it's still the device that's plugged in.
		if q.call(ctx, "device_del", map[string]any{"id": id}, nil) == nil {
			time.Sleep(500 * time.Millisecond) // it goes when the machine has let go
		}
		delete(s.given, i)
		if node == "" {
			continue
		}
		path, err := s.Agent.GiveUSB(ctx, d)
		if err == nil {
			err = q.call(ctx, "device_add", map[string]any{"driver": "usb-host", "id": id, "bus": "usb.0", "hostdevice": path}, nil)
		}
		if err != nil {
			st.Error = plain(err)
			s.Log.Warn("handing over a USB device", "vendor", d.Vendor, "product", d.Product, "err", err)
			continue
		}
		s.given[i], st.Connected = path, true
		s.Log.Info("handed over a USB device", "vendor", d.Vendor, "product", d.Product, "at", path)
	}
}

// get asks Home Assistant for a page, as the server does.
func (s *Supervisor) get(ctx context.Context, path string) (int, []byte) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", s.web+path, nil)
	if err != nil {
		return 0, nil
	}
	resp, err := http.DefaultTransport.RoundTrip(req) // no redirects
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, body
}

// look says whether Home Assistant answers, and whether it still waits for
// its first account.
func (s *Supervisor) look(ctx context.Context) (ready, noAccount bool) {
	var app struct{ Name string }
	if code, body := s.get(ctx, "/manifest.json"); code != 200 || json.Unmarshal(body, &app) != nil || app.Name == "" {
		return false, false
	}
	var steps []struct {
		Step string
		Done bool
	}
	if code, body := s.get(ctx, "/api/onboarding"); code == 200 && json.Unmarshal(body, &steps) == nil {
		for _, st := range steps {
			noAccount = noAccount || st.Step == "user" && !st.Done
		}
	}
	return true, noAccount
}

// setUpPage says whether the page Home Assistant OS shows while it
// downloads the rest of Home Assistant is there.
func (s *Supervisor) setUpPage(ctx context.Context) bool {
	code, _ := s.get(ctx, "/")
	return code == 200
}

// details asks the system inside for its address and versions.
func (s *Supervisor) details(ctx context.Context, ready bool) {
	s.st.Disk = takes(filepath.Join(s.Dir, agent.MachineDisk))
	mac, err := s.mac()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	g, err := dialGuest(ctx, filepath.Join(s.Dir, agent.MachineGuest))
	if err != nil {
		return // still starting, or a backup is talking to it
	}
	defer g.Close()
	var cards []struct {
		MAC       string `json:"hardware-address"`
		Addresses []struct {
			IP   string `json:"ip-address"`
			Type string `json:"ip-address-type"`
		} `json:"ip-addresses"`
	}
	if g.call(ctx, "guest-network-get-interfaces", nil, &cards) == nil {
		for _, c := range cards {
			for _, a := range c.Addresses {
				if strings.EqualFold(c.MAC, mac) && a.Type == "ipv4" {
					s.st.HomeIP = a.IP
				}
			}
		}
	}
	if !ready {
		return
	}
	out, err := guestRun(ctx, g, "/usr/bin/ha", "core", "info", "--raw-json")
	if err != nil {
		s.Log.Debug("asking Home Assistant for its version", "err", err)
		return
	}
	var info struct {
		Data struct {
			Version string
			Latest  string `json:"version_latest"`
		}
	}
	if json.Unmarshal(out, &info) == nil && len(info.Data.Version) < 40 && len(info.Data.Latest) < 40 {
		s.st.Version, s.st.Latest = info.Data.Version, info.Data.Latest
	}
}

// shutDown has Home Assistant shut itself down, as its own page's Shut
// down does, then ends the machine: at once if it's still running after
// stopWait.
func (s *Supervisor) shutDown(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, StopTimeout-5*time.Second)
	defer cancel()
	s.stage(Stopping)
	if st, err := s.Agent.MachineStatus(ctx); err != nil || st.Running {
		if g, err := dialGuest(ctx, filepath.Join(s.Dir, agent.MachineGuest)); err != nil {
			s.Log.Warn("Home Assistant can't be asked to shut down, so its virtual machine is being switched off", "err", err)
		} else {
			// It has no answer: the machine is on its way down.
			g.callFor(ctx, 2*time.Second, "guest-shutdown", nil, nil)
			g.Close()
			for end := time.Now().Add(stopWait); time.Now().Before(end); time.Sleep(s.every / 3) {
				if s.ended(ctx) {
					break
				}
			}
		}
	}
	if err := s.Agent.StopMachine(ctx); err != nil && !s.ended(ctx) {
		s.Log.Error("stopping the virtual machine", "err", err)
	}
}

// ended says whether the machine has ended. While the server shuts down, the
// agent may stop before the machine does, and then QEMU's control socket
// says: nothing answers there once QEMU has gone.
func (s *Supervisor) ended(ctx context.Context) bool {
	st, err := s.Agent.MachineStatus(ctx)
	if err == nil {
		return !st.Running
	}
	c, err := net.DialTimeout("unix", filepath.Join(s.Dir, agent.MachineQMP), time.Second)
	if err != nil {
		return true
	}
	c.Close()
	return false
}

// stage says what the machine is doing now.
func (s *Supervisor) stage(st Stage) {
	s.st.Stage = st
	if st != Failed {
		s.st.Error = ""
	}
	if st != Downloading {
		s.st.Percent = 0
	}
	s.save()
}

// save writes the status down if it has changed.
func (s *Supervisor) save() {
	now := s.st
	now.At, now.USB = s.written.At, slices.Clone(now.USB)
	if a, _ := json.Marshal(now); string(a) == string(mustJSON(s.written)) {
		return
	}
	now.At = time.Now()
	s.written = now
	if err := fsutil.WriteFile(filepath.Join(s.Dir, statusFile), mustJSON(now), 0o644); err != nil {
		s.Log.Error("saving the status", "err", err)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// plain is an error for people: what the agent said, without where.
func plain(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if _, after, ok := strings.Cut(msg, "400 Bad Request: "); ok {
		return after
	}
	return msg
}
