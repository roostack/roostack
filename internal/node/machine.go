package node

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/usb"
)

// Home Assistant's virtual machine on this server (SPEC.md §8.7): whether
// the server can run one, and how the one it runs is.

// Machine is a server that may run Home Assistant's virtual machine.
type Machine interface {
	// MachineHost says whether it can, and what could be plugged in to it.
	MachineHost(ctx context.Context) (MachineHost, error)
	// MachineStatus is how a service's machine is.
	MachineStatus(ctx context.Context, service string) (machine.Status, error)
	// CheckMachine asks a service's Home Assistant whether it takes
	// visitors' addresses from Roostack.
	CheckMachine(ctx context.Context, service string) (ExistingCheck, error)
}

// Why a server can't run a virtual machine (MachineHost.Problem).
const (
	MachineProcessor = "processor" // not one Roostack can do this on yet
	MachineNoKVM     = "kvm"       // virtualisation is off, or it has none
	MachineMemory    = "memory"
	MachineWiFi      = "wifi"
	MachineCloud     = "cloud"
	MachineNetwork   = "network" // no network card can be found
	MachineDisk      = "disk"
)

// MachineHost is what a server has for a virtual machine.
type MachineHost struct {
	// Problem is why it can't run one, or "".
	Problem string `json:"problem,omitempty"`
	// Detail is what the server said of it, for the Details.
	Detail string        `json:"detail,omitempty"`
	Total  int64         `json:"total"` // memory
	Free   int64         `json:"free"`  // memory that's available now
	USB    []usb.Plugged `json:"usb,omitempty"`
}

// machineLeast is the smallest server it's offered on: one sold as having
// 8 GB, some of which its firmware keeps (the maintainer, 2026-12-25).
const machineLeast = 7 << 30

// Replaced by tests.
var (
	kvmDevice = "/dev/kvm"
	homeCard  = agent.HomeCard
	usbDevs   = usb.Devices
)

var _ Machine = (*Local)(nil)

// Machine is this server.
func (n *Local) Machine() Machine { return n }

// MachineHost looks at this server.
func (n *Local) MachineHost(ctx context.Context) (MachineHost, error) {
	var h MachineHost
	mem, err := n.MemoryInfo(ctx)
	if err != nil {
		return h, err
	}
	h.Total, h.Free = mem.Total, mem.Available
	if h.USB, err = usbDevs(); err != nil {
		n.Log.Warn("reading which USB devices are plugged in", "err", err)
	}
	card := func() error { _, err := homeCard(); return err }
	switch _, kvm := os.Stat(kvmDevice); {
	case len(agent.MachinePackages[runtime.GOARCH]) == 0:
		h.Problem = MachineProcessor
	case publicIPv4():
		h.Problem = MachineCloud
	case kvm != nil:
		h.Problem, h.Detail = MachineNoKVM, kvm.Error()
	case mem.Total < machineLeast:
		h.Problem = MachineMemory
	default:
		if err := card(); err != nil {
			h.Problem, h.Detail = MachineNetwork, err.Error()
			if errors.Is(err, agent.ErrNoCable) {
				h.Problem = MachineWiFi
			}
		}
	}
	return h, nil
}

// machineDir is where a service's virtual machine is, if it has one.
func (n *Local) machineDir(name string) (string, error) {
	s, ok := n.service(name)
	if !ok || !s.Package.IsMachine() {
		return "", ErrNotFound
	}
	return generate.StoragePath(n.currentLab(), s.Package, s.Instance, pkgspec.MachineStorage), nil
}

// MachineStatus reads what its supervisor last wrote.
func (n *Local) MachineStatus(_ context.Context, name string) (machine.Status, error) {
	dir, err := n.machineDir(name)
	if err != nil {
		return machine.Status{}, err
	}
	return machine.ReadStatus(dir)
}

// CheckMachine asks it as Caddy would.
func (n *Local) CheckMachine(ctx context.Context, name string) (ExistingCheck, error) {
	if _, err := n.machineDir(name); err != nil {
		return ExistingCheck{}, err
	}
	return probeExisting(ctx, instance.Existing{Scheme: "http", Address: "127.0.0.1", Port: agent.MachinePort}), nil
}

// machineState is a service's state from its virtual machine's own, while
// its supervisor's unit is running: its containers' units say when they've
// started, but this one runs from the first download on.
func (n *Local) machineState(name, units string) string {
	dir, err := n.machineDir(name)
	if err != nil || units != "running" {
		return units
	}
	st, err := machine.ReadStatus(dir)
	if err != nil {
		return units
	}
	switch st.Stage {
	case machine.Running:
		return units
	case machine.Failed:
		return "failed"
	}
	return "starting"
}

// The lab API.
const (
	machineHostPath   = "/v1/machine/host"
	machineStatusPath = "/v1/machine/{service}"
	machineCheckPath  = "/v1/machine/{service}/check"
)

// Machine asks the server.
func (r *Remote) Machine() Machine { return r }

// notThere turns the 404 of a server from before a feature into
// ErrNotFound.
func notThere(err error) error {
	if re := (*labnet.RemoteError)(nil); errors.As(err, &re) && re.Status == http.StatusNotFound {
		return ErrNotFound
	}
	return err
}

func (r *Remote) MachineHost(ctx context.Context) (MachineHost, error) {
	var out MachineHost
	err := r.call(ctx, http.MethodGet, machineHostPath, nil, &out)
	return out, notThere(err)
}

func (r *Remote) MachineStatus(ctx context.Context, service string) (machine.Status, error) {
	var out machine.Status
	err := r.call(ctx, http.MethodGet, "/v1/machine/"+service, nil, &out)
	return out, notThere(err)
}

func (r *Remote) CheckMachine(ctx context.Context, service string) (ExistingCheck, error) {
	var out ExistingCheck
	err := r.call(ctx, http.MethodPost, "/v1/machine/"+service+"/check", struct{}{}, &out)
	return out, notThere(err)
}

// machineRoutes serves Machine on the lab API.
func (s *Server) machineRoutes(handle handleFunc) {
	m := capRoute(handle, offered(s.Node.Machine))
	m("GET "+machineHostPath, func(x Machine, r *http.Request) (any, error) { return x.MachineHost(r.Context()) })
	m("GET "+machineStatusPath, func(x Machine, r *http.Request) (any, error) { return x.MachineStatus(r.Context(), svcOf(r)) })
	m("POST "+machineCheckPath, func(x Machine, r *http.Request) (any, error) { return x.CheckMachine(r.Context(), svcOf(r)) })
}
