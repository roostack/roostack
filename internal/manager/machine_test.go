package manager

import (
	"context"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usb"
	"roostack.cloud/roostack/internal/usererr"
)

// fakeMachine is a server's own virtual machine.
type fakeMachine struct {
	host   node.MachineHost
	status machine.Status
	check  node.ExistingCheck
}

func (f *fakeMachine) MachineHost(context.Context) (node.MachineHost, error) { return f.host, nil }
func (f *fakeMachine) MachineStatus(context.Context, string) (machine.Status, error) {
	return f.status, nil
}
func (f *fakeMachine) CheckMachine(context.Context, string) (node.ExistingCheck, error) {
	return f.check, nil
}

func setUpMachine(t *testing.T) (*Manager, *fakeMachine) {
	t.Helper()
	m, home, _ := setUpExisting(t)
	x := &fakeMachine{host: node.MachineHost{Total: 16 << 30, Free: 9 << 30,
		USB: []usb.Plugged{{Device: usb.Device{Vendor: "10c4", Product: "ea60", Serial: "a"}, Name: "Zigbee"}}}}
	home.fakeRemote.machine = x
	return m, x
}

func refusedWith(t *testing.T, err error, want string) {
	t.Helper()
	if msg, ok := usererr.Message(err); !ok || !strings.Contains(msg, want) {
		t.Errorf("refused with %v, want %q", err, want)
	}
}

func TestAddMachine(t *testing.T) {
	m, x := setUpMachine(t)
	ctx := context.Background()
	servers, err := m.MachineServers(ctx)
	if err != nil || len(servers) != 3 || servers[0].ID != homeID || !servers[0].Can() || servers[1].Can() || servers[2].Can() {
		t.Fatalf("%+v %v", servers, err)
	}
	req := MachineRequest{Host: homeID, MemoryMB: 4096, USB: []string{"10c4:ea60:a"}, Subdomain: "Home"}
	bad := req
	bad.MemoryMB = 12288
	_, err = m.AddMachine(ctx, bad)
	refusedWith(t, err, "at most half")
	bad = req
	bad.USB = []string{"1234:5678:"}
	_, err = m.AddMachine(ctx, bad)
	refusedWith(t, err, "isn't plugged in")
	x.host.Problem = node.MachineWiFi
	_, err = m.AddMachine(ctx, req)
	refusedWith(t, err, "Wi-Fi")
	x.host.Problem = ""

	id, err := m.AddMachine(ctx, req)
	if err != nil || id != pkgspec.HomeAssistantName {
		t.Fatalf("id %q, err %v", id, err)
	}
	m.Wait()
	load := func() *instance.Instance {
		t.Helper()
		in, err := instance.Load(state.InstanceFile(m.Lab, id))
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	in := load()
	if in.Host != homeID || in.Machine.MemoryMB != 4096 || len(in.Machine.USB) != 1 || in.Machine.USB[0].Name != "Zigbee" ||
		in.Routes["web"].Subdomain != "home" || in.Routes["web"].Port == 0 || in.Routes["web"].Exposure == pkgspec.ExposurePublic || in.Machine.TrustsProxy {
		t.Errorf("saved %+v %+v", in, in.Machine)
	}
	_, err = m.AddMachine(ctx, req)
	refusedWith(t, err, "already running")

	// A device it has stays its own while it isn't plugged in.
	x.host.USB = nil
	if err := m.ChangeMachine(ctx, id, MachineRequest{MemoryMB: 6144, USB: req.USB}); err != nil {
		t.Error(err)
	}
	m.Wait()
	if in := load(); in.Machine.MemoryMB != 6144 || len(in.Machine.USB) != 1 {
		t.Errorf("changed to %+v", in.Machine)
	}

	// Not public until it trusts the lab, and it's found out by asking.
	public := PublicRequest{Route: "web", Public: true}
	refusedWith(t, m.SetPublic(ctx, id, public), "needs to know about your lab")
	x.check = node.ExistingCheck{Answered: true, HomeAssistant: true, RefusesProxy: true}
	if _, err := m.CheckMachine(ctx, id); err != nil || load().Machine.TrustsProxy {
		t.Errorf("it refuses, but it's taken to trust the lab: %v", err)
	}
	x.check.RefusesProxy = false
	if _, err := m.CheckMachine(ctx, id); err != nil || !load().Machine.TrustsProxy {
		t.Errorf("it trusts the lab, but that isn't kept: %v", err)
	}
	m.Wait()
	if err := m.SetPublic(ctx, id, public); err != nil {
		t.Error(err)
	}
	m.Wait()
	// One that isn't answering says nothing either way.
	x.check = node.ExistingCheck{}
	if _, err := m.CheckMachine(ctx, id); err != nil || !load().Machine.TrustsProxy {
		t.Errorf("one that's restarting lost its trust: %v", err)
	}
	_, err = m.prepareMove(ctx, id, m.Lab.NodeID, MoveCopy)
	refusedWith(t, err, "can't move Home Assistant")
	if _, ok := m.AvailableUpdates(ctx)[id]; ok {
		t.Error("Roostack offers to update it")
	}
}
