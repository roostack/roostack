package generate

import (
	"fmt"
	"maps"
	"slices"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/trust"
)

// Services' email (SPEC.md §6.13, docs/ASSUMPTIONS.md V29): the
// controller runs a small mail server on its own address, which its
// containers reach as MailHost (pasta's address for the host), and the lab's
// other servers' containers over Roostack's network, as they reach the
// sign-in page; nothing outside does (the firewall takes it from loopback
// and the lab's servers alone). An app logs in with its own name and a
// password Roostack makes for it, and the mail server passes its email
// on as Settings → Email says.

// MailHost is the name a service's containers reach their server's mail
// server by, and MailPort its port: plain SMTP, never leaving the server.
const (
	MailHost = "roostack-mail"
	MailPort = 2525
	// MailHostAddr is where the controller's containers reach the
	// controller itself: pasta's address for the host
	// (host.containers.internal, Podman 5.3 and later), arriving on
	// loopback (docs/ASSUMPTIONS.md V29). MailHost points at it too, so
	// the name and the address can't disagree.
	MailHostAddr = "169.254.1.2"
)

// MailSecretName is the Podman secret holding a service's password for
// the mail server, which it checks the service's login against.
func MailSecretName(service string) string { return "roostack-" + service + "-mail-password" }

// MailContext is what a package's mail templates see (.Mail).
type MailContext struct {
	// Host and Port are the mail server's; Username is the service's own
	// login (its name).
	Host     string
	Port     int
	Username string
	// Address is the mail server's IP address, for an app that looks
	// names up with DNS itself rather than reading /etc/hosts, such as
	// Node's Nodemailer, which would wait for the network's DNS server
	// until it gave up (docs/ASSUMPTIONS.md V33).
	Address string
	// From is a sender address for the app to use: the mail server sends
	// as the lab's own address anyway, under the app's name, and keeps
	// another address as the email's Reply-To only if the app gave none
	// of its own (this one takes no email, so it isn't kept).
	From string
}

func mailContext(lab config.Lab, name string) MailContext {
	domain := lab.Domain
	if domain == "" {
		domain = "localhost"
	}
	addr := MailHostAddr
	if lab.IsNode() {
		addr = trust.ControllerAddr.String() // over Roostack's network
	}
	return MailContext{Host: MailHost, Port: MailPort, Username: name, Address: addr, From: name + "@" + domain}
}

// mailEnv is a container's env with the package's mail env added,
// replacing values of the same name, once the lab can send email: until
// then the app is given no email settings, and behaves as it does without
// email (an app may turn things on only with them, such as invitations
// accepted from an emailed link), and Roostack will restart it with them
// when an Owner sets email up.
func (g *gen) mailEnv(name string, env map[string]string) map[string]string {
	if g.pkg.Mail == nil || g.pkg.Mail.Env[name] == nil || !g.lab.MailReady {
		return env
	}
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, g.pkg.Mail.Env[name])
	return out
}

// mailContainer gives a container the package names its password, and
// the mail server's name in its hosts file, once the lab can send email.
func (g *gen) mailContainer(name string, add func(key, value string)) {
	m := g.pkg.Mail
	if m == nil || m.Env[name] == nil && m.Secrets[name] == nil || !g.lab.MailReady {
		return
	}
	for _, k := range slices.Sorted(maps.Keys(m.Secrets[name])) {
		add("Secret", fmt.Sprintf("%s,type=env,target=%s", MailSecretName(g.name), k))
	}
	// The controller's own on the controller; on another server, the
	// controller's over Roostack's network, as the sign-in page is.
	add("AddHost", MailHost+":"+mailContext(g.lab, g.name).Address)
}

// mailSecrets is the service's password for the mail server, which runs
// on the controller alone: made there, and on another server handed over
// by the controller with its assignment, as single sign-on's client
// secret is.
func (g *gen) mailSecrets() {
	if g.pkg.Mail != nil {
		g.out.Secrets = append(g.out.Secrets, Secret{Name: MailSecretName(g.name), Generate: !g.lab.IsNode()})
		g.out.Mail = true
	}
}
