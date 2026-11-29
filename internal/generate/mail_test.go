package generate

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/pkgtest"
)

// A package's mail part (SPEC.md §6.13): its env, rendered with .Mail,
// replaces the container's own; its password comes as a Podman secret
// Roostack makes on the service's server; the mail server's name points
// at the server (host-gateway, docs/ASSUMPTIONS.md V29). A container the
// mail part doesn't name gets none of it, and until the lab can send email
// no container does, though the password is made all the same.
func TestMail(t *testing.T) {
	p, err := pkgspec.Load(pkgtest.File("vaultwarden"))
	if err != nil {
		t.Fatal(err)
	}
	app := slices.Sorted(func(yield func(string) bool) {
		for k := range p.Containers {
			if !yield(k) {
				return
			}
		}
	})[0]
	p.Mail = &pkgspec.Mail{
		Env: map[string]map[string]string{app: {"SMTP_HOST": "{{ .Mail.Host }}", "SMTP_PORT": "{{ .Mail.Port }}",
			"SMTP_SECURITY": "off", "SMTP_USERNAME": "{{ .Mail.Username }}", "SMTP_FROM": "{{ .Mail.From }}", "SMTP_ADDR": "{{ .Mail.Address }}"}},
		Secrets: map[string]map[string]string{app: {"SMTP_PASSWORD": pkgspec.MailPassword}},
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	in, err := instance.Load(filepath.Join("testdata", "vaultwarden.instance.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Before the lab can send email: no settings, as an app without email.
	lab := testLab()
	out, err := Service(lab, p, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out.Quadlets {
		if strings.Contains(f.Content, "SMTP_") || strings.Contains(f.Content, "roostack-mail") {
			t.Errorf("%s has email settings before the lab can send:\n%s", f.Name, f.Content)
		}
	}
	if !out.Mail || !slices.Contains(out.Secrets, Secret{Name: "roostack-vaultwarden-mail-password", Generate: true}) {
		t.Errorf("before the lab can send: mail %v, secrets %+v", out.Mail, out.Secrets)
	}

	lab.MailReady = true
	out, err = Service(lab, p, in)
	if err != nil {
		t.Fatal(err)
	}
	var unit string
	for _, f := range out.Quadlets {
		if strings.Contains(f.Content, "SMTP_HOST") {
			unit = f.Content
		}
	}
	for _, want := range []string{"Environment=SMTP_HOST=roostack-mail\n", "Environment=SMTP_PORT=2525\n", "Environment=SMTP_SECURITY=off\n",
		"Environment=SMTP_USERNAME=vaultwarden\n", "Environment=SMTP_FROM=vaultwarden@lab.example.com\n", "Environment=SMTP_ADDR=169.254.1.2\n",
		"Secret=roostack-vaultwarden-mail-password,type=env,target=SMTP_PASSWORD\n", "AddHost=roostack-mail:169.254.1.2\n"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the app's unit has no %q:\n%s", want, unit)
		}
	}
	if !out.Mail || !slices.Contains(out.Secrets, Secret{Name: "roostack-vaultwarden-mail-password", Generate: true}) {
		t.Errorf("mail %v, secrets %+v", out.Mail, out.Secrets)
	}
	for _, f := range out.Quadlets {
		if f.Content != unit && strings.Contains(f.Content, "roostack-mail") {
			t.Errorf("%s has the mail server too", f.Name)
		}
	}

	// On another server: the controller's mail server over Roostack's
	// network, and the password the controller hands over.
	node := testLab()
	node.Role, node.NodeID, node.MailReady = config.RoleNode, "server-2", true
	out, err = Service(node, p, in)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range out.Quadlets {
		found = found || strings.Contains(f.Content, "AddHost=roostack-mail:100.96.0.1\n") && strings.Contains(f.Content, "Environment=SMTP_ADDR=100.96.0.1\n")
	}
	if !found || !slices.Contains(out.Secrets, Secret{Name: "roostack-vaultwarden-mail-password"}) {
		t.Errorf("on another server: secrets %+v", out.Secrets)
	}

	// A mail part naming an unknown container, or a secret that isn't the
	// mail password, is refused.
	p.Mail.Secrets = map[string]map[string]string{"nope": {"X": "admin_token"}}
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "mail.secrets.nope: unknown container") ||
		!strings.Contains(err.Error(), "must be mail.password") {
		t.Errorf("a bad mail part: %v", err)
	}
}
