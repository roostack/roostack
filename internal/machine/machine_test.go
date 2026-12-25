package machine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/usb"
)

// fakeVM is roostack-agent, and the machine it starts: QEMU's two control
// sockets and the guest agent, in dir.
type fakeVM struct {
	t   *testing.T
	dir string

	mu        sync.Mutex
	installed bool
	running   bool
	failed    bool
	calls     []string
	listeners []net.Listener
	frozen    bool
	// frozenAt is whether it was frozen when the copy started.
	frozenAt  bool
	thawFails int
	// freezeFails is how many times it refuses to pause.
	freezeFails int
	plugged     map[string]string
	noGuest     bool
	ran         string // the last program run in it
	// gone is roostack-agent having stopped, as it does early in the
	// server's own shutdown.
	gone bool
}

func (f *fakeVM) note(c string) { f.calls = append(f.calls, c) }

func (f *fakeVM) MachineStatus(context.Context) (agent.MachineStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone {
		return agent.MachineStatus{}, errors.New("no agent")
	}
	return agent.MachineStatus{Installed: f.installed, Running: f.running, Failed: f.failed, Log: "qemu: broken"}, nil
}
func (f *fakeVM) InstallMachine(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = true
	f.note("install")
	return nil
}
func (f *fakeVM) StartMachine(_ context.Context, m agent.Machine) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("start")
	f.running, f.plugged = true, map[string]string{}
	f.listen(agent.MachineQMP, f.qmp, true)
	f.listen(agent.MachineBackupQMP, f.qmp, true)
	if !f.noGuest {
		f.listen(agent.MachineGuest, f.guest, false)
	}
	return nil
}
func (f *fakeVM) StopMachine(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("stop")
	f.down()
	return nil
}
func (f *fakeVM) GiveUSB(_ context.Context, d usb.Device) (string, error) {
	return "/dev/bus/usb/001/" + d.Serial, nil
}

func (f *fakeVM) down() {
	f.running = false
	for _, l := range f.listeners {
		l.Close()
	}
	f.listeners = nil
}

func (f *fakeVM) listen(name string, answer func(cmd string, args map[string]any) (any, string), greet bool) {
	path := filepath.Join(f.dir, name)
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		f.t.Error(err)
		return
	}
	f.listeners = append(f.listeners, l)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if greet {
				io.WriteString(c, `{"QMP":{}}`+"\n")
			}
			in := bufio.NewScanner(c)
			for in.Scan() {
				var m struct {
					Execute   string
					Arguments map[string]any
				}
				json.Unmarshal(in.Bytes(), &m)
				f.mu.Lock()
				out, refuse := answer(m.Execute, m.Arguments)
				f.mu.Unlock()
				a := map[string]any{"return": out}
				if refuse != "" {
					a = map[string]any{"error": map[string]any{"desc": refuse}}
				}
				if m.Execute == "guest-shutdown" {
					break
				}
				if greet {
					io.WriteString(c, `{"event":"SOMETHING"}`+"\n")
				}
				b, _ := json.Marshal(a)
				c.Write(append(b, '\n'))
			}
			c.Close()
		}
	}()
}

func (f *fakeVM) qmp(cmd string, args map[string]any) (any, string) {
	switch cmd {
	case "query-block":
		return []any{map[string]any{"device": "disk", "inserted": map[string]any{"image": map[string]any{"virtual-size": int64(DiskSize)}}}}, ""
	case "query-jobs":
		return []any{}, ""
	case "blockdev-backup":
		f.frozenAt = f.frozen
		f.note("copy")
		os.WriteFile(filepath.Join(CopyDir(f.dir), agent.MachineDisk), []byte("copied disk"), 0o666)
	case "device_add":
		f.plugged[args["id"].(string)] = args["hostdevice"].(string)
	case "device_del":
		if _, ok := f.plugged[args["id"].(string)]; !ok {
			return nil, "not found"
		}
		delete(f.plugged, args["id"].(string))
	}
	return map[string]any{}, ""
}

func (f *fakeVM) guest(cmd string, args map[string]any) (any, string) {
	switch cmd {
	case "guest-sync":
		return args["id"], ""
	case "guest-fsfreeze-freeze":
		if f.freezeFails > 0 {
			f.freezeFails--
			return nil, "Home Assistant is starting"
		}
		f.frozen = true
		return 3, ""
	case "guest-fsfreeze-thaw":
		f.frozen = false
		if f.thawFails > 0 {
			f.thawFails--
			return nil, "a hook failed"
		}
		return 3, ""
	case "guest-fsfreeze-status":
		return map[bool]string{true: "frozen", false: "thawed"}[f.frozen], ""
	case "guest-exec":
		if _, ok := args["arg"].([]any); !ok {
			return nil, "Invalid parameter type for 'arg', expected: array"
		}
		f.ran, _ = args["path"].(string)
		if f.ran == "/usr/bin/sync" {
			f.note("save")
		}
		return map[string]any{"pid": 7}, ""
	case "guest-exec-status":
		return map[string]any{"exited": true, "exitcode": map[bool]int{false: 1}[f.ran == "/usr/bin/sync"]}, ""
	case "guest-shutdown":
		f.note("shut down")
		f.down()
	}
	return map[string]any{}, ""
}

// newVM is a supervisor of a machine whose disk is there already, and a
// Home Assistant that answers.
func newVM(t *testing.T) (*Supervisor, *fakeVM) {
	t.Helper()
	dir, err := os.MkdirTemp("", "vm") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeVM{t: t, dir: dir}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			io.WriteString(w, `{"name":"Home Assistant"}`)
		case "/api/onboarding":
			io.WriteString(w, `[{"step":"user","done":false}]`)
		}
	}))
	t.Cleanup(web.Close)
	template := filepath.Join(dir, "template.fd")
	for name, content := range map[string]string{agent.MachineDisk: "live disk", "template.fd": "firmware"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &Supervisor{Dir: dir, MemoryMB: 4096, Agent: f, Log: slog.New(slog.DiscardHandler),
		every: 10 * time.Millisecond, web: web.URL, template: template,
		devices: func() ([]usb.Plugged, error) { return nil, nil }}, f
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("waited too long for %s", what)
}

func (f *fakeVM) stage(want Stage) func() bool {
	return func() bool { st, _ := ReadStatus(f.dir); return st.Stage == want }
}

func start(t *testing.T, s *Supervisor) (stop func(), done chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(cancel)
	return cancel, done
}

func TestSupervisor(t *testing.T) {
	s, f := newVM(t)
	stick := usb.Device{Vendor: "10c4", Product: "ea60", Serial: "005"}
	var mu sync.Mutex
	plugged := []usb.Plugged{{Device: stick, Node: "/dev/bus/usb/001/005"}}
	s.USB = []usb.Device{stick}
	s.devices = func() ([]usb.Plugged, error) { mu.Lock(); defer mu.Unlock(); return slices.Clone(plugged), nil }
	stop, done := start(t, s)
	waitFor(t, "it to run", f.stage(Running))
	st, err := ReadStatus(f.dir)
	if err != nil || !st.NoAccount {
		t.Errorf("%+v %v", st, err)
	}
	usbIs := func(want bool) func() bool {
		return func() bool { st, _ := ReadStatus(f.dir); return len(st.USB) == 1 && st.USB[0].Connected == want }
	}
	waitFor(t, "the stick", usbIs(true))
	mu.Lock()
	was := plugged
	plugged = nil
	mu.Unlock()
	waitFor(t, "the stick to be missed", usbIs(false))
	mu.Lock()
	plugged = was
	mu.Unlock()
	waitFor(t, "the stick again", usbIs(true))
	mac, _ := os.ReadFile(filepath.Join(f.dir, macFile))
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if want := []string{"install", "start", "shut down", "stop"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
	if !f.stage(Stopped)() {
		t.Error("it isn't stopped")
	}
	// Its address on the home network stays the same.
	again, done := start(t, s)
	waitFor(t, "it to run again", f.stage(Running))
	again()
	<-done
	if now, _ := os.ReadFile(filepath.Join(f.dir, macFile)); len(mac) == 0 || string(now) != string(mac) {
		t.Errorf("its address was %q and is %q", mac, now)
	}
}

// Shut down from inside, it stays down; ended by an error, systemd is told
// so that it starts it again.
func TestSupervisorEnds(t *testing.T) {
	for _, failed := range []bool{false, true} {
		s, f := newVM(t)
		_, done := start(t, s)
		waitFor(t, "it to run", f.stage(Running))
		f.mu.Lock()
		f.failed = failed
		f.down()
		f.mu.Unlock()
		err := <-done
		st, _ := ReadStatus(f.dir)
		if failed && (err == nil || st.Stage != Failed || !strings.Contains(st.Error, "qemu: broken")) || !failed && (err != nil || st.Stage != Stopped) {
			t.Errorf("failed %v: %v, %+v", failed, err, st)
		}
	}
}

// The server's own shutdown stops the agent first: the supervisor still has
// Home Assistant shut down, and doesn't wait on for an agent that's gone.
func TestSupervisorWithoutAgent(t *testing.T) {
	s, f := newVM(t)
	stop, done := start(t, s)
	waitFor(t, "it to run", f.stage(Running))
	f.mu.Lock()
	f.gone = true
	f.mu.Unlock()
	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting for the agent")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.calls, "shut down") {
		t.Errorf("Home Assistant wasn't shut down: %v", f.calls)
	}
}

func TestDownload(t *testing.T) {
	s, f := newVM(t)
	os.Remove(filepath.Join(f.dir, agent.MachineDisk))
	was := Image
	defer func() { Image = was }()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "not the release") }))
	defer src.Close()
	Image.URL, Image.Size = src.URL, 15
	err := s.Run(context.Background())
	if err == nil {
		t.Fatal("it used a download that isn't the release")
	}
	if have, _ := free(f.dir); have >= FreeForNew && !strings.Contains(err.Error(), "isn't the release") {
		t.Error(err)
	}
	for _, name := range []string{agent.MachineDisk, download} {
		if _, err := os.Lstat(filepath.Join(f.dir, name)); err == nil {
			t.Errorf("%s was left behind", name)
		}
	}
	if len(f.calls) > 0 && slices.Contains(f.calls, "start") {
		t.Error("it was started")
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Error(err)
	}
	return string(b)
}

func TestBackupAndRestore(t *testing.T) {
	s, f := newVM(t)
	f.thawFails = 1 // it answers with an error though it's thawed
	stop, done := start(t, s)
	waitFor(t, "it to run", f.stage(Running))
	if err := Backup(context.Background(), f.dir, t.Logf); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if !f.frozenAt || f.frozen {
		t.Errorf("paused when the copy started: %v; still paused: %v", f.frozenAt, f.frozen)
	}
	f.mu.Unlock()
	if got := read(t, CopyDir(f.dir), agent.MachineDisk) + ", " + read(t, CopyDir(f.dir), agent.MachineVars); got != "copied disk, firmware" {
		t.Errorf("the copies are %q", got)
	}
	stop()
	<-done
	if err := Restore(f.dir); err != nil {
		t.Fatal(err)
	}
	if got := read(t, f.dir, agent.MachineDisk); got != "copied disk" {
		t.Errorf("restored %q", got)
	}
	if _, err := os.Lstat(CopyDir(f.dir)); err == nil {
		t.Error("the copies are still there")
	}
	if Restore(f.dir) == nil {
		t.Error("restored from a backup with no disk")
	}
}

// A backup of one that's off copies its disk as it is, and one that hasn't
// been set up has nothing to back up.
func TestBackupStopped(t *testing.T) {
	_, f := newVM(t)
	os.WriteFile(filepath.Join(f.dir, agent.MachineVars), []byte("firmware"), 0o666)
	if err := Backup(context.Background(), f.dir, t.Logf); err != nil {
		t.Fatal(err)
	}
	if got := read(t, CopyDir(f.dir), agent.MachineDisk); got != "live disk" {
		t.Errorf("copied %q", got)
	}
	// A restore that was cut short after the first file is finished by the next.
	os.Rename(filepath.Join(CopyDir(f.dir), agent.MachineVars), filepath.Join(f.dir, agent.MachineVars))
	if err := Restore(f.dir); err != nil {
		t.Error(err)
	}
	if err := Backup(context.Background(), t.TempDir(), t.Logf); !errors.Is(err, ErrNotSetUp) {
		t.Errorf("a new one: %v", err)
	}
}

// Without the guest agent, the copy is made all the same, and the log says
// what it's worth.
func TestBackupUnpaused(t *testing.T) {
	quickFreeze(t)
	s, f := newVM(t)
	f.noGuest = true
	start(t, s)
	waitFor(t, "it to run", f.stage(Running))
	said := ""
	if err := Backup(context.Background(), f.dir, func(format string, _ ...any) { said += format }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said, "as if its power had been cut") {
		t.Errorf("the log says %q", said)
	}
}

// quickFreeze has a backup ask to pause for a moment only.
func quickFreeze(t *testing.T) {
	wait, every := freezeFor, freezeEvery
	freezeFor, freezeEvery = 300*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { freezeFor, freezeEvery = wait, every })
}

// Home Assistant refuses to pause while it's starting, so it's asked again.
// If it never does, it saves what it has written before the copy starts.
func TestBackupWhileStarting(t *testing.T) {
	quickFreeze(t)
	for _, c := range []struct {
		name   string
		fails  int
		paused bool
	}{{"soon ready", 2, true}, {"never ready", 1 << 20, false}} {
		t.Run(c.name, func(t *testing.T) {
			s, f := newVM(t)
			f.freezeFails = c.fails
			start(t, s)
			waitFor(t, "it to run", f.stage(Running))
			if err := Backup(context.Background(), f.dir, t.Logf); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.frozenAt != c.paused || f.frozen {
				t.Errorf("paused when the copy started: %v; still paused: %v", f.frozenAt, f.frozen)
			}
			save, copied := slices.Index(f.calls, "save"), slices.Index(f.calls, "copy")
			if saved := save >= 0 && save < copied; saved == c.paused {
				t.Errorf("saved before the copy: %v (%v)", saved, f.calls)
			}
		})
	}
}

func TestReadStatus(t *testing.T) {
	if st, err := ReadStatus(filepath.Join(t.TempDir(), "none")); err != nil || st.Stage != "" {
		t.Errorf("%+v %v", st, err)
	}
	// QEMU can write in the folder: a link out of it isn't followed.
	dir := t.TempDir()
	os.Symlink("/etc/passwd", filepath.Join(dir, statusFile))
	if _, err := ReadStatus(dir); err == nil {
		t.Error("it followed a link")
	}
}
