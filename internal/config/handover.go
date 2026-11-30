package config

// Handing the lab to another controller (docs/CONTROLLER-HANDOVER-PLAN.md):
// every server has a lab.yaml, and the controller's also holds the lab's
// settings (its address, DNS, email, public access...). Each server keeps
// its own: where its files are, its pages' port, its backups, who can log
// in with SSH, and when it restarts.

// ServerOwn is the part of the lab config that's this server's own; the
// rest is the lab's, which only the controller keeps.
func (l Lab) ServerOwn() Lab {
	return Lab{Paths: l.Paths, UIPort: l.UIPort, UIBind: l.UIBind, Backup: l.Backup, Firewall: l.Firewall, Maintenance: l.Maintenance}
}

// WithServerOwn is the lab's settings from l with own's server settings:
// the new controller's lab.yaml in a hand-over.
func (l Lab) WithServerOwn(own Lab) Lab {
	l.Paths, l.UIPort, l.UIBind, l.Backup, l.Firewall, l.Maintenance = own.Paths, own.UIPort, own.UIBind, own.Backup, own.Firewall, own.Maintenance
	return l
}
