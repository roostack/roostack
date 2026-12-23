package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/replace"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/words"
)

const controllerUsage = `Usage:
  roostack controller hand-over <server> [-endpoint host:port] [-dial host:port]
  roostack controller promote    (roostack controller promote -h says more)

Hands the lab's controller's job to another server in the lab
(docs/CONTROLLER-HANDOVER-PLAN.md): it will run Roostack's pages, keep the
lab's settings and people, and be the server the others connect to. This
server will stay in the lab as one of its servers, with its services.

  <server>    the server taking over, by name or ID (from the Servers page)
  -endpoint   where the other servers will reach it: its address and
              WireGuard's port (51820). Not needed for a server this one
              connects to (a cloud server), which is reached where it is.
  -dial       where the new controller will connect to this server, when
              this server can be reached and the new one can't (a cloud
              server handing over to one at home)

Run it on the lab's controller as root. Roostack's pages will stop here
while the lab's state is copied; services keep running on every server.
`

func controllerCmd(args []string) error {
	if len(args) > 0 && args[0] == "promote" {
		return promoteCmd(args[1:])
	}
	if len(args) < 2 || args[0] != "hand-over" {
		fmt.Print(controllerUsage)
		return errors.New("controller: say hand-over and the server")
	}
	fs := flag.NewFlagSet("controller hand-over", flag.ExitOnError)
	labPath := fs.String("lab", config.Default().Paths.LabFile(), "lab config file")
	endpoint := fs.String("endpoint", "", "where the other servers will reach the new controller (host:port)")
	dial := fs.String("dial", "", "where the new controller will connect to this server (host:port)")
	routerOK := fs.Bool("router-ok", false, "go ahead although public services come in through the router's port forward to this server")
	network := fs.String("network", "", "where the new controller is, when not where this one is: home or internet")
	ui := fs.String("ui", "public", "on the internet: Roostack's own pages public, or only through an SSH tunnel (tunnel)")
	wayIn := fs.String("way-in", "router", "at home: how visitors reach public services: router, edge:<server>, or relay")
	next := args[1]
	fs.Parse(args[2:])
	say := func(format string, args ...any) { fmt.Printf("==> "+format+"\n", args...) }

	// The roostack user's files and the lab API are the roostack user's;
	// root only stops Roostack here for the copy and starts it again.
	if os.Geteuid() == 0 {
		running := exec.Command("systemctl", "is-active", "--quiet", "roostack").Run() == nil
		if running {
			say("Stopping Roostack here while the lab's state is copied (services keep running)")
			if out, err := exec.Command("systemctl", "stop", "roostack").CombinedOutput(); err != nil {
				return fmt.Errorf("stopping roostack: %w: %s", err, out)
			}
		}
		err := runAsRoostack(append([]string{"controller"}, args...))
		if running {
			say("Starting Roostack here again")
			if out, serr := exec.Command("systemctl", "start", "roostack").CombinedOutput(); serr != nil {
				return errors.Join(err, fmt.Errorf("starting roostack: %w: %s", serr, out))
			}
		}
		return err
	}
	cross, err := crossingOf(*network, *ui, *wayIn)
	if err != nil {
		return err
	}
	return handOver(context.Background(), *labPath, handoverRequest{Next: next, Endpoint: *endpoint, Dial: *dial, RouterOK: *routerOK,
		Cross: cross}, say)
}

// prepareWait is how long a server gets to answer when it's told about
// the hand-over, in case it's restarting.
const prepareWait = 30 * time.Second

// handoverWait is how long the old controller waits for the new one to
// answer in its epoch and be confirmed before it takes the job back: a
// little less than the new one waits for confirmation before standing
// down (labnet.TakeBackAfter), so the two never both run the lab.
const handoverWait = labnet.TakeBackAfter - 30*time.Second

// handOver runs a hand-over on the old controller, with Roostack stopped
// here: every server is told first and the new controller installs the
// lab's state, so that a server that can't be reached or a bundle that
// doesn't install stops it with nothing changed; then the switch, and
// once the new controller answers, this server drops the lab's state.
func handOver(ctx context.Context, labPath string, req handoverRequest, say func(string, ...any)) error {
	lab, err := config.Load(labPath)
	if err != nil {
		return err
	}
	st, err := store.Open(lab.Paths.DatabaseFile())
	if err != nil {
		return err
	}
	defer st.Close()
	if req.Cross != nil && req.Cross.Network == lab.Network || req.Cross != nil && req.Cross.Network == config.NetworkHome && lab.Network == "" {
		req.Cross = nil // the same kind of place
	}
	_, err = handOverWith(ctx, lab, labPath, st, agent.NewClient(agent.DefaultSocket), req, say)
	return err
}

// handoverRequest is what a hand-over is asked to do: the server taking
// over (ID or name), where the others reach it, where it reaches this one
// ("" when this one dials it), and the Owner's word that they'll change
// the router's port forward.
type handoverRequest struct {
	Next, Endpoint, Dial string
	RouterOK             bool
	// Dials are other servers the next controller will dial (labnet.PlanOptions).
	Dials map[string]string
	// Cross moves the lab between home and the internet with the job
	// (handover.Crossing), nil when both are in the same kind of place.
	Cross *handover.Crossing
	// Leaving: this server is being replaced (internal/replace) and runs
	// no services any more, so backups on a drive or folder of its own,
	// which only the server running the lab can use, needn't carry on:
	// the new controller forgets them.
	Leaving bool
}

// handOverWith runs a hand-over with this server's database and agent,
// from the command line (Roostack stopped) or from Roostack's pages
// (Roostack holding its changes). switched says whether it got as far as
// the switch: then this server's role has changed, either way (it follows
// the new controller, or took the job back in a new epoch), and Roostack
// restarts.
func handOverWith(ctx context.Context, lab config.Lab, labPath string, st *store.Store, ag *agent.Client, req handoverRequest,
	say func(string, ...any)) (switched bool, err error) {
	nextArg, endpoint, dial, routerOK := req.Next, req.Endpoint, req.Dial, req.RouterOK
	// Its log goes in this server's History too, once it has started.
	var lines []string
	started, title := time.Now(), "Making "+nextArg+" the lab controller"
	logSay := say
	say = func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
		logSay(format, args...)
	}
	defer func() {
		if len(lines) == 0 {
			return
		}
		e := store.Event{Started: started, Finished: time.Now(), Kind: "handover", Title: title,
			Status: lines[len(lines)-1], Output: strings.Join(lines, "\n")}
		if err != nil {
			e.Error = err.Error()
		}
		st.AddEvent(context.WithoutCancel(ctx), e)
	}()
	stateDir := lab.Paths.StateDir
	m, ok, err := labnet.LoadMembership(stateDir)
	if err != nil {
		return false, err
	}
	if !ok || m.Role != config.RoleController {
		return false, errors.New("only the lab's controller can hand it over: run this on the server that runs the lab")
	}
	self, err := nodeid.LoadOrCreate(stateDir)
	if err != nil {
		return false, err
	}
	servers, err := st.Servers(ctx)
	if err != nil {
		return switched, err
	}
	var next store.Server
	for _, s := range servers {
		if s.ID == nextArg || s.Name == nextArg {
			next = s
		}
	}
	if next.ID == "" {
		return switched, fmt.Errorf("%q isn't one of this lab's servers (the Servers page lists them)", nextArg)
	}
	title = "Making " + next.Name + " the lab controller"
	// Public services through the router's port forward come to this
	// server's Caddy, which the job takes with it: the Owner changes the
	// router, and says so first.
	// Public services come in through the router afterwards when the lab
	// is at home with neither an edge nor the relay.
	throughRouter := !lab.OnInternet() && lab.Public.Edge == "" && !lab.Public.Relay
	if c := req.Cross; c != nil {
		throughRouter = c.Network == config.NetworkHome && c.Edge == "" && !c.Relay
	}
	routerTo := ""
	if throughRouter {
		services, err := state.LoadServices(lab)
		if err != nil {
			return switched, err
		}
		if hosts := manager.PublicHosts(lab, services); len(hosts) > 0 {
			where := next.Name + "'s address on your home network"
			if host, _, err := net.SplitHostPort(cmp.Or(endpoint, next.Dial)); err == nil {
				where += " (" + host + ")"
				routerTo = host
			} else {
				routerTo = next.Name
			}
			if !routerOK {
				return switched, fmt.Errorf("your public services (%s) will come in through your router, which has to forward port 443 (and 80) "+
					"to %s once it takes over: until then they'll be unreachable. Run this again with -router-ok to go ahead",
					firstHosts(hosts), where)
			}
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	labName := config.NameAt(labPath, lab)
	hub := &labnet.Hub{StateDir: stateDir, LabName: labName, Self: self, Store: st, Agent: ag, Log: log, Now: time.Now}
	if lab.Domain != "" {
		hub.UI = "https://" + lab.UIHost()
	}
	wgst, err := ag.WireGuardStatus(ctx, agent.WireGuardInterface)
	if err != nil {
		return switched, fmt.Errorf("this server's WireGuard key: %w", err)
	}
	if c := req.Cross; c != nil && c.Network == config.NetworkHome && req.Dials == nil {
		// A server at home taking over can't be reached: it dials every
		// server that isn't at home, where it connects from.
		if req.Dials, err = awayDials(ctx, hub, next.ID); err != nil {
			return switched, err
		}
		if dial == "" {
			return switched, errors.New("say where the new controller will connect to this server (-dial, its public address and WireGuard's port, 51820)")
		}
	}
	if c := req.Cross; c != nil && c.Edge != "" && c.Edge == next.ID {
		return switched, errors.New("the lab's edge has to be another server than the new controller")
	}
	plan, err := hub.PlanHandover(ctx, next.ID, labnet.PlanOptions{Endpoint: endpoint, OldDial: dial, OldKey: wgst.PublicKey, Dials: req.Dials})
	if err != nil {
		return switched, err
	}
	epoch := plan[self.ID].Epoch
	// Its backups on its own disk become a store on it, which the next
	// controller can reach; a drive or another folder stops it here.
	move, err := handover.PlanStoreMove(ctx, lab.Paths, st, self.ID, plan[self.ID].Addr.String())
	if err != nil && req.Leaving {
		say("This server's backups on its own drive or folder will stop being the lab's: it's leaving the lab")
		move, err = nil, nil
	}
	if err != nil {
		return switched, err
	}
	ident := labnet.Identity{Dir: labnet.IdentityDir(stateDir)}
	remotes := map[string]*node.Remote{}
	for _, s := range servers {
		addr, err := netip.ParseAddr(s.Addr)
		if err != nil {
			return switched, err
		}
		r, err := node.NewRemote(ident, nodeid.Identity{ID: s.ID, Name: s.Name}, addr, lab, log)
		if err != nil {
			return switched, err
		}
		remotes[s.ID] = r
	}

	// 0. What a controller runs, downloaded on the new one first, so that
	// public services don't wait for it after the switch.
	prepareImages(ctx, remotes[next.ID], next.Name, say)

	// 1. Every server is told, the new controller first.
	say("Handing the lab to %s (epoch %d)", next.Name, epoch)
	told := []string{}
	cancel := func(why error) error {
		for _, id := range told {
			if err := remotes[id].CancelHandover(context.WithoutCancel(ctx)); err != nil {
				say("Couldn't tell %s the hand-over won't happen: %v", remotes[id].ID.Name, err)
			}
		}
		return fmt.Errorf("nothing has changed: %w", why)
	}
	order := []store.Server{next}
	for _, s := range servers {
		if s.ID != next.ID {
			order = append(order, s)
		}
	}
	for _, s := range order {
		h := plan[s.ID]
		if s.ID == next.ID {
			addr, err := netip.ParseAddr(next.Addr)
			if err != nil {
				return false, cancel(err)
			}
			h = labnet.Handover{Epoch: epoch, ControllerID: next.ID, Addr: addr, PrefixBits: m.PrefixBits,
				LabName: labName(), UI: hub.UI, Moved: plan[self.ID].Moved, OldKey: wgst.PublicKey, OldDials: next.Dial != "", Become: true}
		}
		// A server may be restarting (after taking the lab's time zone,
		// say): it gets a little while to answer.
		var err error
		for wait := time.Now().Add(prepareWait); ; time.Sleep(3 * time.Second) {
			var unreachable *url.Error
			if err = remotes[s.ID].PrepareHandover(ctx, h); err == nil || !errors.As(err, &unreachable) || time.Now().After(wait) {
				break
			}
			// A fresh client: one that failed waits before trying again.
			if remotes[s.ID], err = node.NewRemote(ident, remotes[s.ID].ID, remotes[s.ID].Addr, lab, log); err != nil {
				break
			}
		}
		if err != nil {
			return false, cancel(fmt.Errorf("telling %s: %w", s.Name, err))
		}
		told = append(told, s.ID)
		say("Told %s", s.Name)
	}

	// 2. This server's place as one of the lab's servers: its address, its
	// key, and a server's certificate, signed while the lab's
	// certificate authority is still here.
	ca, err := labnet.LoadOrCreateCA(labnet.CADir(stateDir), labName())
	if err != nil {
		return false, cancel(err)
	}
	csr, err := ident.CSR(self.ID)
	if err != nil {
		return false, cancel(err)
	}
	certPEM, cert, err := ca.Issue(csr, self.ID, plan[self.ID].Addr)
	if err != nil {
		return false, cancel(err)
	}
	old := store.Server{ID: self.ID, Name: self.Name, Addr: plan[self.ID].Addr.String(), PublicKey: wgst.PublicKey, Dial: dial,
		CertSerial: labnet.Serial(cert), CertExpires: cert.NotAfter}
	// The recovery key opens this server's backups now, and it will go
	// with the job: a key of its own first, added to each repository the
	// recovery key opens.
	ownKey, err := ownBackupKey(ctx, lab, self.ID, say)
	if err != nil {
		return false, cancel(err)
	}

	// 3. The lab's state, installed on the new controller beside its own.
	say("Copying the lab's state to %s", next.Name)
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(handover.Make(ctx, pw, handover.Source{Paths: lab.Paths, LabFile: labPath, Store: st, Secrets: podman.NewSecrets(),
			Self: self.ID, Next: next.ID, Old: old, Moved: plan[self.ID].Moved, StoreMove: move,
			Note: handover.Note{From: self.Name, To: next.Name, At: time.Now(), Router: routerTo}, Dials: req.Dials, Cross: req.Cross}))
	}()
	if err := remotes[next.ID].SendHandoverBundle(ctx, pr); err != nil {
		pr.CloseWithError(err)
		return false, cancel(fmt.Errorf("%s couldn't take the lab's state: %w", next.Name, err))
	}

	// What this server was, kept until the new controller answers, for
	// taking the job back by hand if it never does.
	before := filepath.Join(labnet.IdentityDir(stateDir), "before-handover")
	if err := os.MkdirAll(before, 0o700); err != nil {
		return false, cancel(err)
	}
	for _, f := range []string{"membership.json", "node.crt"} {
		if data, err := os.ReadFile(filepath.Join(labnet.IdentityDir(stateDir), f)); err == nil {
			fsutil.WritePrivate(filepath.Join(before, f), data)
		}
	}

	// 4. The switch: the others follow, then the new controller takes
	// over, then this server follows it.
	say("Switching")
	switched = true
	for _, s := range order[1:] {
		if err := remotes[s.ID].FollowHandover(ctx); err != nil {
			say("%s didn't answer (%v): it will follow by itself once it has heard nothing for %s", s.Name, err, labnet.FollowSilence)
		}
	}
	if err := remotes[next.ID].FollowHandover(ctx); err != nil {
		// It never took over: this server runs the lab again at once, the
		// others come back by their fallbacks, and the server that didn't
		// take over drops the lab's state it had installed.
		say("%s didn't take over (%v), so this server is running the lab again", next.Name, err)
		if terr := takeBack(ctx, lab, labPath, st, ident, ca, self.ID, before, epoch+1, netip.Addr{}); terr != nil {
			return switched, fmt.Errorf("%s didn't take over (%w), and this server couldn't run the lab again: %w. What it was before is in %s",
				next.Name, err, terr, before)
		}
		handover.SaveNote(ctx, st, handover.Note{From: self.Name, To: next.Name, At: time.Now(), TookBack: true,
			Why: next.Name + " didn't accept the switch", Detail: err.Error()})
		if cerr := remotes[next.ID].CancelHandover(context.WithoutCancel(ctx)); cerr != nil {
			say("Couldn't tell %s the hand-over won't happen: %v", next.Name, cerr)
		}
		return switched, fmt.Errorf("%s didn't take over the lab (%w), so this server runs it again, as before. The other servers will come "+
			"back to it once %s has been silent for %s", next.Name, err, next.Name, labnet.FollowSilence)
	}
	if err := plan[self.ID].SavePending(stateDir); err != nil {
		return switched, err
	}
	if _, err := labnet.Follow(ctx, stateDir, ag); err != nil {
		return switched, err
	}
	if err := ident.Save(certPEM, labnet.CertPEM(ca.Cert)); err != nil {
		return switched, err
	}

	// 5. Once the new controller answers in its epoch, this server drops
	// the lab's state.
	say("Waiting for %s to answer as the lab's controller", next.Name)
	deadline := time.Now().Add(handoverWait)
	err = waitForController(ctx, ident, next.ID, epoch, deadline)
	if err == nil {
		err = confirmController(ctx, ident, next.ID, deadline)
	}
	if err != nil {
		say("%s didn't take over (%v), so this server is running the lab again", next.Name, err)
		if terr := takeBack(ctx, lab, labPath, st, ident, ca, self.ID, before, epoch+1, plan[self.ID].Moved); terr != nil {
			return switched, fmt.Errorf("%s didn't take over (%w), and this server couldn't run the lab again: %w. What it was before is in %s",
				next.Name, err, terr, before)
		}
		handover.SaveNote(ctx, st, handover.Note{From: self.Name, To: next.Name, At: time.Now(), TookBack: true,
			Why: fmt.Sprintf("%s didn't answer as the lab controller within %s", next.Name, handoverWait.Round(time.Minute)), Detail: err.Error()})
		return switched, fmt.Errorf("%s didn't take over the lab within %s (%w), so this server runs it again, as before. The other servers "+
			"will reconnect to it once %s has been silent for %s, and %s will stand down by itself",
			next.Name, handoverWait.Round(time.Minute), err, next.Name, labnet.FollowSilence, next.Name)
	}
	if err := handover.Drop(ctx, lab.Paths, labPath, st, podman.NewSecrets(), ownKey, move); err != nil {
		return switched, fmt.Errorf("removing the lab's state from this server: %w", err)
	}
	os.RemoveAll(before)
	say("Done: %s is the lab's controller now, and this server is one of the lab's servers.", next.Name)
	return switched, nil
}

// waitForController waits for the lab's controller to answer at
// ControllerAddr as id, with a certificate in epoch.
func waitForController(ctx context.Context, ident labnet.Identity, id string, epoch int, deadline time.Time) error {
	conf, err := ident.ClientTLS(id)
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(labnet.ControllerAddr.String(), strconv.Itoa(labnet.Port))
	var last error
	for time.Now().Before(deadline) {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: conf}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			certs := c.(*tls.Conn).ConnectionState().PeerCertificates
			c.Close()
			if e, ok := labnet.ControllerEpoch(certs[0]); ok && e == epoch {
				return nil
			}
			err = fmt.Errorf("it answered, but not as the controller in epoch %d", epoch)
		}
		last = err
		time.Sleep(3 * time.Second)
	}
	return last
}

// ownBackupKey gives the old controller a backup key of its own, added
// to each of its repositories that the recovery key opens (its main backup
// and copies without a key of their own), so that its backups carry on
// once the recovery key has gone with the job. "" without backups.
func ownBackupKey(ctx context.Context, lab config.Lab, selfID string, say func(string, ...any)) (string, error) {
	if _, err := os.Stat(backup.KeyFile(lab.Paths)); err != nil {
		return "", nil
	}
	var repos []*backup.Repo
	if lab.Backup.Repository != "" {
		r, err := newRepo(lab, userLaunch, &cloudBackupKeys{})
		if err != nil {
			return "", err
		}
		repos = append(repos, r)
	}
	for i, c := range copyRepos(lab, userLaunch, &cloudBackupKeys{}) {
		if lab.Backup.Copies[i].KeyFile == "" {
			repos = append(repos, c.Repo)
		}
	}
	if len(repos) == 0 {
		return "", nil
	}
	key, _, err := labnet.NewPassword()
	if err != nil {
		return "", err
	}
	say("Adding a backup key of this server's own to its %d backup repositories", len(repos))
	for _, r := range repos {
		if _, err := r.AddKey(ctx, key, selfID); err != nil {
			return "", fmt.Errorf("adding this server's own key to its backups at %s: %w", r.URL, err)
		}
	}
	return key, nil
}

// firstHosts names a few public names, and how many more.
func firstHosts(hosts []string) string {
	if len(hosts) <= 3 {
		return words.And(hosts)
	}
	return strings.Join(hosts[:3], ", ") + ", and " + words.Count(int64(len(hosts)-3), "more", "more")
}

// standDownIfUnconfirmed stands this controller down if it took the job
// over and the old controller didn't confirm it by the time it was told
// (labnet.TakeBackAfter): the old one has taken the job back, so this one
// drops the lab's state and follows it again. Never two controllers.
func (c *controller) standDownIfUnconfirmed() {
	paths := c.lab.Paths
	_, at, ok := labnet.LoadFallback(paths.StateDir)
	if !ok || at.IsZero() {
		return
	}
	if !sleep.For(c.ctx, time.Until(at)) {
		return
	}
	if _, _, still := labnet.LoadFallback(paths.StateDir); !still {
		return
	}
	c.log.Warn("the old controller didn't confirm this one in time, so it has taken the job back: standing down")
	ctx := context.WithoutCancel(c.ctx)
	if err := handover.Drop(ctx, paths, c.labPath, c.st, podman.NewSecrets(), handover.OwnKey(paths), nil); err != nil {
		c.log.Error("removing the lab's state to stand down", "err", err)
	}
	if _, err := labnet.FollowBack(ctx, paths.StateDir, c.agent); err != nil {
		c.log.Error("following the old controller again", "err", err)
		return
	}
	c.restarts.now()
}

// confirmController tells the new controller it keeps the job, until
// deadline: without it, the new one stands down.
func confirmController(ctx context.Context, ident labnet.Identity, id string, deadline time.Time) error {
	conf, err := ident.ClientTLS(id)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: conf}}
	url := fmt.Sprintf("https://%s%s", net.JoinHostPort(labnet.ControllerAddr.String(), strconv.Itoa(labnet.Port)), labnet.PathConfirm)
	var last error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("it refused the confirmation (%s)", resp.Status)
		}
		last = err
		time.Sleep(3 * time.Second)
	}
	return fmt.Errorf("it couldn't be confirmed: %w", last)
}

// takeBack runs the lab again on this server after the new controller
// didn't take over: its membership as before in the next epoch, so every
// server follows it again (they come back by their fallbacks, the new one
// stands down), and a controller's certificate for it, from the lab's
// certificate authority it still has. Backups at its store that followed
// it to another address go back. Roostack's restart then runs the hub.
func takeBack(ctx context.Context, lab config.Lab, labPath string, st *store.Store, ident labnet.Identity, ca *labnet.CA,
	self, before string, epoch int, moved netip.Addr) error {
	stateDir := lab.Paths.StateDir
	data, err := os.ReadFile(filepath.Join(before, "membership.json"))
	if err != nil {
		return err
	}
	var m labnet.Membership
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	m.Epoch = epoch
	csr, err := ident.CSR(self)
	if err != nil {
		return err
	}
	own := netip.Addr{}
	if m.Addr != labnet.ControllerAddr {
		own = m.Addr
	}
	cert, _, err := ca.IssueController(csr, self, epoch, own)
	if err != nil {
		return err
	}
	if err := ident.Save(cert, labnet.CertPEM(ca.Cert)); err != nil {
		return err
	}
	if err := m.Save(stateDir); err != nil {
		return err
	}
	labnet.ClearPending(stateDir)
	if moved.IsValid() {
		back := func(r string) string { return labnet.ReturnedStore(r, moved) }
		if err := config.Update(labPath, func(l *config.Lab) {
			l.Backup.Repository = back(l.Backup.Repository)
			for i := range l.Backup.Copies {
				l.Backup.Copies[i].Repository = back(l.Backup.Copies[i].Repository)
			}
		}); err != nil {
			return err
		}
		if err := st.RewriteRepositories(ctx, back); err != nil {
			return err
		}
	}
	return os.RemoveAll(before)
}

// crossingOf reads the command line's crossing: nil without -network.
func crossingOf(network, ui, wayIn string) (*handover.Crossing, error) {
	if network == "" {
		return nil, nil
	}
	c := &handover.Crossing{}
	switch network {
	case "home":
		c.Network = config.NetworkHome
	case "internet":
		c.Network = config.NetworkInternet
	default:
		return nil, errors.New("-network is home or internet")
	}
	switch ui {
	case "public":
	case "tunnel":
		c.UITunnelOnly = true
	default:
		return nil, errors.New("-ui is public or tunnel")
	}
	switch {
	case wayIn == "router":
	case wayIn == "relay":
		c.Relay = true
	case strings.HasPrefix(wayIn, "edge:") && len(wayIn) > len("edge:"):
		c.Edge = strings.TrimPrefix(wayIn, "edge:")
	default:
		return nil, errors.New("-way-in is router, edge:<server ID>, or relay")
	}
	return c, nil
}

// awayDials are where a server at home taking over will dial each server
// that isn't at home and dials this controller now: where it connects
// from, with WireGuard's port.
func awayDials(ctx context.Context, hub *labnet.Hub, next string) (map[string]string, error) {
	peers, err := hub.Peers(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for id, p := range peers {
		if id == next || p.Dial != "" || p.Seen == "" {
			continue
		}
		host, _, err := net.SplitHostPort(p.Seen)
		if err != nil {
			continue
		}
		if a, err := netip.ParseAddr(host); err == nil && !a.IsPrivate() && !a.IsLoopback() {
			out[id] = net.JoinHostPort(host, strconv.Itoa(agent.WireGuardPort))
		}
	}
	return out, nil
}

// relayAfterHandover turns Roostack Cloud's relay on or off as a hand-over
// between home and the internet left it to (handover.RelayKey), now that
// this server runs the lab and its link to Cloud: trying again for a
// while if Cloud doesn't answer.
func (c *controller) relayAfterHandover() {
	v, err := c.st.Setting(c.ctx, handover.RelayKey)
	if err != nil || (v != "on" && v != "off") {
		return
	}
	for attempt := 1; attempt <= 30; attempt++ {
		// Part of a replacement's hand-over too, which its pause lets through.
		err := c.mgr.SetRelay(replace.Within(c.ctx), v == "on")
		if err == nil {
			c.log.Info("Roostack Cloud's relay is " + v + ", as the hand-over chose")
			c.st.SetSetting(context.WithoutCancel(c.ctx), handover.RelayKey, "")
			return
		}
		if _, ok := usererr.Message(err); ok {
			c.log.Error("turning Roostack Cloud's relay "+v+" after the hand-over", "err", err)
			c.st.SetSetting(context.WithoutCancel(c.ctx), handover.RelayKey, "")
			return
		}
		if !sleep.For(c.ctx, time.Minute) {
			return
		}
	}
}

// visitorAfterHandover ends the notice after a hand-over once a visitor
// from outside reaches the lab through this server (handover.VisitScan),
// checking Caddy's access log every minute while the notice shows.
func (c *controller) visitorAfterHandover() {
	n, ok := handover.LoadNote(c.ctx, c.st)
	if !ok || !n.Watched() {
		return
	}
	scan := handover.VisitScan{Log: filepath.Join(c.lab.Paths.CaddyLogDir(), "access.log"), Since: n.At}
	for time.Since(n.At) < handover.NoteFor {
		seen, err := scan.Seen()
		if err != nil {
			c.log.Warn("reading Caddy's access log for a visitor from outside", "err", err)
		}
		if seen {
			n.Reached = time.Now()
			if err := handover.SaveNote(context.WithoutCancel(c.ctx), c.st, n); err != nil {
				c.log.Error("saving that a visitor from outside reached the lab", "err", err)
			}
			c.log.Info("a visitor from outside reached the lab through this server, so the hand-over's notice is over")
			return
		}
		if !sleep.For(c.ctx, time.Minute) {
			return
		}
	}
}

// imagesWait is how long a hand-over waits for the new controller to
// download what a controller runs, and imagesEvery how often it asks.
var (
	imagesWait  = 15 * time.Minute
	imagesEvery = 5 * time.Second
)

// prepareImages has the server taking over download Caddy and CrowdSec,
// and waits for it: a server that has never run the lab's public services
// would otherwise download them after the switch while those services
// wait (about 3 minutes, docs/ASSUMPTIONS.md CH17). If it can't, the
// hand-over continues, and the server will download them once it runs
// the lab.
func prepareImages(ctx context.Context, next interface {
	PrepareImages(context.Context) (node.HandoverImages, error)
}, name string, say func(string, ...any)) {
	say("Downloading what %s needs to run the lab's public services (Caddy and CrowdSec), if it hasn't got them", name)
	deadline := time.Now().Add(imagesWait)
	for {
		st, err := next.PrepareImages(ctx)
		switch {
		case err != nil:
			say("%s couldn't download them (%v): it will once it runs the lab, and public services will wait for it", name, err)
			return
		case st.Done && st.Err != "":
			say("%s couldn't download them (%s): it will once it runs the lab, and public services will wait for it", name, st.Err)
			return
		case st.Done:
			return
		case time.Now().After(deadline):
			say("%s is still downloading them after %d minutes: the hand-over will continue, and public services will wait for the download", name, int(imagesWait.Minutes()))
			return
		}
		if !sleep.For(ctx, imagesEvery) {
			return
		}
	}
}
