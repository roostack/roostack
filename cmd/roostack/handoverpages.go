package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/web"
	"roostack.cloud/roostack/internal/words"
)

// handoverPages runs hand-overs from Roostack's pages (web.HandoverRunner):
// the same as `roostack controller hand-over`, with Roostack holding its
// changes rather than stopped, and its pages following it.
type handoverPages struct {
	c *controller

	mu   sync.Mutex
	prog web.HandoverProgress
}

// HandoverCheck works out the getting-ready page.
func (h *handoverPages) HandoverCheck(ctx context.Context, server string, a web.HandoverAnswers) (web.HandoverCheck, error) {
	return h.check(ctx, server, a, false)
}

// check works out a hand-over's facts; leaving is set when this server is
// being replaced, so its own backups needn't carry on (handoverRequest).
func (h *handoverPages) check(ctx context.Context, server string, a web.HandoverAnswers, leaving bool) (web.HandoverCheck, error) {
	c := h.c
	lab, err := config.Load(c.labPath)
	if err != nil {
		return web.HandoverCheck{}, err
	}
	m, _, err := labnet.LoadMembership(lab.Paths.StateDir)
	if err != nil {
		return web.HandoverCheck{}, err
	}
	servers, err := c.mgr.Servers()
	if err != nil {
		return web.HandoverCheck{}, err
	}
	var next *manager.Server
	for i := range servers {
		if servers[i].ID == server && !servers[i].Controller {
			next = &servers[i]
		}
	}
	if next == nil {
		return web.HandoverCheck{}, usererr.New("That isn't one of the lab's other servers.")
	}
	peers, _ := c.hub.Peers(ctx)
	here := cmp.Or(lab.Network, config.NetworkHome)
	check := web.HandoverCheck{To: next.ID, ToName: next.Name, From: c.id.Name, Epoch: m.Epoch, NextEpoch: m.Epoch + 1, Here: here}
	add := func(ok bool, text string) {
		check.Checks = append(check.Checks, web.HandoverCheckItem{OK: ok, Text: text})
	}

	// Where the new controller is: as the Owner said, else as its
	// location setting says, else from where it connects.
	if a.Network != config.NetworkHome && a.Network != config.NetworkInternet {
		loc, _ := c.st.Setting(ctx, manager.LocationKey+next.ID)
		switch {
		case loc == manager.LocationHome:
			a.Network = config.NetworkHome
		case loc == manager.LocationAway && here == config.NetworkHome:
			a.Network = config.NetworkInternet
		case loc == "" && isPublic(peers[next.ID].Seen) && here == config.NetworkHome:
			a.Network = config.NetworkInternet
		default:
			a.Network = here
		}
	}
	check.Crossing = a.Network != here

	// Every server can be reached and runs this release.
	var unreached, behind []string
	for _, s := range servers {
		if s.This {
			continue
		}
		if !s.Reachable {
			unreached = append(unreached, s.Name)
		} else if v := c.mgr.ServerRelease(s.ID); v != "" && v != version {
			behind = append(behind, s.Name+" ("+v+")")
		}
	}
	if len(unreached) == 0 {
		add(true, fmt.Sprintf("%s and every other server can be reached (%d)", next.Name, len(servers)-1))
	} else {
		add(false, fmt.Sprintf("Roostack can't reach %s right now: every server has to be reached for the hand-over", firstHosts(unreached)))
	}
	if len(behind) == 0 {
		add(true, "Every server runs Roostack "+version)
	} else {
		add(false, fmt.Sprintf("Every server needs Roostack %s, as this one has, and %s doesn't yet: update it first", version, firstHosts(behind)))
	}
	// Nothing running that the copy would cut short.
	if coord := c.restarts.coord.Load(); coord != nil {
		if r := coord.Status().Running; r != nil {
			add(false, fmt.Sprintf("Roostack is running a job here (%s): try again once it has finished", r.Name))
		}
	}
	if working := c.mgr.Working(); working != "" {
		add(false, working+": try again once that's done")
	}
	// This server's backups carry on as one of the lab's servers.
	if _, err := handover.PlanStoreMove(ctx, lab.Paths, c.st, c.id.ID, "100.96.0.254"); err != nil && !leaving {
		add(false, words.Capitalise(err.Error()))
	}

	// The questions a crossing brings.
	services, _ := state.LoadServices(lab)
	hosts := manager.PublicHosts(lab, services)
	check.Public = len(hosts) > 0
	if check.Crossing && a.Network == config.NetworkHome {
		if lab.OnInternet() {
			check.Edges = append(check.Edges, web.HandoverServer{ID: c.id.ID, Name: c.id.Name})
		}
		for _, s := range servers {
			if s.This || s.ID == next.ID {
				continue
			}
			if loc, _ := c.st.Setting(ctx, manager.LocationKey+s.ID); loc == manager.LocationAway || loc == "" && isPublic(peers[s.ID].Seen) {
				check.Edges = append(check.Edges, web.HandoverServer{ID: s.ID, Name: s.Name})
			}
		}
		check.CanRelay = c.link != nil && c.link.Status().Linked
		switch {
		case a.WayIn == "relay" && check.CanRelay:
		case strings.HasPrefix(a.WayIn, "edge:") && slices.ContainsFunc(check.Edges, func(e web.HandoverServer) bool { return "edge:"+e.ID == a.WayIn }):
		default:
			a.WayIn = "router"
		}
		// Where it will reach this server: this server's public address.
		if a.Dial == "" {
			if recs := c.records.Load(); recs != nil && lab.OnInternet() {
				if ip := recs.Status().IP; ip != "" {
					a.Dial = net.JoinHostPort(ip, strconv.Itoa(agent.WireGuardPort))
				}
			}
		}
	}

	// Where the others will reach it: where this server dials it, its
	// public address on the internet, or its address at home.
	if a.Endpoint == "" {
		p := peers[next.ID]
		switch {
		case p.Dial != "":
			a.Endpoint = p.Dial
		case a.Network == config.NetworkHome:
			if addrs := c.mgr.ServerHomeAddresses(ctx, next.ID); len(addrs) > 0 {
				a.Endpoint = net.JoinHostPort(addrs[0], strconv.Itoa(agent.WireGuardPort))
			} else if host, _, err := net.SplitHostPort(p.Seen); err == nil && !lab.OnInternet() {
				a.Endpoint = net.JoinHostPort(host, strconv.Itoa(agent.WireGuardPort))
			}
		default:
			if host, _, err := net.SplitHostPort(p.Seen); err == nil {
				a.Endpoint = net.JoinHostPort(host, strconv.Itoa(agent.WireGuardPort))
			}
		}
	}
	check.Endpoint = a.Endpoint

	// The router's port forward, and what stays here.
	throughRouter := !lab.OnInternet() && lab.Public.Edge == "" && !lab.Public.Relay
	if check.Crossing {
		throughRouter = a.Network == config.NetworkHome && a.WayIn == "router"
	}
	if throughRouter && check.Public {
		r := &web.HandoverRouter{Hosts: hosts}
		if host, _, err := net.SplitHostPort(a.Endpoint); err == nil {
			r.To = host
		}
		check.Router = r
	}
	if res := c.mgr.Resolver(ctx); res.Own && !lab.OnInternet() && (res.OwnServer == "" || res.OwnServer == c.id.ID) {
		check.Stays = append(check.Stays, web.HandoverStay{What: "Your lab's DNS server",
			Text: fmt.Sprintf("Home devices ask it at %s's address, so it will stay there. You can move it later in Settings → Where it is and DNS.", c.id.Name)})
	}
	if lab.VPN.On && (lab.VPN.Server == "" || lab.VPN.Server == c.id.ID) {
		text := fmt.Sprintf("Your devices connect to %s, so it will stay there too. You can move it later in Settings → VPN.", c.id.Name)
		switch n := devicesToRemake(ctx, c.st, a.Network, check.Crossing); {
		case n == 1:
			text += fmt.Sprintf(" One device sends only %s's address through the VPN, so it won't reach the lab's services until its person gives it new settings. Roostack will tell them.", c.id.Name)
		case n > 1:
			text += fmt.Sprintf(" %d devices send only %s's address through the VPN, so they won't reach the lab's services until their people give them new settings. Roostack will tell each person.", n, c.id.Name)
		}
		check.Stays = append(check.Stays, web.HandoverStay{What: "The lab's VPN", Text: text})
	}
	if lab.Backup.Repository != "" {
		check.Stays = append(check.Stays, web.HandoverStay{What: "Its backups",
			Text: fmt.Sprintf("%s will back up as before, with a key of its own: the recovery key will go to %s, which will be the only server to have it.",
				c.id.Name, next.Name)})
	}
	check.Answers = a
	check.Command = fmt.Sprintf("sudo roostack controller hand-over %s -endpoint %s", next.Name, cmp.Or(a.Endpoint, "<address:51820>"))
	if check.Crossing {
		check.Command += " -network " + a.Network
		if a.Network == config.NetworkInternet && a.UI == "tunnel" {
			check.Command += " -ui tunnel"
		}
		if a.Network == config.NetworkHome {
			check.Command += " -way-in " + a.WayIn + " -dial " + cmp.Or(a.Dial, "<address:51820>")
		}
	}
	if check.Router != nil {
		check.Command += " -router-ok"
	}
	return check, nil
}

// isPublic says whether a host:port is on the internet rather than a
// home network.
func isPublic(hostPort string) bool {
	host, _, err := net.SplitHostPort(hostPort)
	if err != nil {
		return false
	}
	a, err := netip.ParseAddr(host)
	return err == nil && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast()
}

// StartHandover runs the hand-over in the background: Roostack holds its
// jobs and its pages wait (web's handoverFrozen), and if the switch
// happens, Roostack restarts in its new role.
func (h *handoverPages) StartHandover(server string, start web.HandoverStart) error {
	return h.start(server, start, false)
}

// start runs a hand-over; leaving as for check.
func (h *handoverPages) start(server string, start web.HandoverStart, leaving bool) error {
	h.mu.Lock()
	if h.prog.Running {
		h.mu.Unlock()
		return errors.New("a hand-over is running already")
	}
	if working := h.c.mgr.CloseWork(); working != "" {
		h.mu.Unlock()
		return usererr.New("%s, so try again once that's done.", working)
	}
	h.prog = web.HandoverProgress{Running: true, Started: time.Now()}
	for _, s := range mustServers(h.c.mgr) {
		if s.ID == server {
			h.prog.To = s.Name
		}
	}
	h.mu.Unlock()
	c := h.c
	coord := c.restarts.coord.Load()
	if coord != nil {
		coord.Hold()
	}
	say := func(format string, args ...any) {
		h.mu.Lock()
		h.prog.Steps = append(h.prog.Steps, fmt.Sprintf(format, args...))
		h.mu.Unlock()
		c.log.Info("hand-over: " + fmt.Sprintf(format, args...))
	}
	go func() {
		lab, err := config.Load(c.labPath)
		switched := false
		if err == nil {
			req := handoverRequest{Next: server, Endpoint: start.Endpoint, RouterOK: start.RouterOK, Leaving: leaving}
			if start.Network != cmp.Or(lab.Network, config.NetworkHome) {
				req.Cross = &handover.Crossing{Network: start.Network, UITunnelOnly: start.UI == "tunnel", Relay: start.WayIn == "relay",
					Edge: strings.TrimPrefix(start.WayIn, "edge:")}
				if !strings.HasPrefix(start.WayIn, "edge:") {
					req.Cross.Edge = ""
				}
				if start.Network == config.NetworkHome {
					req.Dial = start.Dial
				}
			}
			switched, err = handOverWith(context.Background(), lab, c.labPath, c.st, c.agent, req, say)
		}
		h.mu.Lock()
		h.prog.Running, h.prog.Switched, h.prog.Finished = false, switched, time.Now()
		if err != nil {
			h.prog.Err = words.Capitalise(err.Error())
		}
		h.mu.Unlock()
		if switched {
			// Its role has changed (it follows the new controller, or took
			// the job back in a new epoch): a moment for the pages to see.
			// Now, not at the end of first-run setup as other settings
			// wait for (restarter.restart): its role has changed.
			time.Sleep(3 * time.Second)
			c.restarts.now()
			return
		}
		c.mgr.OpenWork()
		if coord != nil {
			coord.Release()
		}
	}()
	return nil
}

// HandoverProgress is how the hand-over is going.
func (h *handoverPages) HandoverProgress() web.HandoverProgress {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.prog
	p.Steps = append([]string(nil), p.Steps...)
	return p
}

func mustServers(m *manager.Manager) []manager.Server {
	s, _ := m.Servers()
	return s
}

// devicesToRemake counts the devices on the lab's VPN whose files send
// only the lab's address through it, which a hand-over changes, so that
// they'll need new settings (SPEC.md §10.11): not those that send
// everything, nor, at home and staying there, those that send the home's
// networks, where the new controller is too.
func devicesToRemake(ctx context.Context, st *store.Store, network string, crossing bool) int {
	list, err := st.VPNDevices(ctx)
	if err != nil {
		return 0
	}
	n := 0
	for _, d := range list {
		if d.Internet || (d.Home && network == config.NetworkHome && !crossing) {
			continue
		}
		n++
	}
	return n
}
