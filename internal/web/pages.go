package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/attention"
	"roostack.cloud/roostack/internal/auth"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/store"
)

// nav is the sidebar (docs/DESIGN.md "Layout"), shown to logged-in users.
type nav struct {
	Active   string
	Username string
	// Role is the person's role (auth.RoleOwner...), under their name.
	Role    string
	Backups bool
	// Monitoring: this server runs monitoring (the controller), shown to
	// those who see Backups (SPEC.md §6.15).
	Monitoring bool
	Settings   bool
	// SettingsAreas are Settings' pages, listed under Settings in the
	// sidebar while you're in Settings (for those who can change
	// settings). Area is the current one, if the page is one.
	SettingsAreas []settingsArea
	Area          string
	// Services lists the services under Services while you're there
	// (their pages, each with its logo or drawn icon; the current one
	// marked).
	Services []navLink
	// InService: the page is one service's (Services isn't the page itself);
	// Adding: it's adding one (the catalog, installing).
	InService, Adding bool
	// ServerIssues counts servers needing attention, shown beside Servers:
	// a change that didn't finish or not answering (the controller knows),
	// or what Home last found (Server.serverIssues).
	ServerIssues int
	// Landing is a main area's own page (Services, Settings...), whose
	// breadcrumbs are just its title.
	Landing bool
	// Theme is the user's mode (auto, light, dark); NextTheme is what the
	// toggle switches to.
	Theme, NextTheme string
	// Palette is the user's colour theme and Accent its accent colour, ""
	// for the theme's default (themes.go).
	Palette, Accent string
	// OOB marks a theme toggle sent to replace the page's (htmx).
	OOB bool
}

// navFor picks the links a role can use and marks the current section.
func navFor(u *store.User, page string) nav {
	active := navTab(page)
	next := map[string]string{"auto": "light", "light": "dark", "dark": "auto"}[u.Theme]
	if next == "" {
		u.Theme, next = "auto", "light"
	}
	landing := slices.Contains([]string{"home", "services", "backups", "settings", "settings-servers", "account-appearance", "monitoring"}, page)
	adding := page == "catalog" || page == "install" || page == "local-add" || page == "local-editor"
	return nav{Active: active, Landing: landing, Adding: adding, Username: u.Username, Role: u.Role, Theme: u.Theme, NextTheme: next, Palette: userPalette(u), Accent: userAccent(u),
		Backups: auth.Can(u.Role, auth.ManageServices), Settings: auth.Can(u.Role, auth.ManageHost)}
}

// navLink is a link in the sidebar: Logo is its image's address, if it
// has one, and Icon its drawn icon otherwise (icons.go).
type navLink struct {
	Href, Title string
	Logo, Icon  string
	Current     bool
}

// crumb is a link in the page header's breadcrumbs.
type crumb struct{ Href, Title string }

// Section is the main area a page belongs to (nav.Active), for the
// breadcrumbs: where the first crumb leads. Home has none.
func (n nav) Section() *crumb {
	switch n.Active {
	case "services":
		return &crumb{"/services", "Services"}
	case "backups":
		return &crumb{"/backups", "Backups"}
	case "servers":
		return &crumb{"/servers", "Servers"}
	case "monitoring":
		return &crumb{"/monitoring", "Monitoring"}
	case "settings":
		return &crumb{"/settings", "Settings"}
	case "account":
		return &crumb{"/appearance", "Appearance"}
	}
	return nil
}

// navTab is the sidebar's main area a page belongs to: by name for the few that
// don't follow a pattern, then by prefix, so new pages get it right
// (TestNavTabs checks every template).
func navTab(page string) string {
	if tab, ok := map[string]string{
		"home": "home", "pause": "home", "pause-close": "home", "catalog": "services", "existing": "services", "home-assistant": "services", "machine": "services", "local-add": "services", "local-editor": "services", "install": "services", "remove": "services", "move": "services", "visitors": "services",
		"import": "services", "import-folders": "services",
		"restore": "backups", "recovery-key": "settings", "users": "settings", "dns-takeover": "settings",
		"twofactor": "settings", "account-appearance": "account",
		"cloud-open": "settings", "cloud-linked": "settings",
		// Servers is a main area (docs/DESIGN.md "Layout"), though its pages
		// are still under /settings.
		"settings-servers": "servers", "settings-server-gone": "servers", "settings-server-unreachable": "servers", "settings-cleanup": "servers",
		"handover": "servers", "handover-moving": "servers", "replace-add": "servers", "replace-plan": "servers", "replace-progress": "servers",
		"setup-restore": "", "setup-joined": "", // first run, before anyone is logged in
		"error": "", // any page's error (errors.go)
	}[page]; ok {
		return tab
	}
	for _, p := range []struct{ prefix, tab string }{
		{"settings", "settings"}, {"setup-", "settings"}, {"service", "services"}, {"backups", "backups"}, {"monitoring", "monitoring"},
		{"photos", "services"},
	} {
		if strings.HasPrefix(page, p.prefix) {
			return p.tab
		}
	}
	return ""
}

// shownTier is a package's tier as the service registry's index has it now
// (SPEC.md §8.3.4), or "" when it doesn't list the package.
func (s *Server) shownTier(pkg string) string {
	if s.Registry == nil {
		return ""
	}
	listing, err := s.Registry.Listing()
	if err != nil {
		s.Log.Warn("reading the service registry's index", "err", err)
		return ""
	}
	if l, ok := listing[pkg]; ok && l.Package != nil {
		return l.ShownTier()
	}
	return ""
}

// withTiers sets each service's Tier from the service registry's index
// (SPEC.md §8.3.4): the registry's say now, so a package that becomes
// Official shows as Official. The Owner's own packages have none.
func (s *Server) withTiers(services []ServiceView) {
	if s.Registry == nil {
		return
	}
	listing, err := s.Registry.Listing()
	if err != nil {
		s.Log.Warn("reading the service registry's index", "err", err)
		return
	}
	for i := range services {
		if l, ok := listing[services[i].Package]; ok && !services[i].Local && l.Package != nil {
			services[i].Tier = l.ShownTier()
		}
	}
}

// withIcons sets each service's logo from its package (if it has one and
// the person may fetch it: the logo's address is for those who manage
// services) and the drawn icon of its first category otherwise.
func (s *Server) withIcons(services []ServiceView, logos bool) {
	items := map[string]manager.CatalogItem{}
	if len(services) > 0 {
		if catalog, err := s.Manager.Catalog(); err == nil {
			for _, it := range catalog {
				items[it.Name] = it
			}
		}
	}
	for i := range services {
		it := items[services[i].Package]
		services[i].DrawnIcon = categoryIcon(it.Categories)
		if services[i].Existing {
			services[i].DrawnIcon = "server"
		}
		if services[i].Package == pkgspec.HomeAssistantName {
			services[i].DrawnIcon = "home"
		}
		if logos && it.Icon {
			services[i].IconURL = "/install/" + it.Name + "/icon.png"
		}
	}
}

// pageData collects what most pages show, for the current user. The
// lab's services aren't among them: listing them asks every server, so a
// page that shows them adds them (withServices), and the sidebar fetches
// them for its list under Services (render).
func (s *Server) pageData(r *http.Request) map[string]any {
	u := currentUser(r)
	return map[string]any{
		"User":          u,
		pageServicesKey: s.sidebarServices(r),
		"CanManage":     auth.Can(u.Role, auth.ManageServices),
		"IsOwner":       auth.Can(u.Role, auth.ManageHost),
		"Internet":      s.onInternet(),
		"Apply":         s.applyStatus(),
		"Server":        s.serverRefOf(r),
		"Replacing":     s.replacingBanner(r),
	}
}

// sidebarServices fetches the lab's services for the sidebar's list
// under Services, only if the page renders it. A page under Services
// that builds its data without pageData adds it, or the sidebar lists no
// services there.
func (s *Server) sidebarServices(r *http.Request) *pageServices {
	return &pageServices{fetch: func() ([]ServiceView, error) { return s.servicesFor(r) }}
}

// pageServicesKey is where pageData keeps the lab's services for a page,
// until they're asked for.
const pageServicesKey = "pageServices"

// pageServices are the lab's services for one page, fetched the first
// time they're asked for.
type pageServices struct {
	once  sync.Once
	fetch func() ([]ServiceView, error)
	list  []ServiceView
	err   error
}

func (p *pageServices) get() ([]ServiceView, error) {
	p.once.Do(func() { p.list, p.err = p.fetch() })
	return p.list, p.err
}

// pageDataWithServices is pageData with the lab's services (as
// Services), for a page that shows them; on an error it has sent the
// error page.
func (s *Server) pageDataWithServices(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	data := s.pageData(r)
	done := timed(r.Context(), "services")
	_, err := withServices(data)
	done()
	if err != nil {
		s.serverError(w, err)
		return nil, false
	}
	return data, true
}

// withServices adds the lab's services to a page's data (as Services), for
// a page that shows them, and returns them.
func withServices(data map[string]any) ([]ServiceView, error) {
	p, ok := data[pageServicesKey].(*pageServices)
	if !ok {
		return nil, errors.New("page data without its services")
	}
	services, err := p.get()
	if err != nil {
		return nil, err
	}
	data["Services"] = services
	return services, nil
}

// servicesFor are the lab's services the person r comes from can use,
// with their registry tiers and icons.
func (s *Server) servicesFor(r *http.Request) ([]ServiceView, error) {
	u := currentUser(r)
	services, err := s.Services(r.Context())
	if err != nil {
		return nil, err
	}
	s.withTiers(services)
	s.withIcons(services, auth.Can(u.Role, auth.ManageServices))
	s.withStart(services)
	s.withExisting(r.Context(), services)
	return s.usableBy(r.Context(), u, services), nil
}

// withStart fills in where each service's Open links go, for an app that
// starts signing in through the lab (SPEC.md §5.2, "Signing in from the
// sign-in page"): a click then signs someone in rather than showing the
// app's own sign-in page.
func (s *Server) withStart(services []ServiceView) {
	if s.SSO == nil {
		return
	}
	start := map[string]string{}
	for _, c := range s.SSO.SSOClients() {
		if c.StartURL != "" {
			start[c.ID] = c.StartURL
		}
	}
	for i := range services {
		services[i].Start = start[services[i].Name]
	}
}

// serviceByName is the lab's service called name, as the dashboard lists
// it, and whether there is one.
func (s *Server) serviceByName(ctx context.Context, name string) (ServiceView, bool, error) {
	services, err := s.Services(ctx)
	if err != nil {
		return ServiceView{}, false, err
	}
	for _, svc := range services {
		if svc.Name == name {
			one := []ServiceView{svc}
			s.withStart(one)
			return one[0], true, nil
		}
	}
	return ServiceView{}, false, nil
}

// homePage sends Home's frame at once, and its live part loads straight
// after (homePartial, as it refreshes every ten seconds): asking every
// server how it is takes a while on a busy server, and the page shouldn't
// sit blank meanwhile (the maintainer's lab, 2026-11-18).
func (s *Server) homePage(w http.ResponseWriter, r *http.Request) {
	data := s.pageData(r)
	data["Loading"] = true
	data["Greeting"] = greeting(time.Now())
	// What an apply is doing (downloading, building), or why it failed
	// lately: nothing should look like magic.
	if a := s.activityFor(r, activity.Apply); a != nil && a.Recent(24*time.Hour) && (a.Running() || a.Err != "") {
		data["ApplyActivity"] = a
	}
	s.render(w, "home", data)
}

func (s *Server) homePartial(w http.ResponseWriter, r *http.Request) {
	data, ok := s.pageDataWithServices(w, r)
	if !ok {
		return
	}
	s.homeData(r, data)
	s.renderLive(w, r, "home", "home-live", data)
}

// homeData adds what Home shows besides the services: what needs
// attention, and for those who manage services, the servers and the
// figures across the top (docs/DESIGN.md "Layout").
func (s *Server) homeData(r *http.Request, data map[string]any) {
	done := timed(r.Context(), "attention")
	data["Attention"] = s.AttentionLab().For(r.Context(), currentUser(r))
	done()
	// Members see a link to migrate their photos into each Immich they may
	// (SPEC.md §8.5).
	if u := currentUser(r); !isAdmin(u) {
		m := map[string]bool{}
		for _, ps := range s.migratable(r.Context(), u) {
			m[ps.Name] = true
		}
		data["Migratable"] = m
	}
	if data["CanManage"] == true {
		s.pauseData(data)
		done := timed(r.Context(), "servers")
		servers := s.serverViews(r)
		done()
		data["Servers"] = servers
		f := homeFiguresOf(data["Services"].([]ServiceView), servers)
		nodes := s.serverNodes()
		// Their memory and CPU while their disks are asked for.
		var usage map[string]serverUsage
		var wg sync.WaitGroup
		wg.Go(func() {
			defer timed(r.Context(), "memory and CPU")()
			usage = s.serverUsages(r, nodes)
		})
		doneDisks := timed(r.Context(), "disks")
		disks := s.homeDisks(r, nodes)
		doneDisks()
		wg.Wait()
		f.addDisks(disks)
		f.addUsage(usage)
		// A server with a disk running low needs attention too.
		low := map[string]bool{}
		for _, sd := range disks {
			if sd != nil && sd.Summary().Level != "" {
				low[sd.ServerID] = true
			}
		}
		f.ServerIssues = 0
		for _, v := range servers {
			if !v.Reachable || v.Status.LastErr != nil || v.RestartNeeded || v.UpdatesFailed || low[v.ID] {
				f.ServerIssues++
			}
		}
		s.issues.mu.Lock()
		s.issues.n, s.issues.at = f.ServerIssues, time.Now()
		s.issues.mu.Unlock()
		data["Figures"] = f
		// Each server's disks together, for its row in the table.
		perServer := map[string]diskSummary{}
		for _, sd := range disks {
			if sd != nil {
				perServer[sd.ServerID] = sd.Summary()
			}
		}
		data["ServerDisks"] = perServer
		// What Roostack did lately on the servers, for the Owner (as
		// History shows it; what people did stays there).
		if data["IsOwner"] == true {
			done := timed(r.Context(), "history")
			entries, _ := s.historyEntries(r, nodes, "", time.Time{})
			done()
			var recent []historyEntry
			for _, e := range entries {
				if e.Kind != "people" && len(recent) < 5 {
					recent = append(recent, e)
				}
			}
			data["Recent"] = recent
		}
	}
	data["Greeting"] = greeting(time.Now())
}

// serverIssuesFresh is how long Home's count of servers needing attention
// shows in the sidebar.
const serverIssuesFresh = 10 * time.Minute

// serverIssues is how many servers needed attention when Home last asked
// them all (a restart due, an OS update or change that didn't finish, a
// disk running low, not answering), for the sidebar's count beside
// Servers without asking each server on every page.
type serverIssues struct {
	mu sync.Mutex
	n  int
	at time.Time
}

// diskSummary is a server's disks together: used of total, and the
// worst level among them.
type diskSummary struct {
	Used, Total int64
	Percent     int
	Level       string
}

// Summary is a server's disks together, for a row in a table.
func (sd *serverDisks) Summary() diskSummary {
	var sum diskSummary
	for _, d := range sd.Disks {
		sum.Total += d.Total
		sum.Used += d.Used
		if d.Level != "" {
			sum.Level = d.Level
		}
	}
	sum.Percent = percentOf(sum.Used, sum.Total)
	return sum
}

// greeting says hello for the time of day (the server's, like every
// time Roostack shows).
func greeting(t time.Time) string {
	switch h := t.Hour(); {
	case h >= 5 && h < 12:
		return "Good morning."
	case h >= 12 && h < 18:
		return "Good afternoon."
	}
	return "Good evening."
}

// homeDisks asks every server for its disks at once (nil for one that
// doesn't answer in time).
func (s *Server) homeDisks(r *http.Request, nodes []serverNode) []*serverDisks {
	out := make([]*serverDisks, len(nodes))
	var wg sync.WaitGroup
	for i, mn := range nodes {
		wg.Go(func() { out[i] = s.serverSpaces(r.Context(), mn.view, mn.node) })
	}
	wg.Wait()
	return out
}

// usageWait is how long Home waits for a server's memory and CPU: a
// server that doesn't answer shouldn't hold the page up, which refreshes
// itself every ten seconds anyway.
const usageWait = 3 * time.Second

// serverUsage is a server's memory and CPU, as Home adds them up and
// Servers shows them (docs/DESIGN.md "Layout").
type serverUsage struct {
	MemUsed, MemTotal int64
	MemPercent        int
	// MemSwapped is program memory moved out to swap, on disk: with
	// MemUsed, what programs hold, which can be more than the server has
	// (node.MemoryInfo.Swapped).
	MemSwapped    int64
	CPUs, CPUBusy int
}

// usageHigh is the share of memory or CPU in use that Home colours as a
// warning. Neither is a problem in itself (a busy server is working), so
// it never needs attention; it's there for whoever wonders why a service
// is slow.
const usageHigh = 90

// MemLevel and CPULevel are the meters' levels: "warning" from usageHigh,
// or for memory, programs holding more than the server has.
func (u serverUsage) MemLevel() string {
	return memLevel(u.MemPercent, u.MemUsed+u.MemSwapped, u.MemTotal)
}
func (u serverUsage) CPULevel() string { return usageLevel(u.CPUBusy) }

// MemOver says programs hold more memory than the server has, the rest
// in swap, where they wait for it when they next use it.
func (u serverUsage) MemOver() bool { return u.MemUsed+u.MemSwapped > u.MemTotal }

// MemShown says whether swap is worth showing beside memory: more than
// a little in it.
func (u serverUsage) MemShown() bool { return u.MemSwapped >= swapShown }

// MemBar is the memory meter's two parts, as percents of the larger of
// the server's memory and what programs hold: in memory, then in swap.
func (u serverUsage) MemBar() [2]int { return memBar(u.MemUsed, u.MemSwapped, u.MemTotal) }

// swapShown is how much swap the pages mention: less is noise.
const swapShown = 64 << 20

func memLevel(percent int, held, total int64) string {
	if held > total {
		return attention.Warning
	}
	return usageLevel(percent)
}

func memBar(used, swapped, total int64) [2]int {
	scale := max(total, used+swapped)
	if scale <= 0 {
		return [2]int{}
	}
	return [2]int{percentOf(used, scale), percentOf(swapped, scale)}
}

func usageLevel(percent int) string {
	if percent >= usageHigh {
		return attention.Warning
	}
	return ""
}

// serverUsages asks every server for its memory and CPU at once, by
// server ID; a server that can't say or doesn't answer in usageWait is
// left out.
func (s *Server) serverUsages(r *http.Request, nodes []serverNode) map[string]serverUsage {
	ctx, cancel := context.WithTimeout(r.Context(), usageWait)
	defer cancel()
	got := make([]*serverUsage, len(nodes))
	var wg sync.WaitGroup
	for i, mn := range nodes {
		m := mn.node.Memory()
		if m == nil {
			continue
		}
		wg.Go(func() {
			u, err := m.Usage(ctx)
			if err != nil {
				s.Log.Debug("server usage", "server", mn.view.Name, "err", err)
				return
			}
			used := max(0, u.Memory.Total-u.Memory.Available)
			got[i] = &serverUsage{MemUsed: used, MemTotal: u.Memory.Total, MemPercent: percentOf(used, u.Memory.Total), MemSwapped: u.Memory.Swapped,
				CPUs: u.CPUs, CPUBusy: u.CPUBusy}
		})
	}
	wg.Wait()
	out := map[string]serverUsage{}
	for i, u := range got {
		if u != nil {
			out[nodes[i].view.ID] = *u
		}
	}
	return out
}

// addUsage adds the lab's memory and CPU to the figures: every server
// that answered, memory added up and CPU weighted by each server's
// processors.
func (f *homeFigures) addUsage(servers map[string]serverUsage) {
	var busy int
	for _, u := range servers {
		f.MemUsed += u.MemUsed
		f.MemTotal += u.MemTotal
		f.MemSwapped += u.MemSwapped
		f.CPUs += u.CPUs
		busy += u.CPUBusy * u.CPUs
		f.UsageServers++
	}
	f.MemPercent = percentOf(f.MemUsed, f.MemTotal)
	if f.CPUs > 0 {
		f.CPUBusy = busy / f.CPUs
	}
}

// addDisks adds the lab's disk space to the figures: every disk of every
// server that answered, and the first one running low.
func (f *homeFigures) addDisks(servers []*serverDisks) {
	for _, sd := range servers {
		if sd == nil {
			continue
		}
		for _, d := range sd.Disks {
			f.Disks++
			f.DiskTotal += d.Total
			f.DiskUsed += d.Used
			if d.Level != "" && f.DiskWarning == "" {
				f.DiskWarning = d.Warning
			}
		}
	}
}

// homeFigures are Home's figures strip: how many services run, how many
// servers answer, and the oldest of the servers' last backups (so "last
// backup" is true of every server that has one).
type homeFigures struct {
	Services, Running, Busy, Problems int
	// Off counts services someone turned off.
	Off int
	// ServerIssues counts servers needing attention: one that didn't
	// answer, a change or OS update that didn't finish, a restart due, a
	// disk running low.
	Servers, Online, ServerIssues int
	LastBackup                    time.Time
	// NotBackedUp counts servers with no backup yet; BackupUnknown, those
	// that can't be reached to ask.
	NotBackedUp, BackupUnknown int
	// Disks, DiskTotal and DiskUsed are every server's disks together;
	// DiskWarning says the first one running low.
	Disks               int
	DiskTotal, DiskUsed int64
	DiskWarning         string
	// UsageServers is how many servers said how busy they are; MemUsed
	// and MemTotal, their memory together; CPUs and CPUBusy, their
	// processors together.
	UsageServers      int
	MemUsed, MemTotal int64
	MemPercent        int
	// MemSwapped is their program memory in swap, on disk.
	MemSwapped    int64
	CPUs, CPUBusy int
}

// MemFree is the memory the servers that answered have free.
func (f homeFigures) MemFree() int64 { return max(0, f.MemTotal-f.MemUsed) }

// MemLevel and CPULevel are the lab's figures' levels, as a server's.
func (f homeFigures) MemLevel() string {
	return memLevel(f.MemPercent, f.MemUsed+f.MemSwapped, f.MemTotal)
}

// MemOver and MemShown are as a server's (serverUsage).
func (f homeFigures) MemOver() bool    { return f.MemUsed+f.MemSwapped > f.MemTotal }
func (f homeFigures) MemShown() bool   { return f.MemSwapped >= swapShown }
func (f homeFigures) CPULevel() string { return usageLevel(f.CPUBusy) }

func homeFiguresOf(services []ServiceView, servers []serverView) homeFigures {
	f := homeFigures{Services: len(services), Servers: len(servers)}
	for _, sv := range services {
		switch sv.Status {
		case "running", StatusAnswering, StatusNotChecked:
			f.Running++
		case "installing", "updating", "starting":
			f.Busy++
		case StatusOff:
			f.Off++ // someone chose it: not a problem
		default:
			f.Problems++
		}
	}
	for _, v := range servers {
		if v.Reachable {
			f.Online++
		}
		if !v.Reachable || v.Status.LastErr != nil || v.RestartNeeded || v.UpdatesFailed {
			f.ServerIssues++
		}
		switch {
		case !v.Reachable:
			f.BackupUnknown++
		case v.LastBackup.IsZero():
			f.NotBackedUp++
		case f.LastBackup.IsZero() || v.LastBackup.Before(f.LastBackup):
			f.LastBackup = v.LastBackup
		}
	}
	return f
}

func (s *Server) servicesPage(w http.ResponseWriter, r *http.Request) {
	data, ok := s.pageDataWithServices(w, r)
	if !ok {
		return
	}
	if a := s.activityFor(r, activity.Apply); a != nil {
		data["ApplyActivity"] = a
	}
	// Caddy's image build, while it runs or if it failed: new services
	// wait for it, and it takes minutes the first time.
	if a := s.activityFor(r, activity.Build); a != nil && (a.Running() || a.Err != "") {
		data["BuildActivity"] = a
	}
	s.addBuiltIns(r, data)
	s.pauseData(data)
	addUpdateTitles(data)
	// Visitors through the relay, for those who manage services.
	data["Relayed"] = s.Manager.RelayOn() && auth.Can(currentUser(r).Role, auth.ManageServices)
	s.addRemoved(r, data)
	s.render(w, "services", data)
}

func (s *Server) servicesPartial(w http.ResponseWriter, r *http.Request) {
	data, ok := s.pageDataWithServices(w, r)
	if !ok {
		return
	}
	s.addBuiltIns(r, data)
	s.pauseData(data)
	addUpdateTitles(data)
	s.renderLive(w, r, "services", "services-live", data)
}

// addUpdateTitles adds the services with an update (UpdateTitles), for
// the services list's link to the Updates page (SPEC.md §7.1). One
// that's turned off can't update until it's on, so it isn't counted.
func addUpdateTitles(data map[string]any) {
	services, _ := data["Services"].([]ServiceView)
	var titles []string
	for _, sv := range services {
		if sv.Update != "" && sv.Status != StatusOff {
			titles = append(titles, sv.Title)
		}
	}
	data["UpdateTitles"] = titles
}

// addBuiltIns adds Roostack's own parts on every server (?builtin=1): its
// proxy, backup stores, the roostack service and agent, network links.
func (s *Server) addBuiltIns(r *http.Request, data map[string]any) {
	show := r.URL.Query().Get("builtin") == "1"
	data["ShowBuiltIn"] = show
	if show && data["CanManage"] == true {
		data["BuiltIns"] = s.Manager.AllBuiltIns(r.Context())
	}
}

func (s *Server) backupsPage(w http.ResponseWriter, r *http.Request) {
	data := s.pageData(r)
	s.renderBackups(w, r, data)
}

// renderBackups shows the Backups page; data may carry an error. The
// status, latest run and plan are the chosen server's (the switcher);
// restoring, storage at other labs and the recovery key are the whole
// lab's, the same whichever server is chosen.
func (s *Server) renderBackups(w http.ResponseWriter, r *http.Request, data map[string]any) {
	m := s.serverRefOf(r)
	data["Backup"] = s.backupView(r)
	if auth.Can(currentUser(r).Role, auth.ManageHost) {
		data["Switcher"] = s.serverTabs(r, "backups")
	}
	if m.This {
		data["BackupRepo"] = s.BackupRepo
	}
	owner := auth.Can(currentUser(r).Role, auth.ManageHost)
	data["CanRestore"] = owner && s.labHasBackups(r)
	// The recovery key is the lab's, kept by the controller (which serves
	// this page).
	data["RecoveryKey"] = owner && s.hasRecoveryKey()
	if data["RecoveryKey"] == true {
		if k, err := s.Keys.KeyChangeStatus(); err == nil {
			data["KeyChange"] = k
		}
	}
	if a := s.activityFor(r, activity.Backup); a != nil {
		data["BackupActivity"] = a
	}
	// Every service in the lab can be restored, from any backup of it
	// (SPEC.md §10.10), listed by the server it runs on.
	all, err := withServices(data)
	if err != nil {
		s.serverError(w, err)
		return
	}
	// An existing service has no backups to restore (SPEC.md §8.6).
	data["RestoreGroups"] = s.servicesByServer(slices.DeleteFunc(slices.Clone(all), func(sv ServiceView) bool { return sv.Existing }))
	// Where backups go: the plan (SPEC.md §6.9).
	if auth.Can(currentUser(r).Role, auth.ManageHost) {
		// Storage at other labs is the whole lab's, shown on every server's page.
		remotes := s.remoteViews(r)
		data["Remotes"] = remotes
		if p := s.backupPlan(r, m, false); p != nil {
			p.Error, _ = data["Error"].(string)
			p.addLabUsage(remotes)
			data["Plan"] = p
		}
	}
	if data["Error"] != nil {
		w.WriteHeader(http.StatusBadRequest)
	}
	s.render(w, "backups", data)
}

// serviceGroup is the services on one server, or those waiting to be
// restored (their server is gone).
type serviceGroup struct {
	Server   string
	Waiting  bool
	Services []ServiceView
}

// servicesByServer groups services by the server they run on, in the
// lab's order of servers (one unnamed group with a single server).
func (s *Server) servicesByServer(services []ServiceView) []serviceGroup {
	var order []string
	if ms, err := s.Manager.Servers(); err == nil && len(ms) > 1 {
		for _, m := range ms {
			order = append(order, m.Name)
		}
	}
	this := ""
	if s.Node != nil && len(order) > 0 {
		this = s.Node.Identity().Name
	}
	var groups []serviceGroup
	add := func(name string, sv ServiceView) {
		for i := range groups {
			if groups[i].Server == name {
				groups[i].Services = append(groups[i].Services, sv)
				return
			}
		}
		groups = append(groups, serviceGroup{Server: name, Services: []ServiceView{sv}})
	}
	var waiting []ServiceView
	for _, sv := range services {
		if sv.Status == StatusWaiting {
			waiting = append(waiting, sv)
			continue
		}
		name := ""
		if len(order) > 0 {
			name = cmp.Or(sv.Server, this)
		}
		add(name, sv)
	}
	slices.SortStableFunc(groups, func(a, b serviceGroup) int {
		return cmp.Compare(slices.Index(order, a.Server), slices.Index(order, b.Server))
	})
	if len(waiting) > 0 {
		// First: they're what needs doing.
		groups = slices.Insert(groups, 0, serviceGroup{Waiting: true, Services: waiting})
	}
	return groups
}

// labHasBackups reports whether any server in the lab has backups set
// up, so there's something to restore from.
func (s *Server) labHasBackups(r *http.Request) bool {
	if s.restores(r) != nil || (s.Node != nil && s.Node.Restores() != nil) {
		return true
	}
	servers, err := s.Manager.Servers()
	if err != nil {
		return false
	}
	for _, m := range servers {
		if _, _, ok := s.Manager.BackupTargetOf(r.Context(), m.ID); ok {
			return true
		}
	}
	return false
}

func (s *Server) backupsPartial(w http.ResponseWriter, r *http.Request) {
	data := s.pageData(r)
	data["Backup"] = s.backupView(r)
	s.renderLive(w, r, "backups", "backup-card", data)
}

func (s *Server) domainDone(r *http.Request) bool {
	p, err := s.Setup.Progress(r.Context())
	return err == nil && p.DomainDone
}

// dnsView is the Owner's "home network access" card.
func (s *Server) dnsView(r *http.Request) any {
	if s.DNS == nil || !auth.Can(currentUser(r).Role, auth.ManageHost) {
		return nil
	}
	st := s.DNS.Status()
	return &st
}

// appearanceSubmit saves the user's colour theme and light/dark mode.
func (s *Server) appearanceSubmit(w http.ResponseWriter, r *http.Request) {
	palette, mode := r.FormValue("palette"), r.FormValue("mode")
	if !validPalette(palette) || !slices.Contains(store.Themes, mode) {
		http.Error(w, "Unknown theme.", http.StatusBadRequest)
		return
	}
	// Each theme with accents has its own set of radio buttons.
	accent := r.FormValue("accent-" + palette)
	if !validAccent(palette, accent) {
		http.Error(w, "Unknown accent colour.", http.StatusBadRequest)
		return
	}
	u := currentUser(r)
	if err := s.Store.SetPalette(r.Context(), u.ID, palette); err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.Store.SetTheme(r.Context(), u.ID, mode); err != nil {
		s.serverError(w, err)
		return
	}
	if err := s.Store.SetAccent(r.Context(), u.ID, accent); err != nil {
		s.serverError(w, err)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		// Saved in the background; the page already shows it. Send back the
		// top bar's toggle so it matches.
		u.Theme, u.Palette = mode, palette
		n := navFor(u, "account-appearance")
		s.renderPart(w, "account-appearance", "theme-toggle", map[string]any{"OOB": true, "NextTheme": n.NextTheme, "Theme": n.Theme})
		return
	}
	http.Redirect(w, r, "/appearance", http.StatusSeeOther)
}

// themeSubmit saves the user's theme and returns to the page they were
// on (same origin only: Referrer-Policy is same-origin).
func (s *Server) themeSubmit(w http.ResponseWriter, r *http.Request) {
	theme := r.FormValue("theme")
	if !slices.Contains(store.Themes, theme) {
		http.Error(w, "Unknown theme.", http.StatusBadRequest)
		return
	}
	if err := s.Store.SetTheme(r.Context(), currentUser(r).ID, theme); err != nil {
		s.serverError(w, err)
		return
	}
	back := "/"
	if ref, err := url.Parse(r.Referer()); err == nil && ref.Host == r.Host && strings.HasPrefix(ref.Path, "/") {
		back = ref.Path
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) applyStatus() *manager.ApplyStatus {
	st := s.Manager.Status()
	return &st
}
