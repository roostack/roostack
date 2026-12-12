package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/activity"
	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/destination"
	"roostack.cloud/roostack/internal/dnsrecords"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/replace"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/web"
	"roostack.cloud/roostack/internal/words"
	"roostack.cloud/roostack/units"
)

// replacer replaces one of the lab's servers with another
// (web.ReplaceRunner, and replace.Ops for the plan's steps), on the
// controller.
type replacer struct {
	c   *controller
	ho  *handoverPages
	run *replace.Runner
}

func newReplacer(c *controller, ho *handoverPages) *replacer {
	r := &replacer{c: c, ho: ho}
	r.run = &replace.Runner{Settings: c.st, Ops: r}
	return r
}

// Replacement is the plan, if there's one.
func (r *replacer) Replacement(ctx context.Context) (replace.Plan, bool) {
	p, ok, err := replace.Load(ctx, r.c.st)
	if err != nil {
		r.c.log.Error("reading the replacement's plan", "err", err)
	}
	return p, ok
}

// server is one of the lab's servers by ID.
func (r *replacer) server(id string) (manager.Server, bool) {
	servers, _ := r.c.mgr.Servers()
	i := slices.IndexFunc(servers, func(s manager.Server) bool { return s.ID == id })
	if i < 0 {
		return manager.Server{}, false
	}
	return servers[i], true
}

// StartJoin records the servers in the lab now: the first to join after
// is the new one.
func (r *replacer) StartJoin(ctx context.Context, old string) error {
	if p, ok := r.Replacement(ctx); ok && p.Phase != replace.Joining {
		return usererr.New("Roostack is already replacing %s.", p.OldName)
	}
	o, ok := r.server(old)
	if !ok {
		return usererr.New("That isn't one of the lab's servers.")
	}
	servers, err := r.c.mgr.Servers()
	if err != nil {
		return err
	}
	p := replace.Plan{Phase: replace.Joining, Old: o.ID, OldName: o.Name}
	for _, s := range servers {
		p.Known = append(p.Known, s.ID)
	}
	return replace.Save(ctx, r.c.st, p)
}

// Joined is the server that joined after the join code was made.
func (r *replacer) Joined(ctx context.Context) (string, bool) {
	p, ok := r.Replacement(ctx)
	if !ok || p.Phase != replace.Joining {
		return "", false
	}
	servers, _ := r.c.mgr.Servers()
	for _, s := range servers {
		if !slices.Contains(p.Known, s.ID) {
			return s.ID, true
		}
	}
	return "", false
}

// Candidates are the servers running no services, which could take over.
func (r *replacer) Candidates(ctx context.Context, old string) []web.HandoverServer {
	servers, _ := r.c.mgr.Servers()
	var out []web.HandoverServer
	for _, s := range servers {
		if s.ID != old && s.Reachable && len(s.Services) == 0 && len(s.Waiting) == 0 {
			out = append(out, web.HandoverServer{ID: s.ID, Name: s.Name})
		}
	}
	return out
}

// ReplaceCheck works out the plan's page.
func (r *replacer) ReplaceCheck(ctx context.Context, old, new string, a web.HandoverAnswers) (web.ReplaceCheck, error) {
	c := r.c
	o, ok := r.server(old)
	n, ok2 := r.server(new)
	if !ok || !ok2 || old == new {
		return web.ReplaceCheck{}, usererr.New("Choose two of the lab's servers.")
	}
	check := web.ReplaceCheck{Old: o.ID, OldName: o.Name, New: n.ID, NewName: n.Name}
	add := func(ok bool, text string) {
		check.Checks = append(check.Checks, web.HandoverCheckItem{OK: ok, Text: text})
	}
	facts, err := c.mgr.ReplaceFacts(ctx, old, new)
	if err != nil {
		return check, err
	}
	check.Services, check.Places = facts.Services, facts.Places
	check.Libraries, check.LibraryBytes = facts.Libraries, facts.LibraryBytes
	check.Stored = facts.Stored
	check.Guests = facts.Guests
	if len(facts.Guests) > 0 {
		for _, e := range c.mgr.EdgeServers(ctx) {
			if e.ID == new {
				check.NewPublic = e.Address
			}
		}
	}
	if addrs := c.mgr.ServerHomeAddresses(ctx, old); len(addrs) > 0 {
		check.OldAddress = addrs[0]
	}
	for i := range facts.Places {
		pl := &facts.Places[i]
		if pl.Usable {
			check.NewPlaces = append(check.NewPlaces, pl.Title)
		} else if pl.DriveID != "" && check.Drive == nil {
			check.Drive = pl
		}
	}
	if o.Controller {
		hc, err := r.ho.check(ctx, new, a, true)
		if err != nil {
			return check, err
		}
		check.Handover = &hc
	} else {
		// The hand-over checks these for a controller.
		switch {
		case !o.Reachable || !n.Reachable:
			add(false, fmt.Sprintf("Roostack can't reach %s right now: both have to be reached", firstHosts(unreachedOf(o, n))))
		default:
			add(true, fmt.Sprintf("%s and %s can be reached", o.Name, n.Name))
		}
		if v := r.release(n); v != version {
			add(false, fmt.Sprintf("%s runs Roostack %s, and needs %s, as this server has: update it first", n.Name, v, version))
		} else if v := r.release(o); v != version {
			add(false, fmt.Sprintf("%s runs Roostack %s, and needs %s, as this server has: update it first", o.Name, v, version))
		} else {
			add(true, "Both run Roostack "+version)
		}
	}
	if len(n.Services) > 0 {
		add(false, fmt.Sprintf("%s already runs services: choose a server that runs none, or a new computer", n.Name))
	}
	data := sizeOr(facts.Needed) + " of " + o.Name + "'s data"
	var copies []string
	if facts.LibraryBytes > 0 {
		copies = append(copies, units.Bytes(facts.LibraryBytes)+" of media libraries")
	}
	if facts.StoredBytes > 0 {
		copies = append(copies, units.Bytes(facts.StoredBytes)+" of other servers' backups")
	}
	if facts.GuestBytes > 0 {
		copies = append(copies, units.Bytes(facts.GuestBytes)+" of other labs' backups")
	}
	if len(copies) > 0 {
		data = fmt.Sprintf("%s of %s's services and %s to copy", sizeOr(facts.Needed), o.Name, words.And(copies))
	}
	check.Free = facts.Free
	check.Needed = facts.Needed + facts.LibraryBytes + facts.StoredBytes + facts.GuestBytes
	switch needed := check.Needed; {
	case facts.Free < 0:
		add(true, fmt.Sprintf("Roostack couldn't find out how much room %s has: %s will move", n.Name, data))
	case needed > facts.Free:
		add(false, fmt.Sprintf("%s has %s free, and %s need %s", n.Name, sizeOr(facts.Free), data, sizeOr(needed)))
	default:
		add(true, fmt.Sprintf("%s has room: %s, and %s free", n.Name, data, sizeOr(facts.Free)))
	}
	for _, b := range facts.Blockers {
		add(false, b)
	}

	// What the Owner will need to do.
	newHome := ""
	if addrs := c.mgr.ServerHomeAddresses(ctx, new); len(addrs) > 0 {
		newHome = addrs[0]
	}
	at := func() string {
		if newHome == "" {
			return n.Name + "'s address on your home network"
		}
		return n.Name + "'s address, " + newHome
	}
	lab := c.mgr.Lab
	if res := c.mgr.Resolver(ctx); res.Own && res.OwnServer == old && !lab.OnInternet() {
		check.Todo = append(check.Todo, web.HandoverStay{What: "Your router's DNS server",
			Text: fmt.Sprintf("Roostack's own DNS server will move to %s, so set your router's DNS server to %s, once it has.", n.Name, at())})
		check.Reminders = append(check.Reminders, fmt.Sprintf("Set your router's DNS server to %s, if you haven't yet.", at()))
	}
	if v := c.mgr.VPN(); v.On && v.Server == old || v.On && v.Server == "" && o.Controller {
		check.Todo = append(check.Todo, web.HandoverStay{What: "The lab's VPN",
			Text: fmt.Sprintf("Devices will connect to %s instead, so if your router forwards UDP port %d to %s, forward it to %s.", n.Name,
				agent.PeoplePort, o.Name, at())})
		check.Reminders = append(check.Reminders, fmt.Sprintf("If your router forwards UDP port %d to %s for the lab's VPN, forward it to %s.",
			agent.PeoplePort, o.Name, at()))
	}
	if e, ok := c.mgr.Edge(ctx); ok && e.ID == old {
		check.Edge = r.edgeCheck(ctx, old, new)
		if ed := check.Edge; ed.New && ed.Manual {
			check.Todo = append(check.Todo, web.HandoverStay{What: "Public addresses",
				Text: fmt.Sprintf("Visitors will come in through %s instead, so point your public addresses at its address, %s, at your "+
					"DNS provider once everything has moved: Settings → Public access will list them.", n.Name, ed.Address)})
			check.Reminders = append(check.Reminders, fmt.Sprintf("Point your public addresses at %s%s at your DNS provider, if you haven't yet.",
				n.Name, withAddr(ed.Address)))
		}
	}
	if check.Drive != nil {
		check.Todo = append(check.Todo, web.HandoverStay{What: "The backup drive",
			Text: fmt.Sprintf("If you'll move %s to %s, do it once everything has moved.", check.Drive.Title, n.Name)})
	}
	return check, nil
}

// edgeCheck is where the way in for public services can go once old, the
// lab's edge, has gone: to new if it has a public address, else to
// another of the lab's cloud servers or to port forwarding at home, as
// the Owner chooses.
func (r *replacer) edgeCheck(ctx context.Context, old, new string) *web.ReplaceEdge {
	c := r.c
	ed := &web.ReplaceEdge{Router: c.id.Name}
	for _, e := range c.mgr.EdgeServers(ctx) {
		switch e.ID {
		case new:
			ed.New, ed.Address = true, e.Address
		case old:
		default:
			ed.Others = append(ed.Others, e)
		}
	}
	if addrs := c.mgr.ServerHomeAddresses(ctx, c.id.ID); len(addrs) > 0 {
		ed.Router += " (" + addrs[0] + ")"
	}
	if recs := c.records.Load(); recs != nil {
		ed.Manual = slices.ContainsFunc(recs.Status().Public, func(p dnsrecords.PublicRecord) bool { return p.State == dnsrecords.PublicManual })
	}
	return ed
}

// release is the Roostack release a server runs ("" if unknown).
func (r *replacer) release(s manager.Server) string {
	if s.This {
		return version
	}
	return r.c.mgr.ServerRelease(s.ID)
}

func unreachedOf(servers ...manager.Server) []string {
	var out []string
	for _, s := range servers {
		if !s.Reachable {
			out = append(out, s.Name)
		}
	}
	return out
}

// sizeOr is a size for people, or "an unknown amount".
func sizeOr(n int64) string {
	if n < 0 {
		return "an unknown amount"
	}
	return units.Bytes(n)
}

// StartReplace confirms the plan and starts it.
func (r *replacer) StartReplace(ctx context.Context, old, new string, s web.ReplaceStart) error {
	if p, ok := r.Replacement(ctx); ok && p.Phase != replace.Joining {
		return usererr.New("Roostack is already replacing %s.", p.OldName)
	}
	check, err := r.ReplaceCheck(ctx, old, new, s.HandoverAnswers)
	if err != nil {
		return err
	}
	p := replace.Plan{Phase: replace.Moving, Old: check.Old, OldName: check.OldName, New: check.New, NewName: check.NewName,
		Controller: check.Handover != nil, By: s.By, Started: time.Now()}
	for _, sv := range check.Services {
		way := sv.Way
		if slices.Contains(s.Remove, sv.Name) {
			way = replace.Remove
		}
		p.Services = append(p.Services, replace.Item{Name: sv.Name, Title: sv.Title, Size: sv.Size, Way: way})
	}
	replace.Order(p.Services)
	for _, name := range s.Copy {
		i := slices.IndexFunc(check.Libraries, func(l manager.ReplaceLibrary) bool {
			return l.Name == name && l.Kind == manager.LibraryFolder && !l.OnNew
		})
		if i < 0 {
			return usererr.New("Roostack can't copy that media library: check the page again.")
		}
		l := check.Libraries[i]
		p.Libraries = append(p.Libraries, replace.Library{Name: l.Name, Title: l.Title, Size: l.Size})
	}
	for _, st := range check.Stored {
		copied := !slices.Contains(s.Leave, st.ServerID)
		if st.Own {
			copied = s.OwnStore
		}
		if !copied {
			continue
		}
		if st.Problem != "" {
			return usererr.New("%s: choose Don't copy them.", words.Capitalise(st.Problem))
		}
		p.Stored = append(p.Stored, replace.Stored{Server: st.ServerID, Name: st.Name, Folder: st.Folder, Size: st.Size, Own: st.Own})
		if st.Own && st.Size > 0 && check.Free >= 0 && check.Needed+st.Size > check.Free {
			return usererr.New("%s hasn't room for %s's own backups too: it has %s free, and they need %s more.",
				check.NewName, check.OldName, units.Bytes(check.Free-check.Needed), units.Bytes(st.Size))
		}
	}
	for _, g := range check.Guests {
		copied := !slices.Contains(s.LeaveGuests, g.ID)
		p.Guests = append(p.Guests, replace.Guest{ID: g.ID, Name: g.Name, User: g.User, Size: g.Used, Copy: copied})
		if copied {
			p.GuestEndpoint = s.GuestEndpoint
		}
	}
	if len(p.CopiedGuests()) > 0 {
		if p.GuestEndpoint == "" {
			return usererr.New("Enter the address other labs will reach %s at.", check.NewName)
		}
		if check.NewPublic == "" {
			p.Reminders = append(p.Reminders, fmt.Sprintf("Forward UDP port %d on your router to %s instead of %s, so other labs storing backups here reach it.",
				agent.GuestsPort, check.NewName, check.OldName))
		}
	}
	if check.Handover != nil {
		a := check.Handover.Answers
		p.Handover = replace.Handover{Network: a.Network, UI: a.UI, WayIn: a.WayIn, Endpoint: a.Endpoint, Dial: a.Dial, RouterOK: s.RouterOK}
		if rt := check.Handover.Router; rt != nil {
			p.Reminders = append(p.Reminders, fmt.Sprintf("Check that your router forwards ports 443 and 80 to %s%s.", check.NewName, withAddr(rt.To)))
		}
	}
	p.Reminders = append(p.Reminders, check.Reminders...)
	if ed := check.Edge; ed != nil {
		p.Edge = true
		switch {
		case ed.New:
			p.EdgeTo, p.EdgeName = check.New, check.NewName
		case s.Edge == "router":
			p.Reminders = append(p.Reminders, fmt.Sprintf("Check that your router forwards ports 443 and 80 to %s.", ed.Router))
			if ed.Manual {
				p.Reminders = append(p.Reminders, "Point your public addresses at your home's public address at your DNS provider, if you haven't yet.")
			}
		default:
			i := slices.IndexFunc(ed.Others, func(e manager.EdgeServer) bool { return e.ID == s.Edge })
			if i < 0 {
				return usererr.New("Choose how visitors will reach public services once %s is out of the lab.", check.OldName)
			}
			p.EdgeTo, p.EdgeName = ed.Others[i].ID, ed.Others[i].Name
			if ed.Manual {
				p.Reminders = append(p.Reminders, fmt.Sprintf("Point your public addresses at %s (%s) at your DNS provider, if you haven't yet.",
					ed.Others[i].Name, ed.Others[i].Address))
			}
		}
	}
	if s.DriveMove && check.Drive != nil {
		p.DriveMove, p.DriveID, p.DriveName = true, check.Drive.DriveID, check.Drive.Title
	}
	p.Log = []replace.Line{{At: time.Now(), Text: fmt.Sprintf("Replacing %s with %s, as %s chose", check.OldName, check.NewName, s.By)}}
	if err := replace.Save(ctx, r.c.st, p); err != nil {
		return err
	}
	r.run.Start(ctx)
	return nil
}

func withAddr(a string) string {
	if a == "" {
		return ""
	}
	return " (" + a + ")"
}

// ReplaceAgain carries on after a failure.
func (r *replacer) ReplaceAgain(ctx context.Context) error { return r.run.TryAgain(ctx) }

// StopReplace gives up: what has moved stays where it is.
func (r *replacer) StopReplace(ctx context.Context) error {
	if r.run.Busy() {
		return usererr.New("Roostack is still working on a step: wait for it to finish or stop, then stop replacing.")
	}
	// Other labs' storage that hadn't moved yet stays on the old server,
	// and they hear no more of a move.
	if mv, ok := r.c.mgr.GuestMove(ctx); ok && !mv.Done && r.c.mgr.Guests().GuestServer(ctx) == mv.From {
		if err := r.c.mgr.EndGuestMove(ctx); err != nil {
			return err
		}
	}
	return replace.Forget(ctx, r.c.st)
}

// ReplaceDone is what the last page says.
func (r *replacer) ReplaceDone(ctx context.Context) web.ReplaceDone {
	p, _ := r.Replacement(ctx)
	var d web.ReplaceDone
	main, _, hasMain := r.c.mgr.BackupTargetOf(ctx, p.New)
	d.HasMain = hasMain
	if n := r.c.mgr.NodeByID(p.New); n != nil && n.Backups() != nil {
		if st, err := n.Backups().Status(ctx); err == nil && st.Last != nil && st.Last.OK && st.Last.Finished.After(p.Started) {
			d.Backup = st.Last.Finished
		}
	}
	d.DriveUsed = p.DriveMove && main.Provider == destination.New(destination.Drive, p.DriveID)
	if p.DriveMove && p.New == r.c.id.ID && !d.DriveUsed {
		if drives, err := r.c.agent.Drives(ctx); err == nil {
			d.DriveSeen = slices.ContainsFunc(drives, func(dr agent.Drive) bool { return dr.ID == p.DriveID && dr.Usable })
		}
	}
	d.Reminders = p.Reminders
	d.Guests = r.c.mgr.GuestSwitches(ctx)
	return d
}

// UseDrive makes the old server's backup drive, plugged into the new one,
// its main backup: added as a copy, then swapped with the main backup, so
// the place it backed up to so far stays as its second.
func (r *replacer) UseDrive(ctx context.Context) error {
	p, ok := r.Replacement(ctx)
	if !ok || !p.DriveMove {
		return usererr.New("There's no backup drive to use.")
	}
	// The new server carries on in the old one's folder on the drive
	// (manager.BackupFolder), whose key there goes once it has.
	ref := destination.New(destination.Drive, p.DriveID)
	_, _, hasMain := r.c.mgr.BackupTargetOf(ctx, p.New)
	since := time.Now()
	var err error
	if hasMain {
		err = r.c.mgr.AddBackupCopy(ctx, p.New, ref)
	} else {
		err = r.c.mgr.SetBackupDestination(ctx, p.New, ref)
	}
	if err != nil {
		return err
	}
	go func() {
		ctx := context.Background()
		if err := r.waitSetup(ctx, p.New, since); err != nil {
			r.c.log.Error("adding the backup drive", "err", err)
			return
		}
		r.c.mgr.TakeOverDrive(ctx, p.Old, p.New, ref)
		if !hasMain {
			return
		}
		if err := r.c.mgr.PromoteBackupCopy(ctx, p.New, ref); err != nil {
			r.c.log.Error("making the backup drive the main backup", "err", err)
		}
	}()
	return nil
}

// TakeOut takes the old server out of the lab, as Remove does, and ends
// the plan.
func (r *replacer) TakeOut(ctx context.Context) error {
	p, ok := r.Replacement(ctx)
	if !ok || p.Phase != replace.Done {
		return usererr.New("Everything has to move first.")
	}
	if err := r.c.mgr.RemoveServer(ctx, p.Old); err != nil && !errors.Is(err, manager.ErrNotFound) {
		return err
	}
	// The old server no longer answers other labs whose backups moved.
	if err := r.c.mgr.EndGuestMove(ctx); err != nil {
		return err
	}
	return replace.Forget(ctx, r.c.st)
}

// The plan's steps (replace.Ops).

func (r *replacer) This() string { return r.c.id.ID }

// BackUpOld backs the old server up before anything moves, so every
// service has a recent backup: the new server backs up only once it has
// taken the old one's backups over, at the end.
func (r *replacer) BackUpOld(ctx context.Context, p replace.Plan, say func(string)) {
	m := r.c.mgr
	if _, _, ok := m.BackupTargetOf(ctx, p.Old); !ok {
		say(fmt.Sprintf("%s has no backups to bring up to date", p.OldName))
		return
	}
	run, err := m.BackUpNow(ctx, p.Old)
	if err != nil {
		say(fmt.Sprintf("%s's backup didn't finish (%s), so each service's latest backup is from before the replacement started",
			p.OldName, words.FirstLine(strings.TrimSpace(err.Error()))))
		return
	}
	say(fmt.Sprintf("%s backed up at %s", p.OldName, run.Finished.Local().Format("15:04")))
}

// TakeOverBackups makes the new server carry on in the old one's backups
// at each place both can use, one at a time (it restarts Roostack for
// each), then starts its first backup there.
func (r *replacer) TakeOverBackups(ctx context.Context, p replace.Plan, say func(string)) error {
	m := r.c.mgr
	if err := m.BeginTakeOver(ctx, p.Old, p.New, say); err != nil {
		return err
	}
	// The old server's own backups on its disk, copied before anything
	// moved: what it backed up since, now that it has stopped.
	own, hasOwn := p.OwnStore()
	if hasOwn {
		size, err := m.SyncStore(ctx, p.Old, p.New, own.Folder)
		if err != nil {
			return fmt.Errorf("copying %s's own backups again: %w", p.OldName, err)
		}
		if size > 0 {
			say(fmt.Sprintf("Copied %s of %s's own backups made since", units.Bytes(size), p.OldName))
		}
	}
	places := m.TakeOverPlaces(ctx, p.Old, p.New, hasOwn)
	for _, pl := range places {
		if err := m.TakeOver(ctx, p.Old, p.New, pl); err != nil {
			return fmt.Errorf("continuing at %s: %w", pl.Title, err)
		}
		say(fmt.Sprintf("%s took over %s's backups at %s", p.NewName, p.OldName, pl.Title))
		if err := r.waitReachable(ctx, p.New); err != nil {
			return err
		}
	}
	if _, _, ok := m.BackupTargetOf(ctx, p.New); !ok {
		if !p.DriveMove {
			say(fmt.Sprintf("%s has no backups yet: %s backed up nowhere it can use too", p.NewName, p.OldName))
		}
		return nil
	}
	if n := m.NodeByID(p.New); n != nil && n.Backups() != nil {
		if err := n.Backups().RunNow(ctx); err == nil || errors.Is(err, backup.ErrAlreadyQueued) {
			say(p.NewName + " is making its first backup")
		}
	}
	return nil
}

// waitSetup waits for setting up a server's backups to end.
func (r *replacer) waitSetup(ctx context.Context, server string, since time.Time) error {
	kind := activity.BackupSetupFor(server)
	for deadline := time.Now().Add(30 * time.Minute); time.Now().Before(deadline); {
		if s, ok := r.c.mgr.Activity.Latest(kind); ok && !s.Started.Before(since.Add(-time.Second)) && !s.Finished.IsZero() {
			if s.Err != "" {
				return errors.New(s.Err)
			}
			return nil
		}
		if !sleep.For(ctx, 2*time.Second) {
			return ctx.Err()
		}
	}
	return errors.New("setting up its backups didn't finish within 30 minutes")
}

// waitReachable waits for a server to answer again after restarting.
func (r *replacer) waitReachable(ctx context.Context, id string) error {
	if !sleep.For(ctx, 5*time.Second) {
		return ctx.Err()
	}
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); {
		if s, ok := r.server(id); ok && s.Reachable {
			if n := r.c.mgr.NodeByID(id); n != nil && n.Settings() != nil {
				return nil
			}
		}
		if !sleep.For(ctx, 3*time.Second) {
			return ctx.Err()
		}
	}
	s, _ := r.server(id)
	return fmt.Errorf("%s didn't answer within 3 minutes of restarting", s.Name)
}

func (r *replacer) MoveService(ctx context.Context, name, to, way string) error {
	return r.c.mgr.MoveServiceWait(ctx, name, to, way)
}

func (r *replacer) RemoveService(ctx context.Context, name string) error {
	err := r.c.mgr.Remove(ctx, name)
	if errors.Is(err, manager.ErrNotFound) {
		return nil // removed already
	}
	return err
}

// HandOver runs the hand-over as Make … the lab controller does, with
// its pages, and waits for it.
func (r *replacer) HandOver(ctx context.Context, p replace.Plan) error {
	h := p.Handover
	start := web.HandoverStart{HandoverAnswers: web.HandoverAnswers{Network: h.Network, UI: h.UI, WayIn: h.WayIn, Endpoint: h.Endpoint, Dial: h.Dial},
		RouterOK: h.RouterOK, By: p.By}
	if err := r.ho.start(p.New, start, true); err != nil {
		return err
	}
	for {
		if !sleep.For(ctx, 2*time.Second) {
			return ctx.Err()
		}
		prog := r.ho.HandoverProgress()
		if prog.Running {
			continue
		}
		if prog.Switched {
			// Roostack restarts in its new role; if this server took the
			// job back, it carries on from there (HandoverWhy).
			return nil
		}
		return errors.New(prog.Err)
	}
}

// HandoverWhy says why this server took the job back.
func (r *replacer) HandoverWhy(ctx context.Context) string {
	if n, ok := handover.LoadNote(ctx, r.c.st); ok && n.TookBack {
		return n.Why
	}
	return ""
}

// ForgetOldDrive forgets the old server's backups on a drive or folder on
// it, which only the server running the lab could use: they stay there,
// readable with the recovery key once the drive is in a server of the lab.
func (r *replacer) ForgetOldDrive(ctx context.Context, p replace.Plan) error {
	targets, err := r.c.st.BackupTargets(ctx)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if t.ServerID == p.Old && strings.HasPrefix(t.Repository, "/") {
			if err := r.c.st.RemoveBackupTarget(ctx, p.Old); err != nil {
				return err
			}
		}
	}
	copies, err := r.c.st.BackupCopies(ctx)
	if err != nil {
		return err
	}
	for _, t := range copies {
		if t.ServerID == p.Old && strings.HasPrefix(t.Repository, "/") {
			if err := r.c.st.RemoveBackupCopy(ctx, p.Old, t.Provider); err != nil {
				return err
			}
		}
	}
	return nil
}

// MoveDNS moves Roostack's own DNS server to the new server if the old one
// runs it, and drops the old server from those whose lookups use it.
func (r *replacer) MoveDNS(ctx context.Context, p replace.Plan) (bool, error) {
	res := r.c.mgr.Resolver(ctx)
	choice := res.Choice
	moved := res.Own && res.OwnServer == p.Old
	changed := moved
	if moved {
		choice.Server = p.New
		if r.c.mgr.ServerLocation(ctx, p.New) == manager.LocationAway {
			choice.Server = "" // the first server at home
		}
	}
	if i := slices.Index(choice.Servers, p.Old); i >= 0 {
		choice.Servers = slices.Delete(slices.Clone(choice.Servers), i, i+1)
		changed = true
	}
	if !changed {
		return false, nil
	}
	return moved, r.c.mgr.SetResolver(ctx, choice)
}

// CopyLibrary copies a media library to the new server, and adds it there.
func (r *replacer) CopyLibrary(ctx context.Context, p replace.Plan, name string) error {
	return r.c.mgr.CopyLibrary(ctx, p.Old, p.New, name)
}

// CopyStored copies the backups kept on the old server's disk that the
// plan copies, all but what's arrived since an earlier try.
func (r *replacer) CopyStored(ctx context.Context, p replace.Plan, say func(string)) error {
	for _, st := range p.Stored {
		whose := st.Name + "'s backups"
		if st.Own {
			whose = p.OldName + "'s own backups"
		}
		size, err := r.c.mgr.SyncStore(ctx, p.Old, p.New, st.Folder)
		if err != nil {
			return fmt.Errorf("copying %s: %w", whose, err)
		}
		if size > 0 {
			say(fmt.Sprintf("Copied %s of %s", units.Bytes(size), whose))
		}
	}
	return nil
}

// TellGuests tells other labs storing on the old server about the move:
// those not copied that storage here has ended, the others that their
// backups are moving.
func (r *replacer) TellGuests(ctx context.Context, p replace.Plan, say func(string)) error {
	var move, left []string
	var leave []int64
	for _, g := range p.Guests {
		if g.Copy {
			move = append(move, g.User)
			continue
		}
		leave = append(leave, g.ID)
		left = append(left, g.Name)
	}
	if err := r.c.mgr.TellGuests(ctx, p.Old, p.New, move, leave); err != nil {
		return err
	}
	if len(left) > 0 {
		say(fmt.Sprintf("Told %s that storage here has ended", words.And(left)))
	}
	if copied := p.CopiedGuests(); len(copied) > 0 {
		var names []string
		for _, g := range copied {
			names = append(names, g.Name)
		}
		whose := "their"
		if len(names) == 1 {
			whose = "its"
		}
		say(fmt.Sprintf("%s will hear that %s backups are moving within the hour", words.And(names), whose))
	}
	return nil
}

// CopyGuests copies other labs' backups while they carry on.
func (r *replacer) CopyGuests(ctx context.Context, p replace.Plan, say func(string)) error {
	for _, g := range p.CopiedGuests() {
		size, err := r.c.mgr.SyncStore(ctx, p.Old, p.New, manager.GuestFolder(g.User))
		if err != nil {
			return fmt.Errorf("copying %s's backups: %w", g.Name, err)
		}
		if size > 0 {
			say(fmt.Sprintf("Copied %s of %s's backups", units.Bytes(size), g.Name))
		}
	}
	return nil
}

// SwitchGuests opens other labs' storage on the new server.
func (r *replacer) SwitchGuests(ctx context.Context, p replace.Plan, say func(string)) error {
	return r.c.mgr.SwitchGuests(ctx, p.Old, p.New, p.GuestEndpoint, say)
}

// SwitchStored switches a server's backups kept on the old server's disk
// over to the new one's.
func (r *replacer) SwitchStored(ctx context.Context, p replace.Plan, server string, say func(string)) error {
	return r.c.mgr.SwitchStored(ctx, p.Old, p.New, server, say)
}

// AddDriveLibrary adds old's library on a drive to new, once the drive is
// plugged in there.
func (r *replacer) AddDriveLibrary(ctx context.Context, old, new, name string) error {
	if p, ok := r.Replacement(ctx); ok && p.Phase != replace.Joining {
		return usererr.New("Roostack is already replacing %s.", p.OldName)
	}
	return r.c.mgr.AddDriveLibrary(ctx, old, new, name)
}

// MoveEdge makes the plan's choice the lab's way in for public services
// instead of the old server, unless it has changed since, and has the
// public records follow.
func (r *replacer) MoveEdge(ctx context.Context, p replace.Plan) (bool, error) {
	if e, ok := r.c.mgr.Edge(ctx); !ok || e.ID != p.Old {
		return false, nil
	}
	if err := r.c.mgr.SetEdge(ctx, p.EdgeTo); err != nil {
		return false, err
	}
	if recs := r.c.records.Load(); recs != nil {
		recs.Refresh()
	}
	return true, nil
}

// MoveVPN moves the lab's VPN to the new server if the old one runs it.
func (r *replacer) MoveVPN(ctx context.Context, p replace.Plan) (bool, error) {
	v := r.c.mgr.VPN()
	if !v.On || v.Server != p.Old {
		return false, nil
	}
	v.Server = p.New
	return true, r.c.mgr.SetVPN(v)
}
