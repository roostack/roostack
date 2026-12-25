package node

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/usb"
)

func TestMachineHost(t *testing.T) {
	if runtime.GOOS != "linux" || len(agent.MachinePackages[runtime.GOARCH]) == 0 {
		t.Skip("reads this computer's memory, and needs a processor it's offered on")
	}
	wasKVM, wasCard, wasUSB, wasPublic := kvmDevice, homeCard, usbDevs, publicIPv4
	t.Cleanup(func() { kvmDevice, homeCard, usbDevs, publicIPv4 = wasKVM, wasCard, wasUSB, wasPublic })
	there := filepath.Join(t.TempDir(), "kvm")
	os.WriteFile(there, nil, 0o600)
	n := &Local{Log: slog.New(slog.DiscardHandler)}
	mem, err := n.MemoryInfo(context.Background())
	if err != nil || mem.Total < machineLeast {
		t.Skip("this computer has too little memory")
	}
	for want, set := range map[string]func(){
		"":             func() {},
		MachineNoKVM:   func() { kvmDevice = there + "-none" },
		MachineWiFi:    func() { homeCard = func() (string, error) { return "", agent.ErrNoCable } },
		MachineNetwork: func() { homeCard = func() (string, error) { return "", os.ErrNotExist } },
		MachineCloud:   func() { publicIPv4 = func() bool { return true } },
	} {
		kvmDevice, homeCard, publicIPv4 = there, func() (string, error) { return "eth0", nil }, func() bool { return false }
		usbDevs = func() ([]usb.Plugged, error) { return []usb.Plugged{{Name: "stick"}}, nil }
		set()
		if h, err := n.MachineHost(context.Background()); err != nil || h.Problem != want || h.Total != mem.Total || len(h.USB) != 1 {
			t.Errorf("want %q: %+v %v", want, h, err)
		}
	}
}
