// Package generate turns desired state (package + instance + lab config)
// into the files Roostack writes: Quadlet units, a Caddy site snippet, plus the
// secrets, directories and backup plan the service needs.
//
// Generation is pure: it reads nothing from disk and has no side effects, so
// its output can be tested with golden files and inspected with
// `roostack render`.
package generate

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/caddy"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/quadlet"
)

// File is a generated file, named relative to its target directory.
type File struct {
	Name    string
	Content string
	// Restarts is a container (its Quadlet file's name) that reads the
	// file only when it starts, so a change to it restarts the container
	// (CrowdSec's files).
	Restarts string
}

// Secret is a Podman secret the service needs.
type Secret struct {
	Name string // Podman secret name, e.g. roostack-vaultwarden-admin_token
	// Generate means Roostack creates a random value. Otherwise the value
	// comes from the user (a secret setting without generate).
	Generate bool
	// Setting is the secret setting key, if any.
	Setting string
	// InstallOnly secrets are only needed by install hooks and are deleted
	// once those succeed: create them if a value is at hand, but a missing
	// one is not an error.
	InstallOnly bool
	// FromHook secrets are a key the app makes, which a hook saves
	// (pkgspec.Setting.FromHook): never created here, and missing until
	// then. Listed so backups keep them.
	FromHook bool
	// Holds names a Quadlet file that waits while this user secret hasn't
	// been given (e.g. Caddy until the domain step): the rest of the lab
	// is applied without it.
	Holds string
	// DBURL, if set, makes this secret a database's whole URL, password
	// included, from the database's password secret: for apps that take
	// their database only as a URL (databases.<name>.url; SPEC.md §8.1).
	DBURL *DBURL
	// Template, if set, makes this secret from another one put into a
	// text: single sign-on's secret_env (SPEC.md §5.2).
	Template *SecretTemplate
}

// SecretTemplate is a secret made from Text, with the From secret's value
// in place of SSOSecretMarker (JSON-escaped, which leaves a generated
// secret as it is).
type SecretTemplate struct {
	Text string
	From string
}

// Value is the template's text with the secret in it.
func (t SecretTemplate) Value(secret string) string {
	b, _ := json.Marshal(secret)
	return strings.ReplaceAll(t.Text, SSOSecretMarker, string(b[1:len(b)-1]))
}

// Derived says whether a secret is made from another one, so it's made
// after the secrets it comes from.
func (s Secret) Derived() bool { return s.DBURL != nil || s.Template != nil }

// DBURL is what a database URL secret is made of. The password comes from
// the PasswordSecret when the secret is created.
type DBURL struct {
	PasswordSecret string
	Scheme         string // postgresql
	User, Host     string
	Port           int
	Name           string
}

// URL is the database's URL with password (url.UserPassword escapes it).
func (d DBURL) URL(password string) string {
	u := url.URL{Scheme: d.Scheme, User: url.UserPassword(d.User, password),
		Host: net.JoinHostPort(d.Host, strconv.Itoa(d.Port)), Path: "/" + d.Name}
	return u.String()
}

// Output is everything generated for one service.
type Output struct {
	Service string
	// ReadsLibraries: a container mounts its view of the media libraries,
	// which the server makes before starting it (SPEC.md §8.1).
	ReadsLibraries bool
	// LibraryAt is what goes in its second view folder, for libraries at
	// their old paths' shared parent: name → library; LibraryBinds are the
	// libraries bound one by one at their paths, whose server restarts
	// LibraryUnits (the containers binding them) when their drive comes
	// back (SPEC.md §8.4).
	LibraryAt map[string]string
	// LibraryFolders are the libraries it reads that are other services'
	// folders here (Lab.SharedLibraries), bound straight into its
	// containers: their places in its view folder, which the server
	// makes, are empty.
	LibraryFolders []string
	LibraryBinds   []string
	LibraryUnits   []string
	// Quadlets go in config.Paths.QuadletDir().
	Quadlets []File
	// Slice is its slice (ServiceSliceFile), with its memory limit, which
	// goes in config.Paths.UserUnitDir(): set by state.Desired, which
	// knows the other services on the server; nil elsewhere.
	Slice *File
	// UserUnits are an existing service's own systemd units (existing.go),
	// which go in config.Paths.UserUnitDir(), each named by its path there.
	UserUnits []File
	// CaddySite goes in <CaddyDir>/sites/. Nil when the service has no routes.
	CaddySite *File
	Secrets   []Secret
	// Dirs are host directories that must exist before starting.
	Dirs []string
	// Units are the systemd services to start. systemd orders them using
	// the generated Requires=/After= dependencies.
	Units []string
	// ConfigFiles are written inside its storage, with its secrets filled
	// in (configfile.go, SPEC.md §8.1).
	ConfigFiles []ConfigFile
	// Hosts are the hostnames this service's routes use.
	Hosts []string
	// Ports are the host loopback ports its routes are published on.
	Ports []int
	// DirectHosts are its routes' names that its server's own Caddy
	// serves, on a server other than the controller serving directly: its
	// public routes with a public address of its own (config.Lab.Direct),
	// and its private ones on the home network (DirectHome), which are
	// HomeHosts too, as their certificates come from a DNS challenge. The
	// controller's Caddy passes every route on as well.
	DirectHosts, HomeHosts []string
	// HostPorts are the package ports published on every host address,
	// which the firewall must let in.
	HostPorts []HostPort
	// Public: one of its addresses is public (SPEC.md §6.11), so the lab
	// needs CrowdSec running.
	Public bool
	Backup BackupPlan
	// Images are the registry images its containers run, for downloading
	// an update's before switching to it (SPEC.md §7).
	Images []string
	// Checks are how to tell its containers work, after an update.
	Checks []HealthCheck
	// Monitors are how monitoring checks its routes from outside, one per
	// route with an address (SPEC.md §6.15).
	Monitors []RouteMonitor
	// SSO: single sign-on is on for it (SPEC.md §5.2), so the lab serves
	// the sign-in page; SSOPublic: on its public address, so the sign-in
	// page is public too.
	SSO, SSOPublic bool
	// SSOReach: it reaches the sign-in page even while single sign-on is
	// off, so the lab serves it (privately): an app its sso hook set may
	// keep its button after being turned off (SSOReaches).
	SSOReach bool
	// Mail: the service takes its email settings from Roostack, so its
	// server's mail server takes its login (mail.go, SPEC.md §6.13).
	Mail bool
}

// RouteMonitor is how monitoring checks one route: an HTTPS request for
// Path at Host, through the lab's Caddy.
type RouteMonitor struct {
	Route string // the package's route name
	Host  string
	// Path is the package's monitor.path, else its container's health.http
	// path when the route leads to that port, else /.
	Path string
	// Statuses count as up (the package's monitor.statuses); empty: any
	// below 500.
	Statuses []int
	// Public: the route is open to the internet.
	Public bool
}

// HealthCheck checks one container (pkgspec.Health). Exactly one of HTTP
// and Cmd is set.
type HealthCheck struct {
	// Container is its container (and unit) name.
	Container string
	// HTTP is a URL the server running it can reach (a route's published
	// port), answering below 500 when it works.
	HTTP string
	// Cmd runs inside the container (with sh -c) and exits 0 when it works.
	Cmd string
}

// HostPort is an enabled package port (pkgspec.Port).
type HostPort struct {
	Name     string // the package's port name
	Title    string
	Port     int // on the host
	Protocol string
	Exposure string
	// Outside is the well-known port the firewall sends to Port
	// (pkgspec.Port.OutsidePort), or 0.
	Outside int
	// Keeps: its container sees clients' own addresses
	// (pkgspec.Container.ClientAddresses), so a public port sent on to
	// it keeps visitors' addresses (agent.PortForward.Keep).
	Keeps bool
}

// BackupPlan says what to back up for a service (SPEC.md §6.9).
type BackupPlan struct {
	// Include are host paths to snapshot (critical storage, database dumps).
	Include []string
	// Exclude are paths inside Include that must not be snapshotted, e.g.
	// live SQLite files (their consistent copy is in the dump directory).
	Exclude []string
	// Prepare are steps that make data consistent before the snapshot.
	Prepare []PrepareStep
}

// KeptDirs are the folders a restore sets aside and can put back: what's
// backed up, and the live folders of the databases whose dumps are, which
// a backup doesn't hold (SPEC.md §6.9, "What a restore keeps").
func (b BackupPlan) KeptDirs() []string {
	dirs := slices.Clone(b.Include)
	for _, s := range b.Prepare {
		if s.DataDir != "" {
			dirs = append(dirs, s.DataDir)
		}
	}
	return dirs
}

// PrepareStep is one backup prepare action.
type PrepareStep struct {
	Type string // pkgspec.DBSQLite, DBPostgres, DBMySQL, DBMariaDB, or StepMachine
	// Container is the unit/container to run a dump in (the servers).
	Container string
	User      string
	Database  string
	// Schemas are a MySQL or MariaDB database's more schemas, dumped and
	// restored with it.
	Schemas []string
	// Source is the host path of the live file (sqlite).
	Source string
	// DataDir is the host path of the live database's folder (a server's).
	DataDir string
	// Target is the host path the consistent copy is written to.
	Target string
}

// Service generates all output for one installed service.
func Service(lab config.Lab, p *pkgspec.Package, in *instance.Instance) (*Output, error) {
	if err := in.Validate(p); err != nil {
		return nil, err
	}
	g := newGen(lab, p, in, CaddyHostLoopback)
	if err := g.run(); err != nil {
		return nil, fmt.Errorf("%s: %w", in.ID(), err)
	}
	if lab.IsNode() && !g.direct && !g.home {
		// The controller's Caddy serves a node's routes (ProxySite);
		// serving directly, the node's own serves some of them too.
		g.out.CaddySite = nil
	}
	return g.out, nil
}

// ProxySite generates only the Caddy site for a service running on
// another server (SPEC.md §10.5): the controller's Caddy forwards its
// routes over Roostack's network to addr, where that server publishes them.
// It passes them all on, those a server serving directly serves itself too
// (for devices whose DNS points them at the controller).
func ProxySite(lab config.Lab, p *pkgspec.Package, in *instance.Instance, addr string) (*Output, error) {
	if err := in.Validate(p); err != nil {
		return nil, err
	}
	g := newGen(lab, p, in, addr)
	g.proxy = true
	for _, name := range slices.Sorted(maps.Keys(p.Containers)) {
		ok, err := g.ctx.enabled("containers."+name+".when", p.Containers[name].When)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", in.ID(), err)
		}
		g.included[name] = ok
	}
	if err := g.caddySite(); err != nil {
		return nil, fmt.Errorf("%s: %w", in.ID(), err)
	}
	// The ports are the other server's, not this one's.
	g.out.Ports = nil
	return g.out, nil
}

func newGen(lab config.Lab, p *pkgspec.Package, in *instance.Instance, upstream string) *gen {
	return &gen{
		lab: lab, pkg: p, inst: in, ctx: buildContext(lab, p, in), upstream: upstream,
		name: in.ID(), title: cmp.Or(in.Title, p.Title), out: &Output{Service: in.ID()},
		// A built-in package's route has no container.
		included: map[string]bool{"": !p.Contained()}, waf: !in.NoWAF, sso: SSOOn(lab, p, in), ssoReach: SSOReaches(lab, p, in),
		paused:  Paused(lab, p, in),
		refused: lab.Public.Refused[in.ID()] != "",
		direct:  lab.ServesDirect(in.Host),
		home:    lab.ServesHome(in.Host),
	}
}

// Paused says whether a service's public access is paused (SPEC.md
// §6.16): its own pause, or the lab's for everything or for something it's
// built with. Worked out wherever it's generated, from the lab's settings
// its server is sent and its instance.
func Paused(lab config.Lab, p *pkgspec.Package, in *instance.Instance) bool {
	return in.PublicPause != nil || lab.Public.Pause.Covers(p.BuiltWithNames()) || lab.Public.Pause.Advised[in.ID()] != ""
}

type gen struct {
	lab  config.Lab
	pkg  *pkgspec.Package
	inst *instance.Instance
	// name is the service's ID (instance.ID): everything is named after it.
	// title is what people call it (its error pages say it).
	name, title string
	ctx         *Context
	out         *Output
	// upstream is the host Caddy reaches the routes' ports on.
	upstream string
	// included records which containers passed their `when:` condition.
	included map[string]bool
	// waf: CrowdSec's AppSec checks its public routes (SPEC.md §6.10).
	waf bool
	// paused: its public access is paused (Paused): its public routes
	// answer visitors from outside with the paused page, and its public
	// ports take connections from home only.
	paused bool
	// refused: Roostack Cloud won't carry its public addresses through the
	// lab's roost.ac name or its relay (config.Public.Refused): its routes
	// stay private, as if the Owner hadn't made them public.
	refused bool
	// sso: single sign-on is on (SSOOn); ssoReach: its containers reach
	// the sign-in page (SSOReaches).
	sso, ssoReach bool
	// direct and home: its server's own Caddy serves its public routes
	// (config.Lab.ServesDirect), or its private ones (ServesHome); proxy:
	// this is the controller's site for its routes (ProxySite).
	direct, home, proxy bool
	// ssoEnvSecrets are each container's secret_env secrets: variable →
	// the Podman secret's name (ssoSecretEnv).
	ssoEnvSecrets map[string]map[string]string
}

func (g *gen) run() error {
	p := g.pkg
	for _, name := range slices.Sorted(maps.Keys(p.Containers)) {
		ok, err := g.ctx.enabled("containers."+name+".when", p.Containers[name].When)
		if err != nil {
			return err
		}
		g.included[name] = ok
	}

	if p.IsExisting() {
		if err := g.forwarder(g.inst.Existing.HostPort()); err != nil {
			return err
		}
	} else if p.Contained() {
		if err := g.network(); err != nil {
			return err
		}
	}
	if err := g.ssoSecretEnv(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(p.Databases)) {
		if err := g.database(name, p.Databases[name]); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Containers)) {
		if !g.included[name] {
			continue
		}
		if err := g.container(name, p.Containers[name]); err != nil {
			return err
		}
	}
	if err := g.caddySite(); err != nil {
		return err
	}
	if err := g.configFiles(); err != nil {
		return err
	}
	g.secrets()
	g.ssoSecrets()
	g.mailSecrets()
	g.storage()
	if p.IsMachine() {
		return g.machine()
	}
	return nil
}

// network writes the service's own Podman network, isolated from every
// other network (netavark's strict mode), so another service's container
// can't reach this one's directly, past Caddy, the WAF and a single
// sign-on wall (SPEC.md §6.4, docs/ASSUMPTIONS.md C14). Strict, not
// isolate=true, which still lets in networks that aren't isolated, such
// as Podman's default one.
func (g *gen) network() error {
	var u quadlet.Unit
	u.Section("Unit").Add("Description", "Roostack "+g.name+": network")
	ns := u.Section("Network")
	ns.Add("NetworkName", "roostack-"+g.name)
	ns.Add("Options", "isolate=strict")
	return g.addQuadlet("roostack-"+g.name+".network", &u)
}

func (g *gen) container(name string, c *pkgspec.Container) error {
	svc := g.name
	unit := containerUnitName(svc, name)
	at := "containers." + name
	var u quadlet.Unit

	us := u.Section("Unit")
	us.Add("Description", fmt.Sprintf("Roostack %s: %s", svc, name))
	for _, dep := range c.DependsOn {
		kind, target, _ := strings.Cut(dep, ".")
		depUnit := dbUnitName(svc, target)
		if kind == "containers" {
			if !g.included[target] {
				return fmt.Errorf("%s.depends_on: %q is disabled by its when: condition", at, dep)
			}
			depUnit = containerUnitName(svc, target)
		}
		us.Add("Requires", depUnit+".service")
		us.Add("After", depUnit+".service")
	}

	cs := u.Section("Container")
	cs.Add("ContainerName", unit)
	cs.Add("Image", c.Image)
	g.out.Images = append(g.out.Images, c.Image)
	addTimezone(cs, g.lab)
	if len(c.Command) > 0 {
		args := make([]string, len(c.Command))
		for i, a := range c.Command {
			r, err := g.ctx.render(fmt.Sprintf("%s.command[%d]", at, i), a)
			if err != nil {
				return err
			}
			args[i] = r
		}
		cs.Exec(args)
	}
	if c.ClientAddresses {
		// A pasta network of its own keeps clients' addresses, which
		// the service network's port forwarding replaces with its own
		// (SPEC.md §6.5, docs/ASSUMPTIONS.md C4).
		cs.Add("Network", "pasta")
	} else {
		cs.Add("Network", "roostack-"+svc+".network")
	}
	for _, rn := range slices.Sorted(maps.Keys(g.pkg.Routes)) {
		r := g.pkg.Routes[rn]
		if r.Container != name {
			continue
		}
		port := g.ctx.Routes[rn].Port
		if port == 0 {
			return fmt.Errorf("routes.%s: no host port allocated (run roostack apply)", rn)
		}
		for _, addr := range g.publishAddrs(rn) {
			cs.Add("PublishPort", fmt.Sprintf("%s:%d:%d", addr, port, r.Port))
		}
	}
	for _, pn := range slices.Sorted(maps.Keys(g.pkg.Ports)) {
		pp, pc := g.pkg.Ports[pn], g.ctx.Ports[pn]
		if pp.Container != name || !pc.Enabled {
			continue
		}
		// All host addresses: the firewall limits who can reach it.
		cs.Add("PublishPort", fmt.Sprintf("%d:%d/%s", pc.HostPort, pp.Port, pc.Protocol))
		exposure := pc.Exposure
		if g.paused {
			exposure = pkgspec.ExposurePrivate
		}
		g.out.HostPorts = append(g.out.HostPorts, HostPort{Name: pn, Title: pp.Title, Port: pc.HostPort,
			Protocol: pc.Protocol, Exposure: exposure, Outside: pp.OutsidePort, Keeps: c.ClientAddresses})
	}
	env, err := g.ssoEnv(name, c.Env)
	if err != nil {
		return err
	}
	env = g.mailEnv(name, env)
	for _, k := range slices.Sorted(maps.Keys(env)) {
		v, err := g.ctx.render(at+".env."+k, env[k])
		if err != nil {
			return err
		}
		cs.Env(k, v)
	}
	for _, k := range slices.Sorted(maps.Keys(c.Secrets)) {
		cs.Add("Secret", fmt.Sprintf("%s,type=env,target=%s", secretName(svc, c.Secrets[k]), k))
	}
	g.ssoContainer(name, func(k, v string) { cs.Add(k, v) })
	g.mailContainer(name, func(k, v string) { cs.Add(k, v) })
	// The Owner's extra variables, after the package's own (SPEC.md §8.1,
	// "Extra environment variables"); Add escapes systemd's %.
	for _, e := range g.inst.Env {
		if e.Container != name {
			continue
		}
		if e.Secret {
			cs.Add("Secret", fmt.Sprintf("%s,type=env,target=%s", secretName(svc, e.EnvSecretRef()), e.Name))
			continue
		}
		cs.Env(e.Name, e.Value)
	}

	mounts := slices.Clone(c.Mounts)
	ownUser := keepIDUser(g.pkg, c)
	// Parent directories must be mounted before nested ones (ASSUMPTIONS B4).
	slices.SortStableFunc(mounts, func(a, b pkgspec.Mount) int { return strings.Compare(a.Path, b.Path) })
	for _, m := range mounts {
		if m.Libraries {
			// The service's view folder: a mount of each library it may
			// read appears in it as it comes and goes (rslave), read-only
			// (SPEC.md §8.1, docs/ASSUMPTIONS.md M3). The server makes the
			// folder before starting it.
			cs.Add("Volume", config.LibraryView(svc)+":"+m.Path+":ro,rslave")
			g.out.ReadsLibraries = true
			// Libraries at paths of their own too (SPEC.md §8.4): the
			// second view folder at their shared parent, or each bound
			// from the view folder (instance.PlaceLibraries).
			pl := g.inst.PlaceLibraries(g.pkg)
			if pl.Parent != "" {
				cs.Add("Volume", config.LibraryAtView(svc)+":"+pl.Parent+":ro,rslave")
				g.out.LibraryAt = pl.Names
			}
			for _, l := range slices.Sorted(maps.Keys(pl.Binds)) {
				cs.Add("Volume", filepath.Join(config.LibraryView(svc), l)+":"+pl.Binds[l]+":ro,rslave")
				if !slices.Contains(g.out.LibraryBinds, l) {
					g.out.LibraryBinds = append(g.out.LibraryBinds, l)
				}
			}
			if len(pl.Binds) > 0 {
				g.out.LibraryUnits = append(g.out.LibraryUnits, containerUnitName(svc, name)+".service")
			}
			// Other services' folders it reads (SPEC.md §8.1, "A service's
			// folder as a library"): bound straight in, read-only, at their
			// place in the view folder. The service's own aren't.
			for _, l := range g.inst.Libraries {
				dir, ok := g.lab.SharedLibraries[l]
				if !ok || g.ownsLibrary(l) {
					continue
				}
				cs.Add("Volume", dir+":"+path.Join(m.Path, l)+":ro")
				if !slices.Contains(g.out.LibraryFolders, l) {
					g.out.LibraryFolders = append(g.out.LibraryFolders, l)
				}
			}
			continue
		}
		var opts []string
		if m.ReadOnly {
			opts = append(opts, "ro")
		}
		if ownUser != "" {
			opts = append(opts, "U")
		}
		vol := g.storagePath(m.Storage) + ":" + m.Path
		if len(opts) > 0 {
			vol += ":" + strings.Join(opts, ",")
		}
		cs.Add("Volume", vol)
	}

	gpu := false
	for i, d := range c.Devices {
		ok, err := g.ctx.enabled(fmt.Sprintf("%s.devices[%d].when", at, i), d.When)
		if err != nil {
			return err
		}
		gpu = gpu || ok
	}
	if gpu {
		// Intel iGPU (ASSUMPTIONS A7). Only "intel" is accepted by validation.
		cs.Add("AddDevice", "/dev/dri")
		cs.Add("GroupAdd", "keep-groups")
	}

	if c.Health != nil && c.Health.Cmd != "" {
		// HTTP checks are done by Roostack itself (ASSUMPTIONS F1).
		cs.Add("HealthCmd", c.Health.Cmd)
		g.out.Checks = append(g.out.Checks, HealthCheck{Container: unit, Cmd: c.Health.Cmd})
	}
	if c.Health != nil && c.Health.HTTP != nil {
		// Through a route's published port, when one leads to the checked
		// port: Roostack checks it after an update (ASSUMPTIONS F1).
		for _, rn := range slices.Sorted(maps.Keys(g.pkg.Routes)) {
			r := g.pkg.Routes[rn]
			if r.Container == name && r.Port == c.Health.HTTP.Port {
				g.out.Checks = append(g.out.Checks, HealthCheck{Container: unit,
					HTTP: fmt.Sprintf("http://%s%s", net.JoinHostPort(g.publishAddrs(rn)[0], strconv.Itoa(g.ctx.Routes[rn].Port)), c.Health.HTTP.Path)})
				break
			}
		}
	}
	cs.Add("Label", "io.roostack.service="+svc)
	cs.Add("Label", "io.roostack.component="+name)
	if ownUser != "" {
		addPassthrough(&u, runAsUser(c.Quadlet, ownUser))
	} else {
		addPassthrough(&u, c.Quadlet)
	}
	g.addServiceSections(&u)

	if err := g.addQuadlet(unit+".container", &u); err != nil {
		return err
	}
	g.out.Units = append(g.out.Units, unit+".service")
	return nil
}

func (g *gen) database(name string, d *pkgspec.Database) error {
	switch d.Type {
	case pkgspec.DBSQLite:
		if d.BackedUp() {
			storage, rel, _ := strings.Cut(d.Path, "/")
			live := filepath.Join(g.storagePath(storage), rel)
			g.out.Backup.Prepare = append(g.out.Backup.Prepare, PrepareStep{
				Type:   pkgspec.DBSQLite,
				Source: live,
				Target: filepath.Join(g.dumpDir(), name+".sqlite3"),
			})
			g.out.Backup.Exclude = append(g.out.Backup.Exclude, live, live+"-wal", live+"-shm")
		}
		return nil
	case pkgspec.DBPostgres:
		return g.postgres(name, d)
	case pkgspec.DBRedis:
		return g.redis(name, d)
	case pkgspec.DBMySQL, pkgspec.DBMariaDB:
		return g.mysql(name, d)
	}
	return fmt.Errorf("databases.%s: unsupported type %q", name, d.Type)
}

func (g *gen) postgres(name string, d *pkgspec.Database) error {
	svc := g.name
	unit := dbUnitName(svc, name)
	db := g.ctx.Databases[name]
	dataDir := filepath.Join(g.serviceDir(), "db", name)

	var u quadlet.Unit
	u.Section("Unit").Add("Description", fmt.Sprintf("Roostack %s: database %s (postgres)", svc, name))
	cs := u.Section("Container")
	cs.Add("ContainerName", unit)
	cs.Add("Image", cmp.Or(d.Image, DefaultPostgresImage))
	g.out.Images = append(g.out.Images, cmp.Or(d.Image, DefaultPostgresImage))
	addTimezone(cs, g.lab)
	cs.Add("Network", "roostack-"+svc+".network")
	cs.Env("POSTGRES_USER", db.User)
	cs.Env("POSTGRES_DB", db.Name)
	cs.Env("POSTGRES_PASSWORD_FILE", "/run/secrets/db-password")
	cs.Add("Secret", secretName(svc, "databases."+name+".password")+",type=mount,target=db-password")
	// PGDATA location differs in some images (e.g. Postgres 18). ASSUMPTIONS I1.
	cs.Add("Volume", dataDir+":/var/lib/postgresql/data")
	cs.Add("HealthCmd", fmt.Sprintf("pg_isready -U %s -d %s", db.User, db.Name))
	addDBHealthTiming(cs)
	cs.Add("Label", "io.roostack.service="+svc)
	cs.Add("Label", "io.roostack.component=db-"+name)
	addPassthrough(&u, d.Quadlet)
	g.addServiceSections(&u)

	if err := g.addQuadlet(unit+".container", &u); err != nil {
		return err
	}
	g.out.Units = append(g.out.Units, unit+".service")
	g.out.Dirs = append(g.out.Dirs, dataDir)
	g.out.Secrets = append(g.out.Secrets, Secret{Name: secretName(svc, "databases."+name+".password"), Generate: true})
	if d.BackedUp() {
		g.out.Backup.Prepare = append(g.out.Backup.Prepare, PrepareStep{
			Type: pkgspec.DBPostgres, Container: unit, User: db.User, Database: db.Name,
			DataDir: dataDir, Target: filepath.Join(g.dumpDir(), name+".sql"),
		})
	}
	return nil
}

// mysql generates a MySQL or MariaDB container (SPEC.md §8.1, "MySQL and
// MariaDB"): the app's user and database, its password from a Podman
// secret, and a random root password nobody keeps (Roostack needs only
// the app's user, which can drop and recreate its own database).
func (g *gen) mysql(name string, d *pkgspec.Database) error {
	svc := g.name
	unit := dbUnitName(svc, name)
	db := g.ctx.Databases[name]
	dataDir := filepath.Join(g.serviceDir(), "db", name)
	image, prefix := DefaultMySQLImage, "MYSQL"
	if d.Type == pkgspec.DBMariaDB {
		image, prefix = DefaultMariaDBImage, "MARIADB"
	}
	image = cmp.Or(d.Image, image)

	var u quadlet.Unit
	u.Section("Unit").Add("Description", fmt.Sprintf("Roostack %s: database %s (%s)", svc, name, d.Type))
	cs := u.Section("Container")
	cs.Add("ContainerName", unit)
	cs.Add("Image", image)
	g.out.Images = append(g.out.Images, image)
	addTimezone(cs, g.lab)
	cs.Add("Network", "roostack-"+svc+".network")
	cs.Env(prefix+"_USER", db.User)
	cs.Env(prefix+"_DATABASE", db.Name)
	cs.Env(prefix+"_PASSWORD_FILE", "/run/secrets/db-password")
	cs.Env(prefix+"_RANDOM_ROOT_PASSWORD", "yes")
	if d.Type == pkgspec.DBMariaDB {
		// A newer major version upgrades the data as it starts (ASSUMPTIONS
		// I3); MySQL does so by itself.
		cs.Env("MARIADB_AUTO_UPGRADE", "1")
	}
	cs.Add("Secret", secretName(svc, "databases."+name+".password")+",type=mount,target=db-password")
	cs.Add("Volume", dataDir+":/var/lib/mysql")
	// Run as root on the first start only: the app's user may then make
	// and drop the schemas named after its database, so a package can add
	// one in a later version.
	cs.Add("Volume", MySQLInitDir+":/docker-entrypoint-initdb.d:ro")
	// Over TCP: on first start the image's entrypoint runs a temporary
	// server on its socket only, which mustn't count as ready. As the
	// app's user: without a user the ping tries root, which MariaDB logs
	// as "Access denied" every time (the ping still answers).
	cs.Add("HealthCmd", MySQLCommand(d.Type, "admin")+" ping -h 127.0.0.1 -u "+db.User+" --silent")
	addDBHealthTiming(cs)
	cs.Add("Label", "io.roostack.service="+svc)
	cs.Add("Label", "io.roostack.component=db-"+name)
	addPassthrough(&u, d.Quadlet)
	g.addServiceSections(&u)
	var schemas []string
	for _, s := range d.Schemas {
		schemas = append(schemas, db.Schemas[s])
	}
	if len(schemas) > 0 {
		// Once the server is ready (Notify=healthy), each start, the app's
		// user makes the schemas that aren't there yet: on the first start,
		// and when a newer package adds one. Names are letters, digits and
		// _ (pkgspec's schemaRe), so they need no quoting.
		var sql []string
		for _, s := range schemas {
			sql = append(sql, "CREATE DATABASE IF NOT EXISTS "+s)
		}
		u.Section("Service").Add("ExecStartPost", "/usr/bin/podman exec "+unit+" sh -c '"+
			strings.ReplaceAll(MySQLCommand(d.Type, "client"), "$", "$$")+" -h 127.0.0.1 -u "+db.User+
			" -e \""+strings.Join(sql, "; ")+"\"'")
	}

	if err := g.addQuadlet(unit+".container", &u); err != nil {
		return err
	}
	g.out.Units = append(g.out.Units, unit+".service")
	g.out.Dirs = append(g.out.Dirs, dataDir)
	g.out.Secrets = append(g.out.Secrets, Secret{Name: secretName(svc, "databases."+name+".password"), Generate: true})
	if d.BackedUp() {
		g.out.Backup.Prepare = append(g.out.Backup.Prepare, PrepareStep{
			Type: d.Type, Container: unit, User: db.User, Database: db.Name, Schemas: schemas,
			DataDir: dataDir, Target: filepath.Join(g.dumpDir(), name+".sql"),
		})
	}
	return nil
}

// MySQLCommand is the start of a shell command running a MySQL or MariaDB
// client tool ("dump", "client" or "admin") inside the database's container, with
// the app's password from the container's secret file in MYSQL_PWD: never
// on a command line (SPEC.md §8.1, "MySQL and MariaDB").
func MySQLCommand(kind, tool string) string {
	names := map[string]string{"dump": "mysqldump", "client": "mysql", "admin": "mysqladmin"}
	if kind == pkgspec.DBMariaDB {
		names = map[string]string{"dump": "mariadb-dump", "client": "mariadb", "admin": "mariadb-admin"}
	}
	return `MYSQL_PWD="$(cat /run/secrets/db-password)" exec ` + names[tool]
}

func (g *gen) redis(name string, d *pkgspec.Database) error {
	svc := g.name
	unit := dbUnitName(svc, name)

	var u quadlet.Unit
	u.Section("Unit").Add("Description", fmt.Sprintf("Roostack %s: database %s (redis)", svc, name))
	cs := u.Section("Container")
	cs.Add("ContainerName", unit)
	cs.Add("Image", cmp.Or(d.Image, DefaultRedisImage))
	g.out.Images = append(g.out.Images, cmp.Or(d.Image, DefaultRedisImage))
	addTimezone(cs, g.lab)
	cs.Add("Network", "roostack-"+svc+".network")
	if d.BackedUp() {
		// Persisted snapshots are consistent on disk, so the data directory is
		// backed up directly.
		dataDir := filepath.Join(g.serviceDir(), "db", name)
		cs.Add("Volume", dataDir+":/data")
		g.out.Dirs = append(g.out.Dirs, dataDir)
		g.out.Backup.Include = append(g.out.Backup.Include, dataDir)
	}
	cs.Add("HealthCmd", "valkey-cli ping || redis-cli ping")
	addDBHealthTiming(cs)
	cs.Add("Label", "io.roostack.service="+svc)
	cs.Add("Label", "io.roostack.component=db-"+name)
	addPassthrough(&u, d.Quadlet)
	g.addServiceSections(&u)

	if err := g.addQuadlet(unit+".container", &u); err != nil {
		return err
	}
	g.out.Units = append(g.out.Units, unit+".service")
	return nil
}

func (g *gen) caddySite() error {
	var routes []caddy.Route
	for _, name := range slices.Sorted(maps.Keys(g.pkg.Routes)) {
		r := g.pkg.Routes[name]
		if !g.included[r.Container] {
			return fmt.Errorf("routes.%s: container %q is disabled by its when: condition", name, r.Container)
		}
		rc := g.ctx.Routes[name]
		if rc.Port == 0 {
			return fmt.Errorf("routes.%s: no host port allocated (run roostack apply)", name)
		}
		g.out.Ports = append(g.out.Ports, rc.Port)
		if !g.lab.HasAddress() {
			// No web address yet (SPEC.md §6.6): the service runs on its
			// local port, and gets its site once the lab has an address.
			continue
		}
		g.out.Hosts = append(g.out.Hosts, rc.Host)
		public := rc.Exposure == pkgspec.ExposurePublic && !g.refused
		if g.sso && g.pkg.SSORoute() == name {
			g.out.SSO = true
			// The sign-in page is public for the services that need it
			// from outside, which a paused one doesn't.
			g.out.SSOPublic = public && !g.paused
		}
		own := g.lab.IsNode() && !g.proxy // its own server's Caddy
		if g.servedDirectly(name) {
			g.out.DirectHosts = append(g.out.DirectHosts, rc.Host)
			if !public {
				g.out.HomeHosts = append(g.out.HomeHosts, rc.Host)
			}
		} else if own {
			continue // the controller's Caddy alone serves it
		}
		g.out.Monitors = append(g.out.Monitors, g.routeMonitor(name, r, rc.Host, public))
		privateFrom := PrivateFrom(g.lab)
		except := g.lab.EdgeAddrs
		switch {
		case own && g.home:
			// On the home network, it sees home devices' own addresses;
			// its routers' count as outside with the controller in the
			// cloud (config.Lab.HomeOutside).
			privateFrom = caddy.PrivateRanges
			except = slices.Concat(except, g.lab.HomeOutside)
		case own:
			// A cloud server's own Caddy: a public route's private parts
			// are for the server itself alone, as home devices reach it
			// from outside, the home's public address; through the
			// controller (the lab's DNS), they reach them (SPEC.md §10.5).
			privateFrom = caddy.ThisServerOnly(g.lab.HostIP, CaddyHostLoopback)
		}
		cr := caddy.Route{
			ID:             g.name + "-" + name,
			Service:        g.name,
			Title:          g.title,
			Host:           rc.Host,
			OldHost:        OldHost(g.lab, rc.Host),
			Upstream:       fmt.Sprintf("%s:%d", g.upstream, rc.Port),
			Private:        !public,
			PrivateFrom:    caddy.WithDevices(privateFrom, g.lab.Devices.Services[g.name]),
			PrivateExcept:  except,
			MaxBodySize:    r.MaxBodySize,
			ClientIPHeader: r.ClientIPHeader,
			SelfSigned:     g.selfSigned(r),
			KeepHost:       g.inst.Existing != nil,
			HideVisitors:   g.inst.Machine != nil && !g.inst.Machine.TrustsProxy,
			UploadPaths:    r.UploadPaths,
			Wall:           g.ssoWall(name),
			Off:            g.inst.Off != nil,
		}
		if !cr.Private {
			// The package's private paths stay home-only unless the Owner
			// opened them (SPEC.md §6.11).
			for _, pp := range r.Public.PrivatePaths {
				if !slices.Contains(rc.PublicPaths, pp.Path) {
					cr.PrivatePaths = append(cr.PrivatePaths, pp.Path)
				}
			}
			cr.LoginPaths = r.Public.LoginPaths
			cr.WAF = g.waf
			cr.Blocked = g.paused
			// The check link reaches the UI on the Caddy server (internal/public),
			// which a server serving directly hasn't got.
			if !own {
				cr.CheckUpstream = fmt.Sprintf("%s:%d", CaddyHostLoopback, g.lab.UIPort)
			}
			g.out.Public = true
		}
		routes = append(routes, cr)
	}
	if len(routes) == 0 {
		return nil
	}
	site, err := caddy.Site(g.name, routes)
	if err != nil {
		return err
	}
	g.out.CaddySite = &File{Name: g.name + ".caddy", Content: site}
	return nil
}

// publishAddrs are where route name's port is published on the host.
// Routed containers are published on the host's loopback only; Caddy
// reaches them through pasta's loopback mapping (SPEC.md §6.5). A node
// publishes them on its address on Roostack's network instead, for the
// controller's Caddy (the firewall lets only the controller in), and on
// loopback too for those its own Caddy serves when it serves directly.
func (g *gen) publishAddrs(name string) []string {
	switch {
	case !g.lab.IsNode():
		return []string{"127.0.0.1"}
	case g.servedDirectly(name):
		return []string{g.lab.OverlayAddr, "127.0.0.1"}
	}
	return []string{g.lab.OverlayAddr}
}

// servedDirectly reports whether route name is served by its server's own
// Caddy too: a public route on a server serving its public routes
// directly, or a private one on a server serving them at home.
func (g *gen) servedDirectly(name string) bool {
	rc, ok := g.ctx.Routes[name]
	if !ok || !g.lab.HasAddress() {
		return false
	}
	if rc.Exposure == pkgspec.ExposurePublic && !g.refused {
		return g.direct
	}
	return g.home
}

// routeMonitor is how monitoring checks a route (SPEC.md §6.15).
func (g *gen) routeMonitor(name string, r *pkgspec.Route, host string, public bool) RouteMonitor {
	m := RouteMonitor{Route: name, Host: host, Path: "/", Public: public}
	if c := g.pkg.Containers[r.Container]; c != nil && c.Health != nil && c.Health.HTTP != nil && c.Health.HTTP.Port == r.Port {
		m.Path = c.Health.HTTP.Path
	}
	if r.Monitor != nil {
		if r.Monitor.Path != "" {
			m.Path = r.Monitor.Path
		}
		m.Statuses = r.Monitor.Statuses
	}
	return m
}

func (g *gen) secrets() {
	for _, s := range g.pkg.Settings {
		if s.Type == pkgspec.SettingSecret {
			g.out.Secrets = append(g.out.Secrets, Secret{Name: secretName(g.name, s.Key), Generate: s.Generate,
				Setting: s.Key, InstallOnly: s.InstallOnly, FromHook: s.FromHook})
		}
	}
	// A database URL, made from its password, for each one a container
	// asks for (hooks take only secret settings and inputs).
	var refs []string
	for _, c := range g.pkg.Containers {
		refs = slices.AppendSeq(refs, maps.Values(c.Secrets))
	}
	seen := map[string]bool{}
	for _, ref := range refs {
		name, ok := dbURLRef(ref)
		if !ok || seen[name] || g.pkg.Databases[name] == nil {
			continue
		}
		seen[name] = true
		db := g.ctx.Databases[name]
		g.out.Secrets = append(g.out.Secrets, Secret{Name: secretName(g.name, ref), DBURL: &DBURL{
			PasswordSecret: secretName(g.name, "databases."+name+".password"), Scheme: "postgresql",
			User: db.User, Host: db.Host, Port: db.Port, Name: db.Name}})
	}
	// The Owner's extra variables that are secrets: given on the Settings
	// page, and handed to this server with the assignment. One that
	// isn't there yet (it can't be made here) keeps its container waiting
	// rather than holding up the rest.
	for _, e := range g.inst.Env {
		if e.Secret {
			g.out.Secrets = append(g.out.Secrets, Secret{Name: secretName(g.name, e.EnvSecretRef()),
				Holds: containerUnitName(g.name, e.Container) + ".container"})
		}
	}
	slices.SortFunc(g.out.Secrets, func(a, b Secret) int { return strings.Compare(a.Name, b.Name) })
}

func (g *gen) storage() {
	for _, name := range slices.Sorted(maps.Keys(g.pkg.Storage)) {
		dir := g.storagePath(name)
		g.out.Dirs = append(g.out.Dirs, dir)
		if g.pkg.Storage[name].Class == pkgspec.ClassCritical {
			g.out.Backup.Include = append(g.out.Backup.Include, dir)
		}
	}
	if len(g.out.Backup.Prepare) > 0 {
		g.out.Dirs = append(g.out.Dirs, g.dumpDir())
		g.out.Backup.Include = append(g.out.Backup.Include, g.dumpDir())
	}
	slices.Sort(g.out.Dirs)
	slices.Sort(g.out.Backup.Include)
	slices.Sort(g.out.Backup.Exclude)
}

func (g *gen) addQuadlet(name string, u *quadlet.Unit) error {
	if err := u.Validate(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	g.out.Quadlets = append(g.out.Quadlets, File{Name: name, Content: u.String()})
	return nil
}

func (g *gen) serviceDir() string {
	return filepath.Join(g.lab.Paths.ServicesDir, g.name)
}

func (g *gen) dumpDir() string { return filepath.Join(g.serviceDir(), "db-dump") }

// ownsLibrary says whether a library is one of the service's own shared
// folders.
func (g *gen) ownsLibrary(l string) bool {
	for _, s := range g.pkg.SharedStorage() {
		if pkgspec.SharedLibrary(g.name, s) == l {
			return true
		}
	}
	return false
}

// storagePath is the host directory for a storage entry (SPEC.md §6.7).
func (g *gen) storagePath(name string) string {
	if g.pkg.Storage[name].Location == pkgspec.LocationMedia {
		return filepath.Join(g.lab.Paths.MediaDir, g.name, name)
	}
	return filepath.Join(g.serviceDir(), name)
}

// addTimezone gives a container the host's time zone, so apps show local
// times. The zone is named rather than "local": changing it changes the unit
// file, and the reconciler restarts the container.
func addTimezone(cs *quadlet.Section, lab config.Lab) {
	if lab.Timezone != "" {
		cs.Add("Timezone", lab.Timezone)
	}
}

func containerUnitName(svc, container string) string { return "roostack-" + svc + "-" + container }

// ContainerName is a service's container's name, which is also its host
// name on the service's network (NetworkName).
func ContainerName(svc, container string) string { return containerUnitName(svc, container) }

// NetworkName is a service's own Podman network (SPEC.md §6.4).
func NetworkName(svc string) string { return "roostack-" + svc }

// StoragePath is the host folder of a service's storage (SPEC.md §6.7).
func StoragePath(lab config.Lab, p *pkgspec.Package, in *instance.Instance, storage string) string {
	g := &gen{lab: lab, pkg: p, name: in.ID()}
	return g.storagePath(storage)
}

func dbUnitName(svc, db string) string { return "roostack-" + svc + "-db-" + db }

// secretName maps a package secret reference to a Podman secret name.
func secretName(svc, ref string) string {
	if name, ok := dbURLRef(ref); ok {
		return "roostack-" + svc + "-db-" + name + "-url"
	}
	if db, ok := strings.CutPrefix(ref, "databases."); ok {
		name, _, _ := strings.Cut(db, ".")
		return "roostack-" + svc + "-db-" + name + "-password"
	}
	return "roostack-" + svc + "-" + ref
}

// dbURLRef reports whether ref is databases.<name>.url, and its name.
func dbURLRef(ref string) (string, bool) {
	db, ok := strings.CutPrefix(ref, "databases.")
	if !ok {
		return "", false
	}
	name, field, _ := strings.Cut(db, ".")
	return name, field == "url"
}

// addServiceSections adds the [Service] and [Install] sections every
// container of the service shares, in the service's slice.
func (g *gen) addServiceSections(u *quadlet.Unit) {
	s := u.Section("Service")
	s.Add("Slice", ServiceSlice(g.name))
	s.Add("Restart", "always")
	// Allow time for large image pulls on first start.
	s.Add("TimeoutStartSec", "900")
	u.Section("Install").Add("WantedBy", "default.target")
}

// addDBHealthTiming makes dependants wait until the database is healthy
// (Notify=healthy, ASSUMPTIONS A6), checking often enough to start quickly.
func addDBHealthTiming(cs *quadlet.Section) {
	cs.Add("HealthInterval", "10s")
	cs.Add("HealthStartPeriod", "30s")
	cs.Add("Notify", "healthy")
}

// addPassthrough appends raw Quadlet keys from a package (SPEC.md §8.1).
func addPassthrough(u *quadlet.Unit, q pkgspec.Quadlet) {
	for _, section := range slices.Sorted(maps.Keys(q)) {
		s := u.Section(section)
		for _, key := range slices.Sorted(maps.Keys(q[section])) {
			switch v := q[section][key].(type) {
			case []any:
				for _, e := range v {
					s.Add(key, fmt.Sprint(e))
				}
			default:
				s.Add(key, fmt.Sprint(v))
			}
		}
	}
}

// keepIDRe is a UserNS= line that names both a container's user and group.
var keepIDRe = regexp.MustCompile(`^keep-id:uid=([1-9][0-9]*),gid=([1-9][0-9]*)$`)

// keepIDUser is the user ("1000:1000") a container with UserNS=keep-id will
// run as in Podman's default mapping, or "" if it must stay on keep-id.
// keep-id makes Podman give every file in the image a new owner on its first
// start, which took 12 minutes for one big image, so Roostack runs such a
// container as that user and gives it its storage with :U instead
// (ASSUMPTIONS B3b, B3c, SPEC.md §6.7).
//
// :U changes who owns a folder, so a package stays on keep-id if that would
// lock something out: Roostack reading a config file, or another container
// sharing the folder as a different user.
func keepIDUser(p *pkgspec.Package, c *pkgspec.Container) string {
	user := keepIDCandidate(c)
	if user == "" || len(p.ConfigFiles) > 0 {
		return ""
	}
	if !hasStorage(c) {
		return user
	}
	for _, other := range p.Containers {
		if hasStorage(other) && keepIDCandidate(other) != user {
			return ""
		}
	}
	return user
}

// keepIDCandidate is the user a container could run as in place of keep-id,
// or "". What it needs from the server's user stays on keep-id: a library's
// files and a device are that user's, not the default mapping's.
func keepIDCandidate(c *pkgspec.Container) string {
	sec := c.Quadlet["Container"]
	ns, _ := sec["UserNS"].(string)
	m := keepIDRe.FindStringSubmatch(ns)
	if m == nil || sec["Group"] != nil || len(c.Devices) > 0 {
		return ""
	}
	if slices.ContainsFunc(c.Mounts, func(m pkgspec.Mount) bool { return m.Libraries }) {
		return ""
	}
	user := m[1] + ":" + m[2]
	if have, set := sec["User"]; set && have != user && (m[1] != m[2] || have != m[1]) {
		return ""
	}
	return user
}

func hasStorage(c *pkgspec.Container) bool {
	return slices.ContainsFunc(c.Mounts, func(m pkgspec.Mount) bool { return !m.Libraries })
}

// runAsUser is a container's Quadlet lines with keep-id replaced by user.
func runAsUser(q pkgspec.Quadlet, user string) pkgspec.Quadlet {
	out := maps.Clone(q)
	sec := maps.Clone(q["Container"])
	delete(sec, "UserNS")
	sec["User"] = user
	out["Container"] = sec
	return out
}

// OldHost is host's name at the lab's previous address while that still
// works, or "" (SPEC.md §6.6): the same subdomain there.
func OldHost(lab config.Lab, host string) string {
	old := lab.Old(time.Now())
	sub, ok := strings.CutSuffix(host, "."+lab.Domain)
	if old == nil || !ok {
		return ""
	}
	return sub + "." + old.Domain
}
