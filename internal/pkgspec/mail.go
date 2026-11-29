package pkgspec

import (
	"maps"
	"slices"
)

// Mail is how the app takes its email settings (SPEC.md §6.13, "Sending
// through Roostack Cloud, and services' email"): Roostack runs a small
// mail server on the controller that only the lab's services reach, each
// with a login of its own, and passes their email on as Settings → Email
// says (through Roostack Cloud, or the Owner's own mail server). The
// settings are given only once the lab can send email
// (config.Lab.MailReady), since many apps turn things on only with them;
// until then the app behaves as it does without email, and it's restarted
// with them when the lab can.
type Mail struct {
	// Env is added to the named containers, replacing their own value of
	// the same name. Templates have .Mail (generate.MailContext): the
	// mail server's host and port, the app's username, and a sender
	// address. The connection is plain SMTP on the server itself, with no
	// TLS: set the app's own switches for that here too.
	Env map[string]map[string]string `yaml:"env"`
	// Secrets are added the same way: container → variable →
	// MailPassword, the app's own password for the mail server.
	Secrets map[string]map[string]string `yaml:"secrets"`
	// Note says anything about the app's email worth knowing, shown on
	// the service's page.
	Note string `yaml:"note"`
}

// MailPassword is the one secret a package's mail part can give a
// container: the app's own password for the local mail server, which
// Roostack makes.
const MailPassword = "mail.password"

func (p *Package) validateMail(v *validator) {
	m := p.Mail
	if m == nil {
		return
	}
	if len(m.Env) == 0 && len(m.Secrets) == 0 {
		v.addf("mail: needs env or secrets for the app's email settings")
	}
	for _, c := range slices.Sorted(maps.Keys(m.Env)) {
		if p.Containers[c] == nil {
			v.addf("mail.env.%s: unknown container", c)
		}
		for _, k := range slices.Sorted(maps.Keys(m.Env[c])) {
			if !envNameRe.MatchString(k) {
				v.addf("mail.env.%s.%s: invalid variable name", c, k)
			}
		}
	}
	for _, c := range slices.Sorted(maps.Keys(m.Secrets)) {
		if p.Containers[c] == nil {
			v.addf("mail.secrets.%s: unknown container", c)
		}
		for _, k := range slices.Sorted(maps.Keys(m.Secrets[c])) {
			if !envNameRe.MatchString(k) {
				v.addf("mail.secrets.%s.%s: invalid variable name", c, k)
			}
			if m.Secrets[c][k] != MailPassword {
				v.addf("mail.secrets.%s.%s: must be %s", c, k, MailPassword)
			}
			if _, dup := m.Env[c][k]; dup {
				v.addf("mail.secrets.%s.%s: also set in mail.env", c, k)
			}
		}
	}
}
