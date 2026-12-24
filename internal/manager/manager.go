package manager

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/b2"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/maintenance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/registry"
	"roostack.cloud/roostack/internal/s3api"
	"roostack.cloud/roostack/internal/sso"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/usererr"
)

// Types shared with the node that does the work (internal/node), under
// the names the web layer uses.
type (
	ApplyStatus   = node.ApplyStatus
	HookStatus    = node.HookStatus
	SSOHookStatus = node.SSOHookStatus
	ActionError   = node.ActionError
)

// ErrNotFound means no such package or installed service.
var ErrNotFound = node.ErrNotFound

// Manager is the controller side of the lab (SPEC.md §10.3): it keeps
// desired state (instance files), decides what each server runs, and
// hands that to the server as an Assignment. Server work (applying,
// install hooks, actions) happens in the Node.
type Manager struct {
	// The lab and its servers.
	Lab config.Lab
	Log *slog.Logger
	// Version is the running Roostack's (main.version), checked against
	// the requires.roostack of a package the Owner adds (SPEC.md §8.3.5);
	// empty is a development build, which runs everything.
	Version string
	// Node is this server (the controller).
	Node node.Node
	// Others lists the lab's other servers (SPEC.md §10); nil if none.
	Others func() []RemoteServer
	// Registry records the other servers (removing, renaming).
	Registry ServerRegistry
	// RenameSelf renames this server (optional).
	RenameSelf func(name string) error
	// Activity shows problems building an assignment (optional).
	Activity *activity.Registry
	// UpdateLab saves a change to lab.yaml (config.Update), for settings
	// changed without a restart (optional).
	UpdateLab func(change func(*config.Lab)) error
	// Submit queues a job with the maintenance coordinator (optional).
	Submit func(maintenance.Job)
	// Settings are the controller's settings (store.Store): servers'
	// locations and direct links (links.go; optional).
	Settings KV
	// Audit records what Roostack did by itself in the audit log, such as
	// a restore that worked ending a hold (hold.go; optional).
	Audit func(ctx context.Context, action, detail string)
	// Applying is told each apply has started, with the services saved as
	// it will apply them (optional): the domain itself's simple page lists
	// some of their addresses (SPEC.md §5.3).
	Applying func()
	// LoadDumps is told a service a lab restore put back has been turned
	// on, so its databases' dumps can be loaded now (instance.DumpsPending,
	// labrestore; optional).
	LoadDumps func()

	// Services: the newest index the controller has fetched from the
	// service registry (registry.Fetcher.Index; nil before the first),
	// for withdrawals of installed services (withdrawals.go; optional).
	RegistryIndex func() (*registry.Index, error)
	// Public access: Roostack Cloud's relay, a way in for public visitors
	// (edge.go).
	Relay Relay
	// CloudPublic is Roostack Cloud's say on which public services its
	// roost.ac names and relay carry (cloudpublic.go; nil funcs: no Cloud).
	CloudPublic CloudPublic
	// Media libraries: the servers' libraries (store.Store; SPEC.md §8.1,
	// "Media libraries"). Nil: none.
	Libraries LibraryStore
	// People is the lab's VPN devices, and who may use each service
	// (store.Store; vpn.go). Nil: no VPN. SyncNetwork updates the
	// controller's side of Roostack's network when the server devices
	// connect to changes (labnet.Hub.SyncPeers; optional).
	People      PeopleStore
	SyncNetwork func(ctx context.Context) error

	// Backups (backups.go; optional). BackupStore records backup
	// providers and targets, and OpenRepo opens a repository with the
	// recovery key.
	BackupStore BackupStore
	OpenRepo    func(url string, env []string) *backup.Repo
	// SealFolder keeps the controller's seal for the folder it backs up
	// in (backup.WriteSeal; folder.go). Nil: none kept.
	SealFolder func(folder string) error
	// CloudBackup is Roostack Cloud backup, when the lab is linked (nil:
	// none): its short-lived keys and the lab's usage (SPEC.md §6.9).
	CloudBackup CloudBackup
	// HasRecoveryKey reports whether the lab has its recovery key yet;
	// EnsureRecoveryKey makes it when the first backup is set up (optional).
	HasRecoveryKey    func() bool
	EnsureRecoveryKey func() error
	// Drives are this server's drives, for backups on them (roostack-agent).
	Drives DriveAgent
	// NewB2 makes a Backblaze client (tests; nil uses the real service).
	NewB2 func(keyID, key string) *b2.Client
	// NewS3 makes an S3 client for an online storage account (tests; nil
	// uses the account's endpoint).
	NewS3 func(s3 S3Provider) *s3api.Client

	// Storage at other labs (remotestorage.go; optional): the agent for
	// links between labs, and a hook when this lab starts storing at
	// another.
	LinkAgent   LinkAgent
	RemoteAdded func(RemoteStorage)

	// Applying (servers.go). mu guards state changes (install, remove)
	// and what is still to hand over to the servers.
	mu sync.Mutex
	// secrets holds values typed into install forms, by service, until
	// the next assignment hands them to the service's server. Never
	// written to disk.
	secrets map[string]map[string][]byte
	// setUp lists newly installed services whose install hooks the node
	// should run. setUpAsked are the services whose lost setup Roostack
	// asked for again (CheckSetUps), so it's asked for only once.
	setUp      []string
	setUpAsked map[string]bool
	// assignErr is why the last assignment couldn't be built, if it failed.
	assignErr error
	// pulls are when each server last fetched its assignment.
	pulls pullTimes
	// saved is lab.yaml as last saved while running (saveLab); nil until
	// the first change, when it's Lab.
	saved atomic.Pointer[config.Lab]
	// mailReady is whether the lab can send email, once Settings → Email
	// has said (SetMailReady); Lab's, as lab.yaml was read, until then.
	mailReady atomic.Pointer[bool]

	// Services: what's being done to each (busy.go), those a restart left
	// stopped that couldn't be put right yet (stopped.go), those updating
	// (update.go) and those being switched to their brought data
	// (import.go).
	work      work
	stuck     atomic.Pointer[map[string]CutShort]
	askedLoad time.Time // when LoadDumps was last asked by WatchStopped
	upd       updates
	switching switchingSet
	// ssoClients are the services the sign-in page knows, as last read
	// (at ssoAt), guarded by ssoMu (sso.go).
	ssoMu      sync.Mutex
	ssoClients []sso.Client
	ssoAt      time.Time
	// stopsKey is what the last assignment stopped (markStops), and
	// awaiting the servers whose last backup a stop waits for
	// (withdrawals.go).
	stopsKey string
	awaiting map[string]bool
	// advisedKey is what the last assignment paused for security
	// advisories (markAdvisories), to tell a change.
	advisedKey string

	// Public access: relayMu makes updates to Roostack Cloud's relay one
	// at a time, so an older one can't reach Cloud after a newer one
	// (edge.go). relayGen counts updates (under mu), so a background one
	// gives way to any newer; relayWG is the background ones still
	// running.
	relayMu  sync.Mutex
	relayGen uint64
	relayWG  sync.WaitGroup
	// refused are the services Roostack Cloud won't carry as the last
	// assignment worked them out (cloudpublic.go), by ID, for the lab's
	// public names (withStatusPage).
	refused atomic.Pointer[map[string]string]
	// ClientSecrets is the controller's own secrets, where it keeps the
	// client secret of every app with single sign-on on, wherever it runs,
	// for the sign-in page (sso.go); nil keeps none for other servers.
	ClientSecrets SecretKeeper
	// direct are the servers serving their public routes themselves as
	// the last assignment worked them out (direct.go).
	direct     atomic.Pointer[[]string]
	directHome atomic.Pointer[map[string]string]

	// registryWG is RegistryChanged's background updates still running
	// (withdrawals.go), so Wait covers them too.
	registryWG sync.WaitGroup

	// Servers: direct links between them (links.go).
	links linkState

	// Backups: what the junk checks remember (quarantine.go), Backblaze
	// buckets' lifecycle rules (destination.go).
	junk   junkState
	hidden hiddenCache
	// datesMu guards the setting of what's known of backups' dates
	// (backupdates.go).
	datesMu sync.Mutex
	// Storage at other labs: each one's latest answer, by Ref (remoteMu),
	// and changes to their records one at a time (servers' users are
	// added as their backups are set up; remotestorage.go).
	remoteMu   sync.Mutex
	remoteSeen map[string]labnet.GuestUsage
	// remoteSilent is when each host that announced a move stopped
	// answering (remotestorage.go, followMove).
	remoteSilent   map[string]time.Time
	remoteConfigMu sync.Mutex

	// feats are the features with types of their own (core.go).
	feats features

	// waits are how long it waits for some things; tests shorten them.
	waits waits
}

// waits are how long the controller waits for some things. Each is zero
// for the constant of the same name beside its use, and a test sets its
// own Manager's, so tests that shorten them can run in parallel.
type waits struct {
	// applyWait (move.go), restoreWatch (hold.go), lastBackupCheck
	// (withdrawals.go), linkGrace (links.go), pruneRetry (backups.go) and
	// pullGap (servers.go).
	applyWait, restoreWatch, lastBackupCheck, linkGrace, pruneRetry, pullGap time.Duration
	// Checking an updated service (update.go), and how often a server's
	// update or switch to brought data is looked at (statusEvery).
	healthWait, healthStable, healthEvery, failedFor, statusEvery time.Duration
}

// labNow is lab.yaml as it is now: Lab with the settings changed while
// running (saveLab). Its public access settings, the status page's switch
// and the registry's stops are read from here; Lab's other settings change
// only with a restart.
func (m *Manager) labNow() config.Lab {
	l := m.Lab
	if saved := m.saved.Load(); saved != nil {
		l = *saved
	}
	if ready := m.mailReady.Load(); ready != nil {
		l.MailReady = *ready
	}
	return l
}

// SetMailReady tells the manager whether the lab can send email now, as
// Settings → Email has it, and applies if that changed, so that services
// get the lab's mail server's settings or lose them (SPEC.md §6.13).
func (m *Manager) SetMailReady(ready bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.labNow().MailReady == ready {
		return
	}
	m.mailReady.Store(&ready)
	reason := "Email is set up now, so services that send email are getting the lab's mail server's settings"
	if !ready {
		reason = "Email isn't set up any more, so services that send email are losing the lab's mail server's settings"
	}
	m.startApplyLocked(reason)
}

// saveLab saves a change to lab.yaml (UpdateLab, if set) and makes it
// labNow's. Callers hold mu, so changes don't overlap.
func (m *Manager) saveLab(change func(*config.Lab)) error {
	if m.UpdateLab != nil {
		if err := m.UpdateLab(change); err != nil {
			return err
		}
	}
	l := m.labNow()
	change(&l)
	m.saved.Store(&l)
	return nil
}

// CatalogItem is one package in the catalog.
type CatalogItem struct {
	Name        string
	Title       string
	Description string
	// Categories and Keywords are its about: filters and search terms
	// (SPEC.md §8.3.6); Icon says its logo is there (PackageIcon).
	Categories []string
	Keywords   []string
	Icon       bool
	Installed  bool
	// Local is a package the Owner added themselves ("Your own", SPEC.md
	// §8.3.4), not one from the service registry.
	Local bool
}

// Catalog lists every package, marking the installed ones: the Owner's
// own, then the registry's. A registry package with the name of one of
// the Owner's own isn't listed: theirs keeps the name (SPEC.md §8.3.4).
func (m *Manager) Catalog() ([]CatalogItem, error) {
	installed, err := m.installed()
	if err != nil {
		return nil, err
	}
	locals, err := state.LocalPackageNames(m.Lab.Paths)
	if err != nil {
		return nil, err
	}
	var items []CatalogItem
	local := map[string]bool{}
	for _, name := range locals {
		local[name] = true
		p, err := state.LoadLocalPackage(m.Lab.Paths, name)
		if err != nil {
			m.Log.Error("loading one of your own packages", "package", name, "err", err)
			continue
		}
		_, err = os.Stat(state.LocalIconFile(m.Lab.Paths, p))
		items = append(items, CatalogItem{Name: p.Name, Title: p.Title, Description: p.Description, Categories: p.About.Categories,
			Keywords: p.About.Keywords, Icon: err == nil, Installed: installed[p.Name], Local: true})
	}

	entries, err := os.ReadDir(m.Lab.Paths.CatalogDir)
	if errors.Is(err, os.ErrNotExist) {
		entries = nil // nothing fetched from the registry yet (SPEC.md §8.3.3)
	} else if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || local[e.Name()] {
			continue
		}
		p, err := state.LoadCatalogPackage(m.Lab.Paths, e.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue // only its logo: it needs a newer Roostack (registry.Listed)
		}
		if err != nil {
			// One broken package shouldn't hide the rest of the catalog.
			m.Log.Error("loading package", "package", e.Name(), "err", err)
			continue
		}
		// The catalog is registry packages, which follow the package
		// policy (SPEC.md §8.3.4: the registry's CI won't publish one that
		// doesn't); one that breaks it anyway is a registry bug, so it's
		// logged, and installing it says why it can't be (Install).
		for _, problem := range p.Policy() {
			m.Log.Error("package breaks the package policy", "package", p.Name, "problem", problem)
		}
		item := CatalogItem{Name: p.Name, Title: p.Title, Description: p.Description, Categories: p.About.Categories,
			Keywords: p.About.Keywords, Installed: installed[p.Name]}
		if p.About.Icon != "" {
			_, err := os.Stat(filepath.Join(m.Lab.Paths.CatalogPackageDir(p.Name), p.About.Icon))
			item.Icon = err == nil
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b CatalogItem) int { return strings.Compare(a.Title, b.Title) })
	return items, nil
}

// Package returns what installing a package would install: one of the
// Owner's own by that name, or else the newest version in the catalog. An
// installed service uses the lab's own copy (ServicePackage, SPEC.md
// §8.3.1).
func (m *Manager) Package(name string) (*pkgspec.Package, error) {
	if !pkgspec.ValidName(name) {
		return nil, ErrNotFound
	}
	p, err := state.LoadLocalPackage(m.Lab.Paths, name)
	if !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	p, err = state.LoadCatalogPackage(m.Lab.Paths, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return p, err
}

// InstallRequest is what the install form collects. Values are raw form
// strings; Install converts them using the package's setting types.
type InstallRequest struct {
	// Subdomain for the package's main route; empty keeps the default.
	Subdomain string
	// Settings holds non-secret settings. A missing bool means false
	// (an unticked checkbox).
	Settings map[string]string
	// Secrets holds secret settings the user must provide.
	Secrets map[string]string
	// Host is the server to run it on (a node ID); empty is this one.
	Host string
	// Public makes its addresses public from the start, except any its
	// package says aren't safe to: the default on a lab on the internet,
	// where private means only through an SSH tunnel (SPEC.md §6.12).
	Public bool
	// Name and Title are a second copy's own (SPEC.md §8.2): its ID,
	// which never changes, and what people call it. Empty for the first
	// copy, which is named after its package.
	Name, Title string
	// AcceptRisks says the Owner has read what one of their own packages
	// asks for that registry packages can't (Package.Risks) and wants it
	// installed anyway (SPEC.md §8.3.4). The web layer lets only the
	// Owner set it.
	AcceptRisks bool
	// Libraries are the media libraries of its server it may read, for a
	// package that reads them; when LibrariesChosen is false (no form
	// asked), all of them (SPEC.md §8.1, "Media libraries").
	Libraries       []string
	LibrariesChosen bool
	// BringData installs it to wait for its data (SPEC.md §8.4): only
	// its databases run, its install-only settings aren't asked for and
	// its install hooks don't run (the Owner only, in the web layer).
	BringData bool
	// SSO turns single sign-on on from the start (SPEC.md §5.2, the
	// install form's tick, on by default), where the service's page could
	// turn it on (SSOAvailable): a package that has it, on a lab with an
	// address, on this server. It's ignored anywhere else.
	SSO bool
}

// clashError says what to do about a web address or port that another
// service already has (state.Desired's HostInUseError and PortInUseError),
// or returns err as it is. Here the clash isn't a port the person is
// choosing (setPort says that itself): it's a package's port, so the way
// out is changing the other service's.
func clashError(err error) error {
	var he *state.HostInUseError
	var pe *state.PortInUseError
	switch {
	case errors.As(err, &he):
		return usererr.New("That web address is already used by another service, so choose a different one.")
	case errors.As(err, &pe) && pe.UsedBy == "":
		return usererr.New("%s would use port %d, but that's one of the ports Roostack is keeping for its web services (%d-%d), so its package needs a different port.",
			pe.Service, pe.Port, config.DefaultRoutePortMin, config.DefaultRoutePortMax)
	case errors.As(err, &pe):
		return usererr.New("%s would use port %d, but %s is already using it, so change the port on that service's page and try again.",
			pe.Service, pe.Port, pe.UsedBy)
	}
	return err
}

// Install adds a service to desired state and starts applying it. It's
// private (the home network, or on a lab on the internet only through an
// SSH tunnel) unless req.Public makes it public from the start.
func (m *Manager) Install(ctx context.Context, name string, req InstallRequest) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	p, err := m.Package(name)
	if err != nil {
		return err
	}
	if err := m.CheckPolicy(p, req.AcceptRisks); err != nil {
		return err
	}
	// Over its data from before, with its first-time settings left
	// empty, the app keeps what it has: they aren't asked for, and the
	// install hooks don't run (SPEC.md §8.1, "hooks").
	keep := false
	if setupLeftEmpty(p, req) {
		if d, id, err := m.draft(p, req, true, false); err == nil {
			keep = len(m.leftData(ctx, d.Host, id)) > 0
		}
	}
	keep = keep || req.BringData
	in, id, err := m.draft(p, req, false, keep)
	if err != nil {
		return err
	}
	in.Local = m.IsLocal(p.Name)
	in.AwaitingData = req.BringData
	// Install hooks (e.g. creating the admin account) run once the
	// service has started, and its addresses stay private until they've
	// succeeded (SPEC.md §8.1, "Public addresses wait for setup"). A
	// package with install-only secrets but no hooks has finished setting
	// up once it has started: its secrets are forgotten then.
	setUp := p.NeedsSetUp() && !keep
	in.SettingUp = setUp
	secrets := map[string][]byte{}
	for _, s := range p.Settings {
		// A key the app makes (from_hook) comes only from its hook, never
		// from the form.
		if s.Type != pkgspec.SettingSecret || s.Generate || s.FromHook || keep && s.InstallOnly {
			continue
		}
		v := req.Secrets[s.Key]
		if v == "" {
			return usererr.New("%s is required.", s.Title)
		}
		if err := checkSecret(s, v); err != nil {
			return err
		}
		secrets[node.SecretName(id, s.Key)] = []byte(v)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return err
	}
	for _, s := range services {
		switch {
		case s.Name() == id && id == p.Name:
			return usererr.New("%s is already installed. To add another copy, give it a name of its own.", p.Title)
		case s.Name() == id:
			return usererr.New("A service called %s is already installed. Choose another name.", id)
		}
	}
	services = append(services, state.Service{Instance: in, Package: p})
	if err := m.allocateAndSave(services[:len(services)-1]); err != nil {
		return err
	}
	onNode := m.onNode(services, in.Host)
	if _, err := state.AllocatePorts(onNode); err != nil {
		return err
	}
	// Check the server's services still generate, and no hostname is used
	// twice in the lab, before saving anything.
	if _, err := state.Desired(m.Lab, onNode, m.proxied(services, in.Host)...); err != nil {
		return clashError(err)
	}
	// The lab keeps the package file it installs from, before the
	// instance that uses it (SPEC.md §8.3.1).
	if err := state.KeepPackage(m.Lab.Paths, p.Name, p.Version); err != nil {
		return err
	}
	if err := in.Save(state.InstanceFile(m.Lab, id)); err != nil {
		return err
	}
	// Its shared folders are libraries the services there read, as every
	// library is by default (SPEC.md §8.1, "A service's folder as a
	// library").
	for _, st := range p.SharedStorage() {
		if l := pkgspec.SharedLibrary(id, st); l != "" {
			if err := m.addReaderLibraryLocked(services, in.Host, l); err != nil {
				return err
			}
		}
	}
	if in.SSO {
		m.ssoMu.Lock()
		m.ssoClients = nil // read again: the sign-in page has a new app
		m.ssoMu.Unlock()
	}
	if setUp {
		m.setUp = append(m.setUp, id)
	}
	if m.secrets == nil {
		m.secrets = map[string]map[string][]byte{}
	}
	m.secrets[id] = secrets
	m.startApplyLocked("Installing " + id)
	return nil
}

// checkSecret checks a value typed for a secret setting: long enough, and
// on one line.
func checkSecret(s pkgspec.Setting, v string) error {
	if s.MinLength > 0 && len([]rune(v)) < s.MinLength {
		return usererr.New("%s must be at least %d characters.", s.Title, s.MinLength)
	}
	if strings.ContainsAny(v, "\n\r\x00") {
		return usererr.New("%s can't contain line breaks.", s.Title)
	}
	return nil
}

// draft is the service an install request describes, not yet saved and
// without its ports: its server, title, name (returned as its ID),
// settings and addresses. Secrets are Install's alone. A lenient draft
// (for the summary, while the form is being filled in) leaves out
// settings that aren't valid yet, so they take the package's defaults.
// keep leaves out the install-only settings (over data from before).
func (m *Manager) draft(p *pkgspec.Package, req InstallRequest, lenient, keep bool) (*instance.Instance, string, error) {
	host := cmp.Or(req.Host, m.Lab.NodeID)
	if m.node(host) == nil {
		return nil, "", usererr.New("Choose which server will run %s.", p.Title)
	}
	// A package requiring single sign-on can't run where it doesn't work;
	// the summary, while the form is being filled in, goes on without it.
	if why := m.ssoRequiredProblem(p, host); why != "" && !lenient {
		return nil, "", usererr.New("%s", why)
	}
	in := &instance.Instance{Package: p.Name, Host: host, Version: p.Version, Updates: instance.UpdatesNotify,
		Settings: map[string]any{}, SSO: (req.SSO || p.RequiresSSO()) && m.ssoAtInstall(p, host)}
	title, err := checkTitle(req.Title, p)
	if err != nil {
		return nil, "", err
	}
	in.Title = title
	// In a lab mixing processors, it may have no build for this server's
	// (SPEC.md §8.3.3).
	if err := m.checkArch(context.Background(), p, p.Title, host); err != nil {
		return nil, "", err
	}
	if p.ReadsLibraries() {
		in.Libraries = m.chosenLibraries(context.Background(), host, req.Libraries, req.LibrariesChosen)
	}
	id := p.Name
	if n := strings.ToLower(strings.TrimSpace(req.Name)); n != "" && n != p.Name {
		if !strings.HasPrefix(n, p.Name+"-") || !instance.ValidName(n) {
			return nil, "", usererr.New("Its name is %s, or %s- and then lowercase letters, digits, and dashes (up to %d in all), e.g. %s-work.",
				p.Name, p.Name, instance.MaxName, p.Name)
		}
		id, in.Name = n, n
	}
	for _, s := range p.Settings {
		if s.Type == pkgspec.SettingSecret || keep && s.InstallOnly {
			continue
		}
		raw, given := req.Settings[s.Key]
		v, err := parseSetting(s, raw, given)
		if err != nil && lenient {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		in.Settings[s.Key] = v
	}
	if sub := strings.ToLower(strings.TrimSpace(req.Subdomain)); sub != "" {
		switch route := MainRoute(p); {
		case route != "":
			in.Routes = map[string]instance.RouteOverride{route: {Subdomain: sub}}
		case len(p.Ports) > 0:
			// The name its connections are at; its ID needs no saying.
			if sub != in.ID() {
				in.Subdomain = sub
			}
		default:
			return nil, "", usererr.New("%s has no address to choose.", p.Title)
		}
	}
	if req.Public {
		for name, r := range p.Routes {
			if r.Public.Unsafe != "" {
				continue // stays private: making it public needs its warning
			}
			if in.Routes == nil {
				in.Routes = map[string]instance.RouteOverride{}
			}
			o := in.Routes[name]
			o.Exposure = pkgspec.ExposurePublic
			in.Routes[name] = o
		}
	}
	if err := in.Validate(p); err != nil {
		return nil, "", usererr.New("%s", err)
	}
	return in, id, nil
}

// InstallSummary is what installing a package with these choices would
// set up (generate.Summary), and how that compares with the memory of the
// server it would run on.
type InstallSummary struct {
	*generate.Summary
	Server ServerMemory
	// LeftData are the service's data folders from before on its server
	// (it was installed there and removed, which keeps its data): the app
	// starts with what's in them. None if it starts afresh, or the server
	// couldn't say.
	LeftData []string
}

// ServerMemory is a server's memory, for the install summary (SPEC.md
// §8.3.4): what it has, what's free now, and what the services installed
// on it expect.
type ServerMemory struct {
	// Name is the server's name; This, that it's the one serving the
	// page; Servers, how many the lab has (to suggest another).
	Name    string
	This    bool
	Servers int
	// Total and Available are the server's own figures (node.MemoryInfo);
	// zero when it couldn't say (unreachable, say).
	Total, Available int64
	// Expected adds up what its installed services expect
	// (generate.ExpectedMemory).
	Expected int64
}

// memoryWait is how long the summary waits for a server to report its
// memory: the page asks again whenever the form changes, so a server that
// doesn't answer shouldn't hold it up.
const memoryWait = 3 * time.Second

// InstallSummary is what installing a package with these choices would
// set up, for the install page to show first (SPEC.md §8.3.4). Nothing is
// saved; the route ports are the ones Install would pick now. Secrets
// aren't needed: the generated files never hold them.
func (m *Manager) InstallSummary(name string, req InstallRequest) (*InstallSummary, error) {
	p, err := m.Package(name)
	if err != nil {
		return nil, err
	}
	in, _, err := m.draft(p, req, true, false)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	services, err := state.LoadServices(m.Lab)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	installed := m.onNode(services, in.Host)
	services = append(services, state.Service{Instance: in, Package: p})
	if _, err := state.AllocatePorts(m.onNode(services, in.Host)); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), memoryWait)
	defer cancel()
	left := m.leftData(ctx, in.Host, cmp.Or(in.Name, p.Name))
	// Its addresses wait for its install hooks, as Install will decide
	// (SPEC.md §8.1, "Public addresses wait for setup").
	keep := req.BringData || setupLeftEmpty(p, req) && len(left) > 0
	in.SettingUp = p.NeedsSetUp() && !keep
	sum, err := generate.Summarize(m.Lab, p, in)
	if err != nil {
		return nil, err
	}
	out := &InstallSummary{Summary: sum, Server: ServerMemory{Servers: 1 + len(m.others())}, LeftData: left}
	n := m.node(in.Host)
	id := n.Identity()
	out.Server.Name, out.Server.This = id.Name, id.ID == m.Lab.NodeID || in.Host == ""
	for _, s := range installed {
		mem, err := generate.ExpectedMemory(m.Lab, s.Package, s.Instance)
		if err != nil {
			m.Log.Warn("expected memory", "service", s.Name(), "err", err)
			continue
		}
		out.Server.Expected += mem
	}
	if nm := node.Capability(n, node.Node.Memory); nm != nil {
		if info, err := nm.MemoryInfo(ctx); err == nil {
			out.Server.Total, out.Server.Available = info.Total, info.Available
		} else {
			m.Log.Warn("server memory", "server", id.Name, "err", err)
		}
	}
	return out, nil
}

// PackageFile is the file of the package Package returns, as written, for
// people to read before installing (SPEC.md §8.3.4).
func (m *Manager) PackageFile(name string) ([]byte, error) {
	p, err := m.Package(name)
	if err != nil {
		return nil, err
	}
	path := m.Lab.Paths.CatalogPackageFile(name, p.Version)
	if m.IsLocal(name) {
		path = filepath.Join(m.Lab.Paths.LocalPackageDir(name), p.Version+".yaml")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return data, err
}

// PackageIcon is a package's logo (about.icon, a PNG beside its file;
// SPEC.md §8.3.6). It's also there for a package listed but needing a
// newer Roostack, which has only its logo (icon.png) in the catalog.
func (m *Manager) PackageIcon(name string) ([]byte, error) {
	path := filepath.Join(m.Lab.Paths.CatalogPackageDir(name), "icon.png")
	p, err := m.Package(name)
	switch {
	case errors.Is(err, ErrNotFound) && pkgspec.ValidName(name):
	case err != nil:
		return nil, err
	case m.IsLocal(name):
		path = state.LocalIconFile(m.Lab.Paths, p)
	case p.About.Icon == "":
		return nil, ErrNotFound
	default:
		path = filepath.Join(m.Lab.Paths.CatalogPackageDir(name), p.About.Icon)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return data, err
}

// PortStatus is a package port with its current settings, for the
// service page.
type PortStatus struct {
	Name        string
	Title       string
	Description string
	// Outside is the well-known port devices use, which the server's
	// firewall sends to its port (pkgspec.Port.OutsidePort), or 0.
	Outside int
	// KeepsAddresses: the port's container sees each client's own
	// address (pkgspec.Container.ClientAddresses); otherwise every
	// connection reaches it from Podman's address on its server.
	KeepsAddresses bool
	// StaysHome: the port can't be made public (pkgspec.Package.StaysHome).
	StaysHome bool
	generate.PortContext
}

// Ports lists an installed service's package ports.
func (m *Manager) Ports(name string) ([]PortStatus, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, err
	}
	resolved := generate.ResolvePorts(p, in)
	var ports []PortStatus
	for _, pn := range slices.Sorted(maps.Keys(p.Ports)) {
		pp := p.Ports[pn]
		c := p.Containers[pp.Container]
		ports = append(ports, PortStatus{Name: pn, Title: pp.Title, Description: pp.Description, Outside: pp.OutsidePort,
			KeepsAddresses: c != nil && c.ClientAddresses, StaysHome: p.StaysHome(pn), PortContext: resolved[pn]})
	}
	return ports, nil
}

// SetPort turns a package port on or off, or moves it to another host
// port, and applies the change. Ports stay private (home network only);
// public ports come with the firewall and CrowdSec (SPEC.md §6.10).
func (m *Manager) SetPort(ctx context.Context, name, port string, enabled bool, hostPort int) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(services, func(s state.Service) bool { return s.Name() == name })
	if i < 0 {
		return ErrNotFound
	}
	p, in := services[i].Package, services[i].Instance
	pp := p.Ports[port]
	if pp == nil {
		return ErrNotFound
	}
	if hostPort < pkgspec.MinHostPort || hostPort > 65535 {
		return usererr.New("Choose a port number from %d to 65535.", pkgspec.MinHostPort)
	}
	if in.Ports == nil {
		in.Ports = map[string]instance.PortOverride{}
	}
	o := in.Ports[port]
	o.Enabled, o.HostPort = &enabled, hostPort
	if hostPort == pp.HostPort {
		o.HostPort = 0 // keep following the package's default
	}
	in.Ports[port] = o
	if _, err := state.Desired(m.Lab, state.OnNode(services, in.Host)); err != nil {
		var pe *state.PortInUseError
		switch {
		case errors.As(err, &pe) && pe.UsedBy == "":
			return usererr.New("Roostack keeps ports %d-%d for its web services. Choose another port.",
				config.DefaultRoutePortMin, config.DefaultRoutePortMax)
		case errors.As(err, &pe):
			return usererr.New("Port %d is already used by %s. Choose another port.", pe.Port, pe.UsedBy)
		}
		return clashError(err)
	}
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked("Changing " + name + "'s connections")
	return nil
}

// SetPortExposure lets a package port take connections from anywhere,
// or from the home network and the lab's VPN only (the Owner's choice,
// like a web address's: SPEC.md §8.1, "Public ports"), and applies the
// change.
func (m *Manager) SetPortExposure(ctx context.Context, name, port string, public bool) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, in, err := m.installedService(name)
	if err != nil {
		return err
	}
	pp := p.Ports[port]
	if pp == nil {
		return ErrNotFound
	}
	if public && pp.OutsidePort != 0 {
		return usererr.New("%s can only take connections from your home network and the lab's VPN: an open %s server on the internet would be used to attack others.",
			pp.Title, pkgspec.OutsidePorts[pp.OutsidePort])
	}
	if public && p.StaysHome(port) {
		return usererr.New("%s can only take connections from your home network and the lab's VPN: %s lets nearby addresses in more easily, and it would see everyone on the internet as nearby.",
			pp.Title, titleOf(p, in.Title))
	}
	if in.Ports == nil {
		in.Ports = map[string]instance.PortOverride{}
	}
	o := in.Ports[port]
	o.Exposure = pkgspec.ExposurePrivate
	if public {
		o.Exposure = pkgspec.ExposurePublic
	}
	if o.Exposure == pp.DefaultExposure() {
		o.Exposure = "" // keep following the package's default
	}
	in.Ports[port] = o
	if err := in.Validate(p); err != nil {
		return usererr.New("%s", err)
	}
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked("Changing who can reach " + name)
	return nil
}

// PortHost is the name people connect to a service's ports at
// (generate.PortHost; "" if it has none).
func (m *Manager) PortHost(name string) string {
	p, in, err := m.installedService(name)
	if err != nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return generate.PortHost(m.labNow(), p, in)
}

// checkTitle tidies a title for a service: empty when it's the package's
// own (so it follows the package's), and short and on one line.
func checkTitle(title string, p *pkgspec.Package) (string, error) {
	title = strings.TrimSpace(title)
	if len([]rune(title)) > 60 || strings.ContainsAny(title, "\n\r\x00") {
		return "", usererr.New("Choose a shorter title, on one line.")
	}
	if title == p.Title {
		return "", nil
	}
	return title, nil
}

// SetTitle changes what people call a service (its ID never changes:
// SPEC.md §8.2). Empty goes back to its package's title. Only the pages
// change: nothing is applied.
func (m *Manager) SetTitle(ctx context.Context, name, title string) error {
	if !instance.ValidName(name) {
		return ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	in, err := instance.Load(state.InstanceFile(m.Lab, name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	p, err := state.LoadPackage(m.Lab.Paths, in.Package, in.Version)
	if err != nil {
		return err
	}
	if in.Title, err = checkTitle(title, p); err != nil {
		return err
	}
	return in.Save(state.InstanceFile(m.Lab, name))
}

// SetOff turns a service off for a while, or on again (SPEC.md §6.3.5),
// by (a username; empty from the command line), and applies the change. A service waiting for its data, held
// after a restore, waiting to be restored, or updating is refused: each
// has its own way back.
func (m *Manager) SetOff(ctx context.Context, name string, off bool, by string) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	if !instance.ValidName(name) {
		return ErrNotFound
	}
	if off && m.Updating(name) != nil {
		return usererr.New("It's updating: turn it off once the update has finished.")
	}
	done, err := m.begin(name, "It", "being turned "+map[bool]string{true: "off", false: "on"}[off])
	if err != nil {
		return err
	}
	load, err := m.setOff(name, off, by)
	done()
	if load {
		// Only its databases start: its app waits for their dumps.
		m.LoadDumps()
	}
	return err
}

// setOff is SetOff's change. load: its databases have to be loaded now.
func (m *Manager) setOff(name string, off bool, by string) (load bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := state.InstanceFile(m.Lab, name)
	in, err := instance.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	switch {
	case off && in.Off != nil, !off && in.Off == nil:
		return false, nil
	case off && in.AwaitingData:
		return false, usererr.New("It's waiting for its data: bring it in, or remove the service.")
	case off && (in.Held != nil || in.Waiting):
		return false, usererr.New("It's stopped until its restore is sorted out: see its page.")
	}
	title := cmp.Or(in.Title, name)
	if off {
		in.Off = &config.Pause{Since: time.Now(), By: by}
	} else {
		in.Off = nil
	}
	if err := in.Save(path); err != nil {
		return false, err
	}
	m.startApplyLocked(map[bool]string{true: "Turning " + title + " off", false: "Turning " + title + " on"}[off])
	return !off && in.DumpsPending != nil && m.LoadDumps != nil, nil
}

// ServicePackage is an installed service's package, with the service's
// own title if it has one (a second copy, SPEC.md §8.2).
func (m *Manager) ServicePackage(name string) (*pkgspec.Package, error) {
	p, _, err := m.installedService(name)
	return p, err
}

// ServiceTitle is an installed service's title ("" if it isn't one), for
// the email it sends through the lab's mail server (SPEC.md §6.13).
func (m *Manager) ServiceTitle(name string) string {
	p, _, err := m.installedService(name)
	if err != nil {
		return ""
	}
	return p.Title
}

// installedService loads an installed service (by its name, which is its
// package's for a first copy) and its package. The package's Title is
// the service's own, if it has one, for the messages that use it.
func (m *Manager) installedService(name string) (*pkgspec.Package, *instance.Instance, error) {
	if !instance.ValidName(name) {
		return nil, nil, ErrNotFound
	}
	in, err := instance.Load(state.InstanceFile(m.Lab, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	p, err := state.LoadPackage(m.Lab.Paths, in.Package, in.Version)
	if err != nil {
		return nil, nil, err
	}
	if in.Title != "" {
		named := *p
		named.Title = in.Title
		p = &named
	}
	return p, in, nil
}

// parseSetting converts a form value for a bool, string or int setting.
// A missing bool means false (an unticked checkbox).
func parseSetting(s pkgspec.Setting, raw string, given bool) (any, error) {
	title := cmp.Or(s.Title, s.Key)
	switch s.Type {
	case pkgspec.SettingBool:
		return given && (raw == "on" || raw == "true"), nil
	case pkgspec.SettingInt:
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return nil, usererr.New("%s must be a whole number.", title)
		}
		return n, nil
	}
	v := strings.TrimSpace(raw)
	if s.Required && v == "" {
		return nil, usererr.New("%s is required.", title)
	}
	if s.MinLength > 0 && len([]rune(v)) < s.MinLength {
		return nil, usererr.New("%s must be at least %d characters.", title, s.MinLength)
	}
	return v, nil
}

// SettingsRequest is what the service settings form collects.
type SettingsRequest struct {
	// Subdomain for the package's main route; empty keeps the current one.
	Subdomain string
	// Settings holds raw form values for the changeable settings.
	Settings map[string]string
}

// Changeable reports whether a setting can be changed after install from
// Roostack: not secrets, and not install-only settings (e.g. the first
// admin's details).
func Changeable(s pkgspec.Setting) bool {
	return s.Type != pkgspec.SettingSecret && !s.InstallOnly
}

// CurrentSettings returns an installed service's setting values (with
// package defaults filled in) and its main route's subdomain.
func (m *Manager) CurrentSettings(name string) (map[string]any, string, error) {
	p, in, err := m.installedService(name)
	if err != nil {
		return nil, "", err
	}
	values, routes := generate.Values(m.Lab, p, in)
	if MainRoute(p) == "" && len(p.Ports) > 0 {
		return values, cmp.Or(in.Subdomain, in.ID()), nil
	}
	return values, routes[MainRoute(p)].Subdomain, nil
}

// UpdateSettings changes an installed service's settings and web address,
// then applies the change (which restarts it).
func (m *Manager) UpdateSettings(ctx context.Context, name string, req SettingsRequest) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(services, func(s state.Service) bool { return s.Name() == name })
	if i < 0 {
		return ErrNotFound
	}
	p, in := services[i].Package, services[i].Instance
	if in.Settings == nil {
		in.Settings = map[string]any{}
	}
	for _, s := range p.Settings {
		if !Changeable(s) {
			continue
		}
		raw, given := req.Settings[s.Key]
		v, err := parseSetting(s, raw, given)
		if err != nil {
			return err
		}
		in.Settings[s.Key] = v
	}
	if sub := strings.ToLower(strings.TrimSpace(req.Subdomain)); sub != "" {
		if route := MainRoute(p); route != "" {
			if in.Routes == nil {
				in.Routes = map[string]instance.RouteOverride{}
			}
			o := in.Routes[route]
			o.Subdomain = sub
			in.Routes[route] = o
		} else if len(p.Ports) > 0 {
			in.Subdomain = sub
			if sub == in.ID() {
				in.Subdomain = ""
			}
		}
	}
	if err := in.Validate(p); err != nil {
		return usererr.New("%s", err)
	}
	if _, err := state.Desired(m.Lab, state.OnNode(services, in.Host)); err != nil {
		return clashError(err)
	}
	if err := in.Save(state.InstanceFile(m.Lab, name)); err != nil {
		return err
	}
	m.startApplyLocked("Changing " + name + "'s settings")
	return nil
}

// Remove takes a service out of desired state and applies the change. Its
// data stays on disk (SPEC.md: the reconciler never deletes data).
func (m *Manager) Remove(ctx context.Context, name string) error {
	if !instance.ValidName(name) {
		return ErrNotFound
	}
	title := name
	if p, _, err := m.installedService(name); err == nil {
		title = p.Title
	}
	done, err := m.begin(name, title, beingRemoved)
	if err != nil {
		return err
	}
	defer done()
	return m.remove(ctx, name)
}

// beingRemoved is what begin is told for removing a service.
const beingRemoved = "being removed"

// remove is Remove, for a service already taken (begin).
func (m *Manager) remove(ctx context.Context, name string) error {
	if err := m.paused(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err := os.Remove(state.InstanceFile(m.Lab, name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	m.startApplyLocked("Removing " + name)
	return nil
}

// DataDirs lists where a service keeps data, to tell the user what
// removing it leaves behind.
func (m *Manager) DataDirs(name string) []string {
	return m.Lab.Paths.ServiceDataDirs(name)
}

// leftData lists a service's data folders from before on a server (it was
// installed there and removed, which keeps its data; SPEC.md §8.1).
// None when there are none, or the server can't say: a server from before
// answers 404, and nothing is assumed then.
func (m *Manager) leftData(ctx context.Context, host, name string) []string {
	nl := node.Capability(m.node(host), node.Node.LeftData)
	if nl == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, memoryWait)
	defer cancel()
	dirs, err := nl.LeftDataDirs(ctx, name)
	if err != nil && !errors.Is(err, node.ErrNotFound) {
		m.Log.Warn("a service's data from before", "server", host, "service", name, "err", err)
	}
	if err != nil {
		return nil
	}
	return dirs
}

// setupLeftEmpty says the install request leaves every one of the
// package's install-only settings empty (and it has some): over data from
// before, that keeps what the app has rather than setting it up again.
func setupLeftEmpty(p *pkgspec.Package, req InstallRequest) bool {
	settings := InstallSettings(p)
	for _, s := range settings {
		v := req.Settings[s.Key]
		if s.Type == pkgspec.SettingSecret {
			v = req.Secrets[s.Key]
		}
		if strings.TrimSpace(v) != "" && !(s.Type == pkgspec.SettingBool && v != "on" && v != "true") {
			return false
		}
	}
	return len(settings) > 0
}

// Wait blocks until the updates a registry check started, the current
// apply, and the relay update it started have finished (for tests and
// tools). The registry's first: they may start an apply.
func (m *Manager) Wait() {
	m.registryWG.Wait()
	if w, ok := m.Node.(interface{ Wait() }); ok {
		w.Wait()
	}
	m.relayWG.Wait()
}

func (m *Manager) installed() (map[string]bool, error) {
	services, err := state.LoadServices(m.Lab)
	if err != nil {
		return nil, err
	}
	// By package: the catalog marks a package installed once any copy is.
	out := map[string]bool{}
	for _, s := range services {
		out[s.Package.Name] = true
	}
	return out, nil
}

// MainRoute is the route whose subdomain the install form lets the user
// choose: "web" if present, otherwise the first by name.
func MainRoute(p *pkgspec.Package) string {
	if _, ok := p.Routes["web"]; ok {
		return "web"
	}
	var names []string
	for n := range p.Routes {
		names = append(names, n)
	}
	slices.Sort(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// BaseSubdomain is a package's suggested address: its main route's, or
// for a package with ports and no web address, its name (the name its
// connections are at, generate.PortHost). "" for neither.
func BaseSubdomain(p *pkgspec.Package) string {
	if route := MainRoute(p); route != "" {
		return p.Routes[route].Subdomain
	}
	if len(p.Ports) > 0 {
		return p.Name
	}
	return ""
}

// HasAddress says whether a package's services have an address to
// choose: a web address, or a name for their ports.
func HasAddress(p *pkgspec.Package) bool { return BaseSubdomain(p) != "" }

// NewServiceNames are what a new service from p is called until someone
// changes them: its title and main address are the package's, or for
// another copy of one that's installed, "(2)" and "-2" are added, and
// suffix "2" to its name (SPEC.md §8.2).
func NewServiceNames(p *pkgspec.Package, another bool) (subdomain, title, suffix string) {
	subdomain = BaseSubdomain(p)
	if another {
		return subdomain + "-2", p.Title + " (2)", "2"
	}
	return subdomain, p.Title, ""
}
