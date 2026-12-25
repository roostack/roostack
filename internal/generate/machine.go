package generate

import (
	"fmt"
	"path/filepath"
	"strings"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/quadlet"
)

// Home Assistant (SPEC.md §8.7): in place of containers, a unit for its
// virtual machine's supervisor (internal/machine), and the forwarder
// existing services have, leading to the machine.

// BootDropIns is SocketsDropIns for what the roostack user's systemd
// starts once its sockets are open.
const BootDropIns = "default.target.d"

// StepMachine is the backup step that copies a virtual machine's disk
// (PrepareStep.Type), from its folder (Source) to one inside it (Target).
const StepMachine = "machine"

// MachineUnit is the unit of a service's virtual machine's supervisor.
func MachineUnit(service string) string { return "roostack-" + service + "-machine.service" }

// machine generates Home Assistant's units, after storage.
func (g *gen) machine() error {
	m := g.inst.Machine
	dir := g.storagePath(pkgspec.MachineStorage)
	args := []string{"/usr/bin/roostack", "machine", "run", "-dir", dir, "-memory", fmt.Sprint(m.MemoryMB)}
	for _, u := range m.USB {
		args = append(args, "-usb", u.Vendor+":"+u.Product+":"+u.Serial)
	}
	for i, a := range args {
		args[i] = quoteArg(a)
	}
	unit := MachineUnit(g.name)
	var service quadlet.Unit
	service.Section("Unit").Add("Description", "Roostack "+g.name+": looks after its virtual machine")
	ss := service.Section("Service")
	ss.Add("Slice", ServiceSlice(g.name))
	ss.Add("Type", "exec")
	ss.Add("ExecStart", strings.Join(args, " "))
	// Not when Home Assistant was shut down from inside, which someone did
	// on purpose.
	ss.Add("Restart", "on-failure")
	ss.Add("RestartSec", "20")
	// Home Assistant shuts itself down first.
	ss.Add("TimeoutStopSec", fmt.Sprint(int(machine.StopTimeout.Seconds())))
	ss.Add("NoNewPrivileges", "yes")
	var boot quadlet.Unit
	boot.Section("Unit").Add("Wants", unit)
	if err := g.addUserUnits(userUnit{unit, &service},
		userUnit{BootDropIns + "/" + strings.TrimSuffix(unit, ".service") + ".conf", &boot}); err != nil {
		return err
	}
	g.out.Units = append(g.out.Units, unit)

	g.out.Backup.Prepare = append(g.out.Backup.Prepare, PrepareStep{Type: StepMachine, Source: dir, Target: machine.CopyDir(dir)})
	for _, name := range machine.NotBackedUp {
		g.out.Backup.Exclude = append(g.out.Backup.Exclude, filepath.Join(dir, name))
	}
	return g.forwarder(fmt.Sprintf("127.0.0.1:%d", agent.MachinePort))
}

// quoteArg quotes a value for a unit's command line (systemd.syntax(7)).
// quadlet.Unit escapes its % signs, as for every value.
// A USB device's serial number is whatever its maker wrote there.
func quoteArg(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`).Replace(s)
	return `"` + s + `"`
}
