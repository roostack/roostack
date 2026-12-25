// Package usb lists the USB devices plugged in to this server that a
// virtual machine could be given (SPEC.md §8.7), and tells one from
// another.
package usb

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Device names one USB device by what it says it is.
type Device struct {
	Vendor  string `json:"vendor" yaml:"vendor"`   // four hexadecimal digits
	Product string `json:"product" yaml:"product"` // the same
	Serial  string `json:"serial,omitempty" yaml:"serial,omitempty"`
}

var (
	idRe     = regexp.MustCompile(`^[0-9a-f]{4}$`)
	serialRe = regexp.MustCompile(`^[\x20-\x7e]{0,126}$`)
)

func (d Device) Validate() error {
	if !idRe.MatchString(d.Vendor) || !idRe.MatchString(d.Product) || !serialRe.MatchString(d.Serial) {
		return errors.New("that isn't a USB device's vendor, product, and serial number")
	}
	return nil
}

// Plugged is a USB device that's plugged in and could be a virtual machine's.
type Plugged struct {
	Device
	// Name is what its maker calls it.
	Name string `json:"name"`
	// Node is its file.
	Node string `json:"node"`
}

// Find is the one plugged-in device that's d.
func Find(all []Plugged, d Device) (Plugged, error) {
	var found []Plugged
	for _, u := range all {
		if u.Device == d {
			found = append(found, u)
		}
	}
	switch len(found) {
	case 0:
		return Plugged{}, fmt.Errorf("That USB device isn't plugged in.")
	case 1:
		return found[0], nil
	}
	return Plugged{}, fmt.Errorf("There are %d USB devices the same as that one, and nothing tells them apart, so leave only one plugged in.", len(found))
}

// Devices are the USB devices a virtual machine could have.
func Devices() ([]Plugged, error) { return devices("/sys/bus/usb/devices") }

// devices reads them from the kernel's folder of devices. A device
// that's (or is also) a hub, a drive, a keyboard or mouse, or a network
// card is left out: the server may be using it.
func devices(dir string) ([]Plugged, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	read := func(dev, name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, dev, name))
		return strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
	}
	var out []Plugged
	for _, e := range entries {
		dev := e.Name()
		// 1-4.2 is a device, 1-4.2:1.0 one of its interfaces, and usb1 the
		// computer's own.
		if strings.Contains(dev, ":") || strings.HasPrefix(dev, "usb") {
			continue
		}
		bus, err1 := strconv.Atoi(read(dev, "busnum"))
		num, err2 := strconv.Atoi(read(dev, "devnum"))
		u := Plugged{Device: Device{Vendor: read(dev, "idVendor"), Product: read(dev, "idProduct"), Serial: read(dev, "serial")}}
		if err1 != nil || err2 != nil || u.Validate() != nil {
			continue
		}
		classes := []string{read(dev, "bDeviceClass")}
		for _, i := range entries {
			if strings.HasPrefix(i.Name(), dev+":") {
				classes = append(classes, read(i.Name(), "bInterfaceClass"))
			}
		}
		if slices.ContainsFunc(classes, func(c string) bool { return slices.Contains(notGiven, c) }) || network(dir, dev, entries) {
			continue
		}
		u.Name = strings.TrimSpace(read(dev, "manufacturer") + " " + read(dev, "product"))
		if u.Name == "" {
			u.Name = "USB device " + u.Vendor + ":" + u.Product
		}
		u.Node = fmt.Sprintf("/dev/bus/usb/%03d/%03d", bus, num)
		out = append(out, u)
	}
	return out, nil
}

// notGiven are the USB classes of keyboards and mice, drives, and hubs.
var notGiven = []string{"03", "08", "09"}

// network says whether dev is a network card, by the "net" folder a
// network driver gives one of its interfaces.
func network(dir, dev string, entries []fs.DirEntry) bool {
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		if !strings.HasPrefix(e.Name(), dev+":") {
			return false
		}
		_, err := os.Stat(filepath.Join(dir, e.Name(), "net"))
		return err == nil
	})
}
