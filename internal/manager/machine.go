package manager

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usb"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/units"
)

// Home Assistant (SPEC.md §8.7): a service from a package built into
// Roostack, which its server runs in a virtual machine.

// MachineServer is a server, and whether it can run Home Assistant.
type MachineServer struct {
	ID, Name string
	// This is the server serving the page.
	This bool
	node.MachineHost
	// Why is why it can't, for people, or "".
	Why string
}

// Can says whether it can.
func (s MachineServer) Can() bool { return s.Why == "" }

// MachineServers are the lab's servers, those that can run Home Assistant
// first.
func (m *Manager) MachineServers(ctx context.Context) ([]MachineServer, error) {
	servers, err := m.Servers()
	if err != nil {
		return nil, err
	}
	var out []MachineServer
	for _, s := range servers {
		out = append(out, m.machineServer(ctx, s.ID, s.Name, s.This))
	}
	slices.SortStableFunc(out, func(a, b MachineServer) int {
		return cmp.Compare(btoi(!a.Can()), btoi(!b.Can()))
	})
	return out, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (m *Manager) machineServer(ctx context.Context, id, name string, this bool) MachineServer {
	ctx, cancel := context.WithTimeout(ctx, memoryWait)
	defer cancel()
	s := MachineServer{ID: id, Name: name, This: this}
	x := node.Capability(m.node(id), node.Node.Machine)
	if x == nil || !m.reachable(id) {
		s.Why = "Roostack can't reach " + name + " right now."
		return s
	}
	h, err := x.MachineHost(ctx)
	switch {
	case errors.Is(err, node.ErrNotFound):
		s.Why = name + " has an older Roostack that can't do this yet, so update it first."
	case err != nil:
		s.Why = "Roostack can't reach " + name + " right now."
	}
	s.MachineHost = h
	if s.Why == "" {
		s.Why = machineProblem(name, h)
	}
	return s
}

// machineProblem is why a server can't run a virtual machine, for people.
func machineProblem(name string, h node.MachineHost) string {
	switch h.Problem {
	case "":
		return ""
	case node.MachineWiFi:
		return name + " is on Wi-Fi. Wi-Fi lets only one computer use each connection, so Home Assistant couldn't have a place of its own on your network. Connect " + name + " to your router with a cable first."
	case node.MachineMemory:
		return name + " has " + units.Bytes(h.Total) + " of memory. Home Assistant needs a server with 8 GB, so there's enough left for your other services."
	case node.MachineNoKVM:
		return name + "'s processor can't run virtual machines, or it's turned off in the computer's own settings (its BIOS or UEFI), where it's called virtualisation, VT-x, or SVM."
	case node.MachineProcessor:
		return name + " has an ARM processor, which Roostack can't run Home Assistant on yet."
	case node.MachineCloud:
		return name + " is in the cloud, so Home Assistant couldn't reach the devices in your home."
	}
	return "Roostack can't find " + name + "'s connection to your home network."
}

// MachineRequest is what the form for Home Assistant collects.
type MachineRequest struct {
	Host     string
	MemoryMB int
	// USB are the devices it gets, as USBKey names them.
	USB []string
	// Subdomain is the first part of its web address (AddMachine only).
	Subdomain string
}

// USBKey names a USB device in a form.
func USBKey(d usb.Device) string { return d.Vendor + ":" + d.Product + ":" + d.Serial }

// chooseUSB finds the chosen devices among those plugged in, and those it
// has already, which may not be now.
func chooseUSB(keys []string, plugged []usb.Plugged, had []instance.MachineUSB) ([]instance.MachineUSB, error) {
	var out []instance.MachineUSB
	for _, k := range keys {
		i := slices.IndexFunc(had, func(u instance.MachineUSB) bool { return USBKey(u.Device) == k })
		if i >= 0 {
			out = append(out, had[i])
			continue
		}
		i = slices.IndexFunc(plugged, func(u usb.Plugged) bool { return USBKey(u.Device) == k })
		if i < 0 {
			return nil, usererr.New("One of the USB devices you chose isn't plugged in any more. Plug it in, or leave it out.")
		}
		if _, err := usb.Find(plugged, plugged[i].Device); err != nil {
			return nil, usererr.New("%s", err)
		}
		out = append(out, instance.MachineUSB{Device: plugged[i].Device, Name: plugged[i].Name})
	}
	return out, nil
}

// checkMachineMemory refuses more memory than a server could spare.
func checkMachineMemory(mb int, s MachineServer) error {
	if want := int64(mb) << 20; want > s.Total/2+(512<<20) {
		return usererr.New("%s has %s of memory, so Home Assistant can have at most half of it.", s.Name, units.Bytes(s.Total))
	}
	return nil
}

// AddMachine sets Home Assistant up, and returns the service's ID. Its
// server downloads it in the background.
func (m *Manager) AddMachine(ctx context.Context, req MachineRequest) (string, error) {
	if err := m.paused(ctx); err != nil {
		return "", err
	}
	p := pkgspec.HomeAssistant()
	host := cmp.Or(req.Host, m.Lab.NodeID)
	s, err := m.checkMachineHost(ctx, host)
	if err != nil {
		return "", err
	}
	if err := checkMachineMemory(req.MemoryMB, s); err != nil {
		return "", err
	}
	devices, err := chooseUSB(req.USB, s.USB, nil)
	if err != nil {
		return "", err
	}
	sub := strings.ToLower(strings.TrimSpace(req.Subdomain))
	if sub == "" {
		return "", usererr.New("Choose its web address, such as home.")
	}
	in := &instance.Instance{Package: p.Name, Host: host, Version: p.Version, Updates: instance.UpdatesNotify,
		Machine: &instance.Machine{MemoryMB: req.MemoryMB, USB: devices},
		Routes:  map[string]instance.RouteOverride{MainRoute(p): {Subdomain: sub}}}
	m.mu.Lock()
	defer m.mu.Unlock()
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(services, func(s state.Service) bool { return s.Package.IsMachine() }) {
		return "", usererr.New("Roostack is already running Home Assistant.")
	}
	if err := m.allocateAndSave(services); err != nil {
		return "", err
	}
	if err := m.saveBuiltIn(append(services, state.Service{Instance: in, Package: p}), in, p); err != nil {
		return "", err
	}
	m.startApplyLocked("Setting up " + p.Title)
	return in.ID(), nil
}

// checkMachineHost refuses a server that can't run Home Assistant.
func (m *Manager) checkMachineHost(ctx context.Context, host string) (MachineServer, error) {
	if m.node(host) == nil {
		return MachineServer{}, usererr.New("Choose which server will run Home Assistant.")
	}
	s := m.machineServer(ctx, host, m.nameOf(host), host == m.Lab.NodeID)
	if s.Why != "" {
		return s, usererr.New("%s", s.Why)
	}
	return s, nil
}

// ChangeMachine changes its memory and USB devices. Home Assistant
// restarts if either is different.
func (m *Manager) ChangeMachine(ctx context.Context, name string, req MachineRequest) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	_, in, err := m.machineService(name)
	if err != nil {
		return err
	}
	host := in.HostOr(m.Lab.NodeID)
	s := m.machineServer(ctx, host, m.nameOf(host), false)
	if s.Total == 0 {
		return usererr.New("%s", cmp.Or(s.Why, "Roostack can't reach "+s.Name+" right now."))
	}
	if req.MemoryMB > in.Machine.MemoryMB {
		if err := checkMachineMemory(req.MemoryMB, s); err != nil {
			return err
		}
	}
	devices, err := chooseUSB(req.USB, s.USB, in.Machine.USB)
	if err != nil {
		return err
	}
	return m.saveMachine(name, "Changing Home Assistant's virtual machine", func(x *instance.Machine) {
		x.MemoryMB, x.USB = req.MemoryMB, devices
	})
}

// saveMachine changes the choices for a service's machine and applies
// them.
func (m *Manager) saveMachine(name, why string, change func(*instance.Machine)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, in, err := m.machineService(name)
	if err != nil {
		return err
	}
	change(in.Machine)
	if err := in.Validate(p); err != nil {
		return usererr.New("%s", err)
	}
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked(why)
	return nil
}

// machineService loads a service that runs in a virtual machine.
// ErrNotFound for any other.
func (m *Manager) machineService(name string) (*pkgspec.Package, *instance.Instance, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, nil, err
	}
	if in.Machine == nil {
		return nil, nil, ErrNotFound
	}
	return p, in, nil
}

// MachineInfo is Home Assistant's virtual machine, for its page.
type MachineInfo struct {
	instance.Machine
	Server MachineServer
	Status machine.Status
	// Units are its supervisor's and its own, on its server.
	Supervisor string
	Dir        string
}

// MachineService describes a service's virtual machine, or nil if it
// doesn't run in one.
func (m *Manager) MachineService(ctx context.Context, name string) *MachineInfo {
	p, in, err := m.machineService(name)
	if err != nil {
		return nil
	}
	host := in.HostOr(m.Lab.NodeID)
	info := &MachineInfo{Machine: *in.Machine, Server: MachineServer{ID: host, Name: m.nameOf(host)},
		Supervisor: generate.MachineUnit(name), Dir: generate.StoragePath(m.Lab, p, in, pkgspec.MachineStorage)}
	if in.Waiting {
		return info
	}
	info.Server = m.machineServer(ctx, host, info.Server.Name, host == m.Lab.NodeID)
	if x := node.Capability(m.node(host), node.Node.Machine); x != nil {
		ctx, cancel := context.WithTimeout(ctx, memoryWait)
		defer cancel()
		info.Status, _ = x.MachineStatus(ctx, name)
	}
	return info
}

// CheckMachine asks Home Assistant whether it takes visitors' addresses
// from Roostack, and has Roostack send them if it does. It says what it
// found.
func (m *Manager) CheckMachine(ctx context.Context, name string) (node.ExistingCheck, error) {
	_, in, err := m.machineService(name)
	if err != nil {
		return node.ExistingCheck{}, err
	}
	x := node.Capability(m.node(in.HostOr(m.Lab.NodeID)), node.Node.Machine)
	if x == nil {
		return node.ExistingCheck{}, usererr.New("Roostack can't reach %s right now.", m.nameOf(in.Host))
	}
	check, err := x.CheckMachine(ctx, name)
	if err != nil {
		return check, err
	}
	trusts := check.HomeAssistant && !check.RefusesProxy
	if !check.Answered || trusts == in.Machine.TrustsProxy {
		return check, nil
	}
	why := "Telling Home Assistant each visitor's own address"
	if !trusts {
		why = "No longer telling Home Assistant each visitor's address, which it's refusing"
	}
	return check, m.saveMachine(name, why, func(x *instance.Machine) { x.TrustsProxy = trusts })
}

// machineNotTrusting refuses to make Home Assistant public before it knows
// a visitor from someone at home.
func machineNotTrusting() error {
	return usererr.New("Home Assistant needs to know about your lab before it's made public. Follow the steps on its page, then choose Check.")
}

// machineStays is why Home Assistant can't be moved.
const machineStays = "Roostack can't move Home Assistant to another server yet. Make a backup in Home Assistant itself, remove it here, set it up on the other server, and restore that backup there."
