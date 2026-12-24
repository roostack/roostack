package osupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// scripts/install.sh asks before installing on a computer that's already in
// use. Its commands are stubs here, and it has no terminal to ask on.
func TestInstallerChecksExisting(t *testing.T) {
	script, err := os.ReadFile("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	body, ok := strings.CutSuffix(string(script), "\nmain\n")
	if !ok {
		t.Fatal("install.sh doesn't end by calling main")
	}
	awk, err := exec.LookPath("awk")
	if err != nil {
		t.Skip("no awk")
	}
	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("no grep")
	}
	const quiet = `echo "LISTEN 0 128 0.0.0.0:22 0.0.0.0:*"; echo "LISTEN 0 128 127.0.0.1:8080 0.0.0.0:*"`
	const busy = `echo "LISTEN 0 128 0.0.0.0:445 0.0.0.0:*"; echo "LISTEN 0 511 [::]:80 [::]:*"`
	for _, tc := range []struct {
		name  string
		stubs map[string]string
		env   string
		ok    bool
		want  []string
	}{
		{name: "fresh", stubs: map[string]string{"ss": quiet}, ok: true},
		{name: "in use", stubs: map[string]string{"ss": busy, "docker": "", "pveversion": ""},
			want: []string{"Proxmox VE", "Docker", "TCP port 80", "TCP port 445", "ROOSTACK_EXISTING=yes sh"}},
		{name: "told to go on", stubs: map[string]string{"ss": busy}, env: "yes", ok: true,
			want: []string{"TCP port 445"}},
		{name: "installed", stubs: map[string]string{"ss": busy, "dpkg-query": "printf installed"}, ok: true},
		{name: "removed", stubs: map[string]string{"ss": busy, "dpkg-query": "printf config-files"},
			want: []string{"TCP port 80"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			for name, path := range map[string]string{"awk": awk, "grep": grep} {
				if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			for name, stub := range tc.stubs {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+stub+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("/bin/sh", "-c", body+"\ncheck_existing\n")
			cmd.Env = []string{"PATH=" + bin, "ROOSTACK_EXISTING=" + tc.env}
			// A session of its own has no terminal, even when the test has one.
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want success %v\n%s", err, tc.ok, out)
			}
			if len(tc.want) == 0 && len(out) != 0 {
				t.Errorf("output = %q, want none", out)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(out), w) {
					t.Errorf("output is missing %q:\n%s", w, out)
				}
			}
		})
	}
}
