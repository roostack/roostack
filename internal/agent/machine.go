package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"roostack.cloud/roostack/internal/systemd"
	"roostack.cloud/roostack/internal/usb"
)

// Home Assistant's virtual machine (docs/HOME-ASSISTANT-PLAN.md, SPEC.md
// §8.7). The roostack user's supervisor (internal/machine) looks after it;
// the agent does only what needs root: installing QEMU, the machine's
// device on the home network, its unit, and handing it a USB device.
//
// QEMU's command line is written here. The roostack user chooses only
// numbers, a network card's address, and a folder, so a caller can't have
// QEMU open another file or run anything as another user. QEMU runs as
// MachineUser, which owns nothing.

const (
	// MachineUser runs QEMU. The roostack package makes it (postinst).
	MachineUser = "roostack-vm"
	// MachineUnit is the machine's system unit, made when it starts.
	MachineUnit = "roostack-home-assistant"
	// MachineTap is its device on the home network. Its name doesn't start
	// with "roostack", which the firewall knows as Roostack's own networks.
	MachineTap = "ha-vm"
	// MachinePort is where the server's own loopback address leads to the
	// machine's web page: one machine on a server, so one port.
	MachinePort = 18123
	// MachineRoot is where the machine's folder must be. Only the roostack
	// user can get into it, which is what keeps the files there from the
	// server's other users (Supervisor's Prepare makes them writable).
	MachineRoot = "/srv/roostack/services"

	machineInstallUnit = "roostack-machine-install"
)

// Files in the machine's folder that QEMU uses.
const (
	MachineDisk = "disk.qcow2"
	MachineVars = "vars.fd"
	MachineQMP  = "qmp.sock"
	// MachineBackupQMP is a second control socket, for a backup: each
	// takes one caller at a time.
	MachineBackupQMP = "backup.sock"
	MachineGuest     = "guest.sock"
	// MachineCopyDir is where a backup's copies go.
	MachineCopyDir = "backup"
)

// MachinePackages are the Debian packages a virtual machine needs, only
// installed when someone chooses one (the maintainer, 2026-12-25).
var MachinePackages = map[string][]string{"amd64": {"qemu-system-x86", "ovmf"}}

// machineFirmware is ovmf's, and MachineVarsTemplate the settings a new
// machine's vars.fd starts as.
const (
	machineQEMU         = "/usr/bin/qemu-system-x86_64"
	machineFirmware     = "/usr/share/OVMF/OVMF_CODE_4M.fd"
	MachineVarsTemplate = "/usr/share/OVMF/OVMF_VARS_4M.fd"
)

// Machine is the virtual machine to start (PUT /v1/machine).
type Machine struct {
	// Dir holds its files: a folder below MachineRoot.
	Dir string `json:"dir"`
	// MemoryMB and CPUs are what it gets.
	MemoryMB int `json:"memory_mb"`
	CPUs     int `json:"cpus"`
	// MAC is its network card's address on the home network.
	MAC string `json:"mac"`
}

// machineMAC is an address in QEMU's own range.
var machineMAC = regexp.MustCompile(`^52:54:00(:[0-9a-f]{2}){3}$`)

// machineDir is <service>/<storage>, of plain names.
var machineDir = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}/[a-z][a-z0-9-]{0,62}$`)

func (m Machine) Validate() error {
	rel, ok := strings.CutPrefix(m.Dir, MachineRoot+"/")
	switch {
	case !ok || !machineDir.MatchString(rel):
		return fmt.Errorf("the machine's folder must be a service's, in %s", MachineRoot)
	case m.MemoryMB < 1024 || m.MemoryMB > 256<<10:
		return errors.New("the machine's memory must be from 1 GB to 256 GB")
	case m.CPUs < 1 || m.CPUs > 64:
		return errors.New("the machine's processors must be from 1 to 64")
	case !machineMAC.MatchString(m.MAC):
		return errors.New("the machine's network address must start with 52:54:00")
	}
	return nil
}

func (m Machine) logAttrs() []any {
	return []any{"dir", m.Dir, "memory_mb", m.MemoryMB, "cpus", m.CPUs}
}

// MachineStatus is GET /v1/machine's answer.
type MachineStatus struct {
	// Installed: QEMU and its firmware are there.
	Installed bool `json:"installed"`
	Running   bool `json:"running"`
	// Failed: it ended with an error, and Log is what it said. One that was
	// shut down from inside just isn't running.
	Failed bool   `json:"failed,omitempty"`
	Log    string `json:"log,omitempty"`
}

// USBRequest names the USB device to hand over (POST /v1/machine/usb).
type USBRequest struct{ usb.Device }

func (r USBRequest) logAttrs() []any {
	return []any{"vendor", r.Vendor, "product", r.Product, "serial", r.Serial}
}

// USBNode is a USB device's file (/dev/bus/usb/001/005).
type USBNode struct {
	Path string `json:"path"`
}

// InstallMachine installs QEMU and its firmware, from Debian, in a unit of
// its own outside the agent's sandbox, as OS updates are. It waits for
// another run of apt to finish.
func (h LinuxHost) InstallMachine() error {
	pkgs := MachinePackages[runtime.GOARCH]
	if len(pkgs) == 0 {
		return refuse("Roostack can't run a virtual machine on this kind of processor yet.")
	}
	if machineInstalled() {
		return nil
	}
	const script = `apt-get update -q && exec apt-get install -y -q --no-install-recommends -o DPkg::Lock::Timeout=1200 -- "$@"`
	args := []string{"--unit=" + machineInstallUnit, "--wait", "--pipe", "--quiet", "--collect", systemd.NoExpand,
		"--setenv=DEBIAN_FRONTEND=noninteractive", "--", "sh", "-c", script, "install"}
	out, err := exec.Command("systemd-run", append(args, pkgs...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("installing %s: %w: %s", strings.Join(pkgs, " and "), err, tail(string(out), 1500))
	}
	if !machineInstalled() {
		return fmt.Errorf("%s were installed, but %s isn't there", strings.Join(pkgs, " and "), machineQEMU)
	}
	return nil
}

func machineInstalled() bool {
	for _, f := range []string{machineQEMU, machineFirmware, MachineVarsTemplate} {
		if _, err := os.Stat(f); err != nil {
			return false
		}
	}
	return true
}

// tail is the last n bytes of s.
func tail(s string, n int) string { return strings.TrimSpace(s[max(0, len(s)-n):]) }

// MachineStatus says whether the machine is running.
func (h LinuxHost) MachineStatus() (MachineStatus, error) {
	st := MachineStatus{Installed: machineInstalled(), Running: machineRunning()}
	if !st.Running && exec.Command("systemctl", "is-failed", "--quiet", MachineUnit+".service").Run() == nil {
		st.Failed = true
		st.Log = machineLog()
	}
	return st, nil
}

// machineLog is the end of the log of the machine's last run: what QEMU
// said, and what systemd said of its unit.
func machineLog() string {
	id, _ := exec.Command("systemctl", "show", "--property=InvocationID", "--value", MachineUnit+".service").Output()
	run := strings.TrimSpace(string(id))
	if run == "" {
		return ""
	}
	out, _ := exec.Command("journalctl", "_SYSTEMD_INVOCATION_ID="+run, "+", "INVOCATION_ID="+run,
		"--lines=20", "--output=cat", "--no-pager", "--quiet").Output()
	return tail(string(out), 4000)
}

func machineRunning() bool {
	return exec.Command("systemctl", "is-active", "--quiet", MachineUnit+".service").Run() == nil
}

// StartMachine makes the machine's device on the home network and starts
// its unit. One that's running already is left as it is.
func (h LinuxHost) StartMachine(m Machine) error {
	if !machineInstalled() {
		return refuse("The programs that run virtual machines aren't installed.")
	}
	if machineRunning() {
		return nil
	}
	if _, err := user.Lookup(MachineUser); err != nil {
		return fmt.Errorf("the user that runs virtual machines is missing: %w", err)
	}
	tap, err := makeTap(m.MAC)
	if err != nil {
		return err
	}
	// The last run's, if it failed: it's kept until now, to say why.
	exec.Command("systemctl", "reset-failed", MachineUnit+".service").Run()
	args := append(machineUnitArgs(m, tap, h.UID), machineArgs(m)...)
	if out, err := exec.Command("systemd-run", args...).CombinedOutput(); err != nil {
		removeTap()
		return fmt.Errorf("starting the virtual machine: %w: %s", err, tail(string(out)+"\n"+machineLog(), 1500))
	}
	return nil
}

// machineUnitArgs are systemd-run's for the machine's unit: the sandbox
// around QEMU, which has one of its own too (-sandbox).
//
// At a shutdown, systemd stops units in the opposite order to their start,
// so Before= has the roostack user's manager stop first, whose supervisor
// shuts Home Assistant down properly.
func machineUnitArgs(m Machine, tap string, uid int) []string {
	args := []string{"--unit=" + MachineUnit, "--description=Home Assistant's virtual machine", "--quiet",
		systemd.NoExpand, "--service-type=exec"}
	for _, p := range []string{
		fmt.Sprintf("Before=user@%d.service", uid),
		"User=" + MachineUser, "SupplementaryGroups=kvm",
		// The home network's device, opened by systemd: QEMU gets it as its
		// file descriptor 3, and can't open another.
		"OpenFile=" + tap + ":tap",
		// Of /srv, only its own folder. BindPaths follows a symlink, and the
		// roostack user can make one there, so what was bound must be the
		// roostack user's: nothing is shown that it couldn't read itself.
		"TemporaryFileSystem=/srv:ro", "BindPaths=" + m.Dir,
		fmt.Sprintf(`ExecStartPre=/bin/sh -c '[ "$(stat -c %%u %s)" = %d ]'`, m.Dir, uid),
		// Its files are for the roostack user too (MachineRoot).
		"UMask=0000",
		"NoNewPrivileges=yes", "ProtectSystem=strict", "ProtectHome=yes", "PrivateTmp=yes", "ProtectProc=invisible",
		"ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes", "ProtectControlGroups=yes",
		"ProtectClock=yes", "ProtectHostname=yes", "RestrictSUIDSGID=yes", "RestrictNamespaces=yes", "RestrictRealtime=yes",
		"LockPersonality=yes", "CapabilityBoundingSet=", "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK",
		// Its web page comes in on the server's own address, and QEMU makes
		// no connections of its own.
		"IPAddressDeny=any", "IPAddressAllow=localhost",
		// The home network's device is root's, so only systemd can open it.
		"DevicePolicy=closed", "DeviceAllow=" + tap + " rw", "DeviceAllow=/dev/kvm rw", "DeviceAllow=char-usb_device rw",
		"KillMode=mixed", "TimeoutStopSec=30",
	} {
		args = append(args, "--property="+p)
	}
	return append(args, "--")
}

// The machine's private link to its server. QEMU's own choice, 10.0.2.0/24,
// is a home network's too now and then, and Home Assistant would then
// answer its server on the wrong card, so this is one that's hardly ever
// used. MachineProxy is the server's address on it, which Home Assistant
// is told to trust (SPEC.md §8.7): changing it would break that.
const (
	machineNet   = "10.213.114.0/24"
	MachineProxy = "10.213.114.2"
)

// machineArgs are QEMU's: a PC with UEFI firmware, as Home Assistant OS
// expects, with two network cards: one on the home network, and one only
// the server can reach, for its web page.
func machineArgs(m Machine) []string {
	in := func(name string) string { return filepath.Join(m.Dir, name) }
	return []string{machineQEMU, "-name", "home-assistant", "-nodefaults", "-no-user-config",
		"-machine", "q35,accel=kvm", "-cpu", "host", "-smp", strconv.Itoa(m.CPUs), "-m", strconv.Itoa(m.MemoryMB),
		"-device", "virtio-balloon-pci,free-page-reporting=on",
		"-drive", "if=pflash,format=raw,readonly=on,file=" + machineFirmware,
		"-drive", "if=pflash,format=raw,file=" + in(MachineVars),
		"-device", "virtio-scsi-pci",
		"-drive", "if=none,id=disk,format=qcow2,discard=unmap,detect-zeroes=unmap,file=" + in(MachineDisk),
		"-device", "scsi-hd,drive=disk",
		"-netdev", "tap,id=home,fd=3,vhost=off", "-device", "virtio-net-pci,netdev=home,mac=" + m.MAC,
		"-netdev", fmt.Sprintf("user,id=server,restrict=on,ipv6=off,net=%s,host=%s,hostfwd=tcp:127.0.0.1:%d-:80", machineNet, MachineProxy, MachinePort),
		"-device", "virtio-net-pci,netdev=server,mac=52:54:00:00:00:02",
		"-device", "virtio-serial", "-chardev", "socket,id=guest,path=" + in(MachineGuest) + ",server=on,wait=off",
		"-device", "virtserialport,chardev=guest,name=org.qemu.guest_agent.0",
		"-device", "qemu-xhci,id=usb", "-qmp", "unix:" + in(MachineQMP) + ",server=on,wait=off",
		"-qmp", "unix:" + in(MachineBackupQMP) + ",server=on,wait=off",
		"-display", "none", "-serial", "none",
		"-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny"}
}

// makeTap makes the machine's device on the home network: a macvtap on
// the network card, so the machine is a device of its own there without
// changing how the server is connected. It returns the device's file.
func makeTap(mac string) (string, error) {
	card, err := homeCard("/sys/class/net", "/proc/net/route")
	if err != nil {
		return "", err
	}
	removeTap()
	for _, args := range [][]string{
		{"link", "add", "link", card, "name", MachineTap, "address", mac, "type", "macvtap", "mode", "bridge"},
		// It's the machine's, so the server takes no address on it.
		{"link", "set", MachineTap, "addrgenmode", "none"},
		// Devices announce themselves by multicast, which a macvtap drops
		// unless the machine's own card asked for it in a way QEMU passes on.
		{"link", "set", MachineTap, "allmulticast", "on", "up"},
	} {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			removeTap()
			return "", fmt.Errorf("making the virtual machine's device on the home network: ip %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
		}
	}
	index, err := os.ReadFile(filepath.Join("/sys/class/net", MachineTap, "ifindex"))
	if err != nil {
		return "", err
	}
	return "/dev/tap" + strings.TrimSpace(string(index)), nil
}

func removeTap() { exec.Command("ip", "link", "del", MachineTap).Run() }

// ErrNoCable is a server that's connected by Wi-Fi.
var ErrNoCable = errors.New("This server is connected by Wi-Fi, which can't carry a virtual machine's own connection. Connect it by cable first.")

// homeCard is the network card with the server's default route, which has
// to be a wired one: Wi-Fi carries only the server's own address. sys and
// routes are /sys/class/net and /proc/net/route.
func homeCard(sys, routes string) (string, error) {
	data, err := os.ReadFile(routes)
	if err != nil {
		return "", err
	}
	card, best := "", 0
	for _, line := range strings.Split(string(data), "\n") {
		// Iface Destination Gateway Flags RefCnt Use Metric Mask ...
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		metric, err := strconv.Atoi(f[6])
		if err != nil || strings.HasPrefix(f[0], "roostack") {
			continue
		}
		if card == "" || metric < best {
			card, best = f[0], metric
		}
	}
	if card == "" {
		return "", refuse("This server isn't connected to a network.")
	}
	for _, sign := range []string{"wireless", "phy80211"} {
		if _, err := os.Stat(filepath.Join(sys, card, sign)); err == nil {
			return "", refusal{ErrNoCable}
		}
	}
	return card, nil
}

// HomeCard is this server's wired network card, for saying whether it can
// run a virtual machine; the error says why not, for people.
func HomeCard() (string, error) { return homeCard("/sys/class/net", "/proc/net/route") }

// StopMachine stops the machine as pulling its plug would: its supervisor
// has shut Home Assistant down first (internal/machine). Its device on the
// home network goes too.
func (h LinuxHost) StopMachine() error {
	if machineRunning() {
		if out, err := exec.Command("systemctl", "stop", MachineUnit+".service").CombinedOutput(); err != nil {
			return fmt.Errorf("stopping the virtual machine: %w: %s", err, bytes.TrimSpace(out))
		}
	}
	exec.Command("systemctl", "reset-failed", MachineUnit+".service").Run()
	removeTap()
	return nil
}

// GiveUSB hands a USB device to the virtual machine: its file becomes
// MachineUser's until it's unplugged or the server restarts. Only one a
// person would give it: not a hub, a drive, or a keyboard.
func (h LinuxHost) GiveUSB(d usb.Device) (USBNode, error) {
	u, err := user.Lookup(MachineUser)
	if err != nil {
		return USBNode{}, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return USBNode{}, err
	}
	all, err := usb.Devices()
	if err != nil {
		return USBNode{}, err
	}
	found, err := usb.Find(all, d)
	if err != nil {
		return USBNode{}, refusal{err}
	}
	return USBNode{Path: found.Node}, os.Chown(found.Node, uid, -1)
}
