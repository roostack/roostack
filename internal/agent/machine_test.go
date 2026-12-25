package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/usb"
)

var testMachine = Machine{Dir: "/srv/roostack/services/home-assistant/machine", MemoryMB: 4096, CPUs: 2, MAC: "52:54:00:aa:bb:cc"}

func TestMachineValidate(t *testing.T) {
	if err := testMachine.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Machine){
		"outside":       func(m *Machine) { m.Dir = "/etc" },
		"climbing out":  func(m *Machine) { m.Dir = MachineRoot + "/../../etc/x" },
		"too deep":      func(m *Machine) { m.Dir += "/x" },
		"a unit's line": func(m *Machine) { m.Dir += "\nUser=root" },
		"an option":     func(m *Machine) { m.Dir += ",file=/etc/shadow" },
		"no memory":     func(m *Machine) { m.MemoryMB = 10 },
		"no processor":  func(m *Machine) { m.CPUs = 0 },
		"its address":   func(m *Machine) { m.MAC = "52:54:00:aa:bb:cc,x=y" },
	} {
		m := testMachine
		change(&m)
		if m.Validate() == nil {
			t.Errorf("%s: %+v is taken", name, m)
		}
	}
}

// QEMU runs as its own user, with only its folder, the network device it's
// handed, KVM, and USB, and its web page is only on the server itself.
func TestMachineArgs(t *testing.T) {
	unit := machineUnitArgs(testMachine, "/dev/tap7", 999)
	for _, want := range []string{"User=roostack-vm", "Before=user@999.service", "OpenFile=/dev/tap7:tap", "DevicePolicy=closed", "DeviceAllow=/dev/tap7 rw",
		"NoNewPrivileges=yes", "CapabilityBoundingSet=", "TemporaryFileSystem=/srv:ro", "BindPaths=" + testMachine.Dir, "IPAddressDeny=any"} {
		if !slices.Contains(unit, "--property="+want) {
			t.Errorf("the unit has no %s", want)
		}
	}
	if unit[len(unit)-1] != "--" {
		t.Error("QEMU's options could be taken for systemd-run's")
	}
	qemu := strings.Join(machineArgs(testMachine), " ")
	for _, want := range []string{"restrict=on", "hostfwd=tcp:127.0.0.1:18123-:80", "host=" + MachineProxy, "mac=52:54:00:aa:bb:cc", "-sandbox on"} {
		if !strings.Contains(qemu, want) {
			t.Errorf("QEMU has no %s", want)
		}
	}
}

func TestHomeCard(t *testing.T) {
	sys, routes := t.TempDir(), filepath.Join(t.TempDir(), "route")
	const head = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"
	row := func(card, dest, metric string) string {
		return card + "\t" + dest + "\t0101A8C0\t0003\t0\t0\t" + metric + "\t" + map[bool]string{true: "00000000", false: "00FFFFFF"}[dest == "00000000"] + "\t0\t0\t0\n"
	}
	os.MkdirAll(filepath.Join(sys, "eth0"), 0o755)
	os.MkdirAll(filepath.Join(sys, "wlan0/wireless"), 0o755)
	try := func(rows ...string) (string, error) {
		os.WriteFile(routes, []byte(head+strings.Join(rows, "")), 0o644)
		return homeCard(sys, routes)
	}
	// The one it uses is the one with the lowest metric.
	if card, err := try(row("wlan0", "00000000", "600"), row("eth0", "00000000", "100"), row("roostack0", "00000000", "1")); err != nil || card != "eth0" {
		t.Errorf("%q %v", card, err)
	}
	if _, err := try(row("wlan0", "00000000", "600"), row("eth0", "0001A8C0", "100")); !errors.Is(err, ErrNoCable) {
		t.Errorf("on Wi-Fi: %v", err)
	}
	if _, err := try(row("eth0", "0001A8C0", "100")); err == nil || errors.Is(err, ErrNoCable) {
		t.Errorf("no way out: %v", err)
	}
}

func TestMachineCalls(t *testing.T) {
	c, host := start(t, []uint32{uint32(os.Getuid())})
	ctx := context.Background()
	if err := c.InstallMachine(ctx); err != nil {
		t.Error(err)
	}
	if err := c.StartMachine(ctx, testMachine); err != nil || host.machine == nil || *host.machine != testMachine {
		t.Errorf("started %+v, %v", host.machine, err)
	}
	if st, err := c.MachineStatus(ctx); err != nil || !st.Running || !st.Installed {
		t.Errorf("%+v %v", st, err)
	}
	d := usb.Device{Vendor: "10c4", Product: "ea60", Serial: "abc"}
	if path, err := c.GiveUSB(ctx, d); err != nil || path != "/dev/bus/usb/001/005" || host.given != d {
		t.Errorf("%q %v, given %+v", path, err, host.given)
	}
	if err := c.StopMachine(ctx); err != nil || host.machine != nil {
		t.Errorf("stopped: %v", err)
	}
	bad := testMachine
	bad.Dir = "/etc"
	if err := c.StartMachine(ctx, bad); err == nil || host.machine != nil {
		t.Error("a machine in /etc was started")
	}
	if _, err := c.GiveUSB(ctx, usb.Device{Vendor: "../x"}); err == nil {
		t.Error("a device that isn't one was given")
	}
}
