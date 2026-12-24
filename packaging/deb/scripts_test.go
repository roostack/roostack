// Package deb tests the Debian package's maintainer scripts, with stand-ins
// for the commands they run.
package deb

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// host is where a script runs: its /etc and /var are in root, and calls is
// what it ran.
type host struct {
	t    *testing.T
	root string
}

// newHost has stand-ins that write down how they were called. The roostack
// user's manager is in state once asked to stop.
func newHost(t *testing.T, state string) *host {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the scripts are for Debian")
	}
	h := &host{t, t.TempDir()}
	for name, body := range map[string]string{
		"systemctl": `[ "$1" != show ] || echo ` + state, "loginctl": "", "id": "echo 997",
		"timeout": `shift; exec "$@"`,
	} {
		h.write("bin/"+name, "#!/bin/sh\necho "+name+` "$@" >>`+h.root+"/calls\n"+body+"\n")
	}
	h.write("etc/apt/sources.list.d/roostack.sources", "Types: deb\n")
	return h
}

func (h *host) write(name, data string) {
	h.t.Helper()
	p := filepath.Join(h.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// run runs a maintainer script as dpkg would, giving what it printed and
// the commands it ran.
func (h *host) run(script string, args ...string) (out, calls string) {
	h.t.Helper()
	data, err := os.ReadFile(script)
	if err != nil {
		h.t.Fatal(err)
	}
	// Never this computer's own files, whoever runs the tests.
	h.write(script, strings.NewReplacer(" /etc/", " "+h.root+"/etc/", "=/etc/", "="+h.root+"/etc/", " /var/lib/", " "+h.root+"/var/lib/").Replace(string(data)))
	os.Remove(filepath.Join(h.root, "calls"))
	cmd := exec.Command("/bin/sh", append([]string{filepath.Join(h.root, script)}, args...)...)
	cmd.Env = []string{"PATH=" + filepath.Join(h.root, "bin") + ":/usr/bin:/bin"}
	b, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("%s %v: %v\n%s", script, args, err, b)
	}
	c, _ := os.ReadFile(filepath.Join(h.root, "calls"))
	return string(b), string(c)
}

// Removing Roostack stops the services and keeps them from starting with
// the computer; upgrading or reinstalling it touches nothing.
func TestPrerm(t *testing.T) {
	h := newHost(t, "inactive")
	for _, args := range [][]string{{"remove"}, {"remove", "in-favour", "other", "1.0"}} {
		_, calls := h.run("prerm", args...)
		linger, stop := strings.Index(calls, "loginctl disable-linger roostack"), strings.Index(calls, "systemctl stop user@997.service")
		if linger < 0 || stop < linger || !strings.Contains(calls, "timeout 180 ") {
			t.Errorf("%v ran:\n%s", args, calls)
		}
	}
	for _, args := range [][]string{{"upgrade", "0.9.1"}, {"failed-upgrade", "0.9.0", "0.9.1"}, {"deconfigure", "in-favour", "other", "1.0"}} {
		if out, calls := h.run("prerm", args...); out+calls != "" {
			t.Errorf("%v ran:\n%s%s", args, out, calls)
		}
	}
}

// What postrm says is left is what's there.
func TestPostrmRemove(t *testing.T) {
	h := newHost(t, "inactive")
	out, _ := h.run("postrm", "remove")
	for _, want := range []string{"its services are stopped", "/srv/roostack", "https://help.roostack.cloud/stop-using/"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	for _, not := range []string{"SSH", "WireGuard", "DNS"} {
		if strings.Contains(out, not) {
			t.Errorf("%q, which isn't there, in:\n%s", not, out)
		}
	}
	h.write("etc/ssh/sshd_config.d/10-roostack.conf", "")
	h.write("etc/wireguard/roostack.conf", "")
	h.write("etc/wireguard/roostack-vpn.conf", "")
	h.write("var/lib/roostack/dns/names.json", "")
	out, _ = h.run("postrm", "remove")
	for _, want := range []string{"SSH", "WireGuard", "DNS"} {
		if strings.Count(out, want) != 1 {
			t.Errorf("want %q once in:\n%s", want, out)
		}
	}
	if out, _ := h.run("postrm", "upgrade", "0.9.1"); out != "" {
		t.Errorf("an upgrade says:\n%s", out)
	}

	// A service that hangs.
	if out, _ := newHost(t, "deactivating").run("postrm", "remove"); strings.Contains(out, "are stopped") || !strings.Contains(out, "systemctl kill") {
		t.Errorf("with services still stopping:\n%s", out)
	}
}
