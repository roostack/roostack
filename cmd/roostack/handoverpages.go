package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/state"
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
func (h *handoverPages) HandoverCheck(ctx context.Context, server, endpoint string) (web.HandoverCheck, error) {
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
	check := web.HandoverCheck{To: next.ID, ToName: next.Name, From: c.id.Name, Epoch: m.Epoch, NextEpoch: m.Epoch + 1}
	add := func(ok bool, text string) {
		check.Checks = append(check.Checks, web.HandoverCheckItem{OK: ok, Text: text})
	}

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

	// The same kind of place: between home and the internet isn't here
	// yet (the maintainer, 2026-12-01).
	loc, _ := c.st.Setting(ctx, manager.LocationKey+next.ID)
	switch {
	case lab.OnInternet() && loc == manager.LocationHome, !lab.OnInternet() && loc == manager.LocationAway:
		add(false, fmt.Sprintf("%s is %s and %s %s: handing the lab between home and the internet is coming in a later version",
			next.Name, map[bool]string{true: "at home", false: "somewhere else"}[loc == manager.LocationHome],
			c.id.Name, map[bool]string{true: "is on the internet", false: "is at home"}[lab.OnInternet()]))
	default:
		add(true, fmt.Sprintf("%s is %s, like %s", next.Name, map[bool]string{true: "on the internet", false: "at home"}[lab.OnInternet()], c.id.Name))
	}

	// Nothing running that the copy would cut short.
	if coord := c.restarts.coord.Load(); coord != nil {
		if r := coord.Status().Running; r != nil {
			add(false, fmt.Sprintf("Roostack is running a job here (%s): try again once it has finished", r.Name))
		}
	}

	// This server's backups carry on as one of the lab's servers.
	if _, err := handover.PlanStoreMove(ctx, lab.Paths, c.st, c.id.ID, "100.96.0.254"); err != nil {
		add(false, words.Capitalise(err.Error()))
	}

	// Where the others will reach it: where this server dials it, or its
	// address at home.
	check.Endpoint = endpoint
	if check.Endpoint == "" {
		if peers, err := c.hub.Peers(ctx); err == nil {
			p := peers[next.ID]
			switch {
			case p.Dial != "":
				check.Endpoint = p.Dial
			case p.Seen != "" && !lab.OnInternet():
				if host, _, err := net.SplitHostPort(p.Seen); err == nil {
					check.Endpoint = net.JoinHostPort(host, strconv.Itoa(agent.WireGuardPort))
				}
			}
		}
	}

	// The router's port forward, and what stays here.
	services, _ := state.LoadServices(lab)
	if !lab.OnInternet() && lab.Public.Edge == "" && !lab.Public.Relay {
		if hosts := manager.PublicHosts(lab, services); len(hosts) > 0 {
			r := &web.HandoverRouter{Hosts: hosts}
			if host, _, err := net.SplitHostPort(check.Endpoint); err == nil {
				r.To = host
			}
			check.Router = r
		}
	}
	if res := c.mgr.Resolver(ctx); res.Own && !lab.OnInternet() && (res.OwnServer == "" || res.OwnServer == c.id.ID) {
		check.Stays = append(check.Stays, web.HandoverStay{What: "Your lab's DNS server",
			Text: fmt.Sprintf("Home devices ask it at %s's address, so it will stay there. You can move it later in Settings → Home network.", c.id.Name)})
	}
	if lab.VPN.On && (lab.VPN.Server == "" || lab.VPN.Server == c.id.ID) {
		check.Stays = append(check.Stays, web.HandoverStay{What: "The lab's VPN",
			Text: fmt.Sprintf("Your devices connect to %s, so it will stay there too. You can move it later in Settings → VPN.", c.id.Name)})
	}
	if lab.Backup.Repository != "" {
		check.Stays = append(check.Stays, web.HandoverStay{What: "Its backups",
			Text: fmt.Sprintf("%s will back up as before, with a key of its own: the recovery key will go to %s, which will be the only server to have it.",
				c.id.Name, next.Name)})
	}
	check.Command = fmt.Sprintf("sudo roostack controller hand-over %s -endpoint %s", next.Name, cmp.Or(check.Endpoint, "<address:51820>"))
	if check.Router != nil {
		check.Command += " -router-ok"
	}
	return check, nil
}

// StartHandover runs the hand-over in the background: Roostack holds its
// jobs and its pages wait (web's handoverFrozen), and if the switch
// happens, Roostack restarts in its new role.
func (h *handoverPages) StartHandover(server string, start web.HandoverStart) error {
	h.mu.Lock()
	if h.prog.Running {
		h.mu.Unlock()
		return errors.New("a hand-over is running already")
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
			switched, err = handOverWith(context.Background(), lab, c.labPath, c.st, c.agent,
				handoverRequest{Next: server, Endpoint: start.Endpoint, RouterOK: start.RouterOK}, say)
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
