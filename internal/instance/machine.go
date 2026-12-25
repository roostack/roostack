package instance

import (
	"errors"
	"fmt"

	"roostack.cloud/roostack/internal/usb"
)

// Machine is what's chosen for a service that runs in a virtual machine
// (Home Assistant, SPEC.md §8.7).
type Machine struct {
	// MemoryMB is the memory it has while it's running.
	MemoryMB int `yaml:"memory_mb" json:"memory_mb"`
	// USB are the server's USB devices it has, such as a Zigbee stick.
	USB []MachineUSB `yaml:"usb,omitempty" json:"usb,omitempty"`
	// TrustsProxy: Home Assistant has been told to trust the lab, and
	// Roostack has checked it, so it's told each visitor's own address. It
	// refuses every visitor if it's told before that. Needed before its
	// address can be public.
	TrustsProxy bool `yaml:"trusts_proxy,omitempty" json:"trusts_proxy,omitempty"`
}

// MachineUSB is a USB device, with what its maker calls it.
type MachineUSB struct {
	usb.Device `yaml:",inline"`
	Name       string `yaml:"name,omitempty" json:"name,omitempty"`
}

// The memory a machine can have: 2 GB is the least Home Assistant works
// with (the maintainer, 2026-12-25: 4 GB unless 2 GB is chosen).
const (
	MachineMemoryMin     = 2048
	MachineMemoryDefault = 4096
	MachineMemoryMax     = 64 << 10
	maxMachineUSB        = 8
)

// Check says why m can't be a machine's choices, or nil.
func (m *Machine) Check() error {
	if m.MemoryMB < MachineMemoryMin || m.MemoryMB > MachineMemoryMax {
		return fmt.Errorf("its memory must be from %d MB to %d MB", MachineMemoryMin, MachineMemoryMax)
	}
	if len(m.USB) > maxMachineUSB {
		return fmt.Errorf("it can have at most %d USB devices", maxMachineUSB)
	}
	seen := map[usb.Device]bool{}
	for _, u := range m.USB {
		if err := u.Validate(); err != nil {
			return err
		}
		if seen[u.Device] {
			return errors.New("it has the same USB device twice")
		}
		seen[u.Device] = true
	}
	return nil
}
