package generate

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"text/template"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/hosttime"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/pkgspec"
)

// Context is the data available to package templates, e.g.
// {{ .Routes.web.Host }} or {{ .Settings.signups_allowed }}.
//
// Secret settings are deliberately absent from Settings, so a template can
// never copy a secret into a generated (readable) unit file.
type Context struct {
	Service   ServiceContext
	Lab       LabContext
	Settings  map[string]any
	Routes    map[string]RouteContext
	Ports     map[string]PortContext
	Databases map[string]DatabaseContext
	// Containers lets containers find each other, e.g.
	// {{ (index .Containers "machine-learning").Host }}.
	Containers map[string]ContainerContext
	// Inputs are an action hook's inputs (non-secret only).
	Inputs map[string]string
	// SSO is single sign-on's values (sso.go, SPEC.md §5.2).
	SSO SSOContext
	// Mail is the local mail server's settings for the app (mail.go,
	// SPEC.md §6.13).
	Mail MailContext
	// Secrets are placeholders for the secret settings, in config files
	// only, which the server fills in as it writes them (configfile.go);
	// nil in every other template.
	Secrets map[string]string
}

// ContainerContext describes a sibling container.
type ContainerContext struct {
	Host string // container name on the service network
}

// ServiceContext describes the service being generated.
type ServiceContext struct {
	Name string
}

// LabContext exposes lab-wide values.
type LabContext struct {
	Domain string
	// TimeZone is the server's time zone (e.g. "Europe/Berlin"), "UTC"
	// when it isn't known: for apps that keep their own setting rather
	// than reading the container's (Paperless-ngx's PAPERLESS_TIME_ZONE).
	// It's the name apps most likely accept (hosttime.ForApps): "UTC"
	// for Debian's "Etc/UTC", and a zone's current name for an old one.
	TimeZone string
	// HomeAddress is where the lab's names point for the home network's
	// devices (config.Lab), for a DNS server such as Pi-hole to answer
	// them with; "" on a lab on the internet, or before it's known.
	HomeAddress string
	// HomeNames, on a lab whose controller is in the cloud, are the names
	// servers at home serve themselves, each with its home address
	// (config.Lab.HomeNames), sorted by name, for a DNS server such as
	// Pi-hole to answer them with; empty otherwise.
	HomeNames []HomeName
}

// HomeName is a name a server at home serves itself, and that server's
// home address.
type HomeName struct{ Name, Addr string }

// homeNames are names as LabContext.HomeNames.
func homeNames(names map[string]string) []HomeName {
	var out []HomeName
	for _, n := range slices.Sorted(maps.Keys(names)) {
		out = append(out, HomeName{Name: n, Addr: names[n]})
	}
	return out
}

// RouteContext is a resolved route.
type RouteContext struct {
	Subdomain string
	Host      string // e.g. passwords.lab.example.com
	URL       string // e.g. https://passwords.lab.example.com
	// Exposure is who reaches it now: private while the service's install
	// hooks haven't succeeded (instance.SettingUp), whatever was chosen.
	Exposure string
	// AfterSetup: it was chosen public, and will be once the service's
	// install hooks have succeeded (SPEC.md §8.1, "Public addresses wait
	// for setup").
	AfterSetup bool
	// Port is the host loopback port the route's container is published
	// on (0 until allocated).
	Port int
	// PublicPaths are private paths the Owner made public anyway.
	PublicPaths []string
}

// PortContext is a resolved package port, e.g. for an app to show
// "ssh://git@host:{{ .Ports.ssh.HostPort }}" in its clone URLs.
type PortContext struct {
	Enabled  bool
	HostPort int
	Protocol string
	// Exposure and AfterSetup are as for a route (RouteContext).
	Exposure   string
	AfterSetup bool
}

// DatabaseContext gives an app what it needs to connect to its database.
type DatabaseContext struct {
	Host string // container name on the service network
	Port int
	User string
	Name string
	// Schemas are a MySQL or MariaDB database's more schemas (pkgspec's
	// schemas): the package's name for each → its name on the server.
	Schemas map[string]string
}

func buildContext(lab config.Lab, p *pkgspec.Package, in *instance.Instance) *Context {
	ctx := &Context{
		Service: ServiceContext{Name: in.ID()},
		Lab: LabContext{Domain: lab.Domain, TimeZone: hosttime.ForApps(lab.Timezone), HomeAddress: lab.HomeAddress,
			HomeNames: homeNames(lab.HomeNames)},
		Settings:   map[string]any{},
		Routes:     map[string]RouteContext{},
		Ports:      map[string]PortContext{},
		Databases:  map[string]DatabaseContext{},
		Containers: map[string]ContainerContext{},
		SSO:        ssoContext(lab, p, in),
		Mail:       mailContext(lab, in.ID()),
	}
	for name := range p.Containers {
		ctx.Containers[name] = ContainerContext{Host: containerUnitName(in.ID(), name)}
	}

	for _, s := range p.Settings {
		if s.Type == pkgspec.SettingSecret {
			continue
		}
		val, ok := in.Settings[s.Key]
		if !ok {
			val = defaultValue(s, lab)
		}
		ctx.Settings[s.Key] = val
	}

	for name, r := range p.Routes {
		sub, exp, port := r.Subdomain, r.Exposure, 0
		var open []string
		if o, ok := in.Routes[name]; ok {
			open = o.PublicPaths
			if o.Subdomain != "" {
				sub = o.Subdomain
			}
			if o.Exposure != "" {
				exp = o.Exposure
			}
			port = o.Port
		}
		// Without an address yet, a route's address is its local one, where
		// an SSH tunnel reaches it: apps that must know their own address
		// (e.g. Vaultwarden's DOMAIN) still start (SPEC.md §6.6).
		host, url := "localhost", fmt.Sprintf("http://localhost:%d", port)
		if lab.HasAddress() {
			host = sub + "." + lab.Domain
			url = "https://" + host
		}
		later := exp == pkgspec.ExposurePublic && in.SettingUp
		if later {
			exp = pkgspec.ExposurePrivate
		}
		ctx.Routes[name] = RouteContext{Subdomain: sub, Host: host, URL: url, Exposure: exp, AfterSetup: later, Port: port,
			PublicPaths: open}
	}

	ctx.Ports = ResolvePorts(p, in)

	for name, d := range p.Databases {
		switch d.Type {
		case pkgspec.DBPostgres:
			ctx.Databases[name] = DatabaseContext{
				Host: dbUnitName(in.ID(), name), Port: 5432,
				User: pgIdent(in.ID(), name), Name: pgIdent(in.ID(), name),
			}
		case pkgspec.DBRedis:
			ctx.Databases[name] = DatabaseContext{Host: dbUnitName(in.ID(), name), Port: 6379}
		case pkgspec.DBMySQL, pkgspec.DBMariaDB:
			db := mysqlIdent(in.ID(), name)
			schemas := map[string]string{}
			for _, s := range d.Schemas {
				schemas[s] = db + "_" + s
			}
			ctx.Databases[name] = DatabaseContext{
				Host: dbUnitName(in.ID(), name), Port: 3306,
				User: db, Name: db, Schemas: schemas,
			}
		}
	}
	return ctx
}

// Values returns a service's setting values (package defaults filled in,
// secrets left out) and its resolved routes.
func Values(lab config.Lab, p *pkgspec.Package, in *instance.Instance) (map[string]any, map[string]RouteContext) {
	ctx := buildContext(lab, p, in)
	return ctx.Settings, ctx.Routes
}

// ResolvePorts applies an instance's port overrides to the package's
// defaults. A public port is private while the service's install hooks
// haven't succeeded (RouteContext.AfterSetup).
func ResolvePorts(p *pkgspec.Package, in *instance.Instance) map[string]PortContext {
	ports := map[string]PortContext{}
	for name, pp := range p.Ports {
		pc := PortContext{Enabled: pp.Enabled, HostPort: pp.HostPort, Protocol: pp.Proto(), Exposure: pp.DefaultExposure()}
		if o, ok := in.Ports[name]; ok {
			if o.Enabled != nil {
				pc.Enabled = *o.Enabled
			}
			if o.HostPort != 0 {
				pc.HostPort = o.HostPort
			}
			if o.Exposure != "" {
				pc.Exposure = o.Exposure
			}
		}
		// A port made public before an update said its app trusts local
		// addresses stays at home (pkgspec.Package.StaysHome).
		if pc.Exposure == pkgspec.ExposurePublic && p.StaysHome(name) {
			pc.Exposure = pkgspec.ExposurePrivate
		}
		if pc.Exposure == pkgspec.ExposurePublic && in.SettingUp {
			pc.Exposure, pc.AfterSetup = pkgspec.ExposurePrivate, true
		}
		ports[name] = pc
	}
	return ports
}

func defaultValue(s pkgspec.Setting, lab config.Lab) any {
	if s.Default == pkgspec.DefaultAuto {
		return lab.HasGPU // docs/ASSUMPTIONS.md G1
	}
	if s.Default != nil {
		return s.Default
	}
	switch s.Type {
	case pkgspec.SettingBool:
		return false
	case pkgspec.SettingInt:
		return 0
	}
	return ""
}

// pgIdent returns a Postgres-safe user/database name: the service name, plus
// the database name when it isn't "main".
func pgIdent(service, db string) string {
	id := service
	if db != "main" {
		id += "_" + db
	}
	return strings.ReplaceAll(id, "-", "_")
}

// mysqlIdent is a MySQL or MariaDB user and database name: as Postgres's,
// but MySQL's user names have at most 32 characters, so a longer one keeps
// its start and gains a short hash of the whole, which stays the same.
func mysqlIdent(service, db string) string {
	id := pgIdent(service, db)
	if len(id) <= 32 {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return id[:23] + "_" + hex.EncodeToString(sum[:])[:8]
}

// templateFuncs are the functions packages' templates may use beyond Go's
// own: json writes a value as a JSON string (a lab's name may hold
// quotes), pathescape escapes it for a URL path (Forgejo's callback holds
// its sign-in source's name).
var templateFuncs = template.FuncMap{
	"json": func(v any) (string, error) {
		b, err := json.Marshal(v)
		return string(b), err
	},
	"pathescape": url.PathEscape,
}

// render executes a template string against the context. Strings without
// template syntax are returned unchanged.
func (c *Context) render(where, s string) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	t, err := template.New(where).Option("missingkey=error").Funcs(templateFuncs).Parse(s)
	if err != nil {
		return "", fmt.Errorf("%s: %w", where, err)
	}
	var b strings.Builder
	if err := t.Execute(&b, c); err != nil {
		return "", fmt.Errorf("%s: %w", where, err)
	}
	return b.String(), nil
}

// enabled evaluates a `when:` condition. Empty means always enabled.
func (c *Context) enabled(where, when string) (bool, error) {
	if when == "" {
		return true, nil
	}
	out, err := c.render(where, when)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(out) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("%s: condition must render to true or false, got %q", where, out)
}

// PortHost is the name people connect to a service's ports at: its main
// web address's (the "web" route, else the first by name), or for a
// service with no web address, its ID under the lab's domain
// (rustdesk.<domain>), kept for it like an address (state.Desired). ""
// for a service with no ports, or a lab with no address yet.
func PortHost(lab config.Lab, p *pkgspec.Package, in *instance.Instance) string {
	if len(p.Ports) == 0 || !lab.HasAddress() {
		return ""
	}
	if len(p.Routes) == 0 {
		return cmp.Or(in.Subdomain, in.ID()) + "." + lab.Domain
	}
	_, routes := Values(lab, p, in)
	if rc, ok := routes["web"]; ok {
		return rc.Host
	}
	return routes[slices.Sorted(maps.Keys(routes))[0]].Host
}

// PublicPorts says whether any of a service's ports takes connections
// from anywhere: enabled, public, and not paused (Paused) or still
// setting up (ResolvePorts).
func PublicPorts(lab config.Lab, p *pkgspec.Package, in *instance.Instance) bool {
	if Paused(lab, p, in) {
		return false
	}
	for _, pc := range ResolvePorts(p, in) {
		if pc.Enabled && pc.Exposure == pkgspec.ExposurePublic {
			return true
		}
	}
	return false
}
