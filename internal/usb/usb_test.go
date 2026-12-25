package usb

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDevices(t *testing.T) {
	dir := t.TempDir()
	add := func(dev string, files map[string]string) {
		os.MkdirAll(filepath.Join(dir, dev), 0o755)
		for f, v := range files {
			os.WriteFile(filepath.Join(dir, dev, f), []byte(v+"\n"), 0o644)
		}
	}
	id := func(class, vendor, name string) map[string]string {
		return map[string]string{"busnum": "1", "devnum": "5", "idVendor": vendor, "idProduct": "ea60", "bDeviceClass": class, "manufacturer": "Acme", "product": name, "serial": "s-" + vendor}
	}
	add("usb1", id("09", "1d6b", "root hub"))
	add("1-1", id("00", "10c4", "Zigbee"))
	add("1-1:1.0", map[string]string{"bInterfaceClass": "ff"})
	add("1-2", id("00", "0781", "Drive"))
	add("1-2:1.0", map[string]string{"bInterfaceClass": "08"})
	add("1-3", id("00", "046d", "Keyboard"))
	add("1-3:1.0", map[string]string{"bInterfaceClass": "03"})
	add("1-4", id("09", "05e3", "Hub"))
	add("1-5", id("00", "0bda", "Ethernet"))
	add("1-5:1.0/net/eth1", nil)
	got, err := devices(dir)
	if err != nil || len(got) != 1 || got[0].Name != "Acme Zigbee" || got[0].Serial != "s-10c4" || got[0].Node != "/dev/bus/usb/001/005" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := Find(got, got[0].Device); err != nil {
		t.Error(err)
	}
	if _, err := Find(got, Device{Vendor: "10c4", Product: "ea60"}); err == nil {
		t.Error("found one with another serial number")
	}
	if _, err := Find(append(got, got[0]), got[0].Device); err == nil {
		t.Error("chose between two that are the same")
	}
	if got, err := devices(filepath.Join(dir, "none")); err != nil || len(got) != 0 {
		t.Errorf("a server without USB: %v %v", got, err)
	}
	for _, d := range []Device{{Vendor: "10c4"}, {Vendor: "10C4", Product: "ea60"}, {Vendor: "10c4", Product: "ea60", Serial: "a\nb"}} {
		if d.Validate() == nil {
			t.Errorf("%+v is taken", d)
		}
	}
}
