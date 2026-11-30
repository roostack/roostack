package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/store"
)

const controllerUsage = `Usage:
  roostack controller hand-over <server> [-endpoint host:port] [-dial host:port]

Hands the lab's controller's job to another server in the lab
(docs/CONTROLLER-HANDOVER-PLAN.md): it will run Roostack's pages, keep the
lab's settings and people, and be the server the others connect to. This
server will stay in the lab as one of its servers, with its services.

  <server>    the server taking over, by name or ID (Settings → Servers)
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
	if len(args) < 2 || args[0] != "hand-over" {
		fmt.Print(controllerUsage)
		return errors.New("controller: say hand-over and the server")
	}
	fs := flag.NewFlagSet("controller hand-over", flag.ExitOnError)
	labPath := fs.String("lab", config.Default().Paths.LabFile(), "lab config file")
	endpoint := fs.String("endpoint", "", "where the other servers will reach the new controller (host:port)")
	dial := fs.String("dial", "", "where the new controller will connect to this server (host:port)")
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
	return handOver(context.Background(), *labPath, next, *endpoint, *dial, say)
}

// prepareWait is how long a server gets to answer when it's told about
// the hand-over, in case it's restarting.
const prepareWait = 30 * time.Second

// handoverWait is how long the old controller waits for the new one to
// answer in its epoch before it says so and keeps the lab's state.
const handoverWait = 5 * time.Minute

// handOver runs a hand-over on the old controller, with Roostack stopped
// here: every server is told first and the new controller installs the
// lab's state, so that a server that can't be reached or a bundle that
// doesn't install stops it with nothing changed; then the switch, and
// once the new controller answers, this server drops the lab's state.
func handOver(ctx context.Context, labPath, nextArg, endpoint, dial string, say func(string, ...any)) error {
	lab, err := config.Load(labPath)
	if err != nil {
		return err
	}
	stateDir := lab.Paths.StateDir
	m, ok, err := labnet.LoadMembership(stateDir)
	if err != nil {
		return err
	}
	if !ok || m.Role != config.RoleController {
		return errors.New("only the lab's controller can hand it over: run this on the server that runs the lab")
	}
	self, err := nodeid.LoadOrCreate(stateDir)
	if err != nil {
		return err
	}
	st, err := store.Open(lab.Paths.DatabaseFile())
	if err != nil {
		return err
	}
	defer st.Close()
	servers, err := st.Servers(ctx)
	if err != nil {
		return err
	}
	var next store.Server
	for _, s := range servers {
		if s.ID == nextArg || s.Name == nextArg {
			next = s
		}
	}
	if next.ID == "" {
		return fmt.Errorf("%q isn't one of this lab's servers (Settings → Servers lists them)", nextArg)
	}
	ag := agent.NewClient(agent.DefaultSocket)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	labName := config.NameAt(labPath, lab)
	hub := &labnet.Hub{StateDir: stateDir, LabName: labName, Self: self, Store: st, Agent: ag, Log: log, Now: time.Now}
	if lab.Domain != "" {
		hub.UI = "https://" + lab.UIHost()
	}
	plan, err := hub.PlanHandover(ctx, next.ID, endpoint, dial)
	if err != nil {
		return err
	}
	epoch := plan[self.ID].Epoch
	ident := labnet.Identity{Dir: labnet.IdentityDir(stateDir)}
	remotes := map[string]*node.Remote{}
	for _, s := range servers {
		addr, err := netip.ParseAddr(s.Addr)
		if err != nil {
			return err
		}
		r, err := node.NewRemote(ident, nodeid.Identity{ID: s.ID, Name: s.Name}, addr, lab, log)
		if err != nil {
			return err
		}
		remotes[s.ID] = r
	}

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
			h = labnet.Handover{Epoch: epoch, ControllerID: next.ID, Addr: labnet.ControllerAddr, PrefixBits: m.PrefixBits,
				LabName: labName(), UI: hub.UI, Become: true}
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
			return cancel(fmt.Errorf("telling %s: %w", s.Name, err))
		}
		told = append(told, s.ID)
		say("Told %s", s.Name)
	}

	// 2. This server's place as one of the lab's servers: its address, its
	// key, and a server's certificate, signed while the lab's
	// certificate authority is still here.
	wgst, err := ag.WireGuardStatus(ctx, agent.WireGuardInterface)
	if err != nil {
		return cancel(fmt.Errorf("this server's WireGuard key: %w", err))
	}
	ca, err := labnet.LoadOrCreateCA(labnet.CADir(stateDir), labName())
	if err != nil {
		return cancel(err)
	}
	csr, err := ident.CSR(self.ID)
	if err != nil {
		return cancel(err)
	}
	certPEM, cert, err := ca.Issue(csr, self.ID, plan[self.ID].Addr)
	if err != nil {
		return cancel(err)
	}
	old := store.Server{ID: self.ID, Name: self.Name, Addr: plan[self.ID].Addr.String(), PublicKey: wgst.PublicKey, Dial: dial,
		CertSerial: labnet.Serial(cert), CertExpires: cert.NotAfter}

	// 3. The lab's state, installed on the new controller beside its own.
	say("Copying the lab's state to %s", next.Name)
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(handover.Make(ctx, pw, handover.Source{Paths: lab.Paths, LabFile: labPath, Store: st, Secrets: podman.NewSecrets(),
			Self: self.ID, Next: next.ID, Old: old}))
	}()
	if err := remotes[next.ID].SendHandoverBundle(ctx, pr); err != nil {
		pr.CloseWithError(err)
		return cancel(fmt.Errorf("%s couldn't take the lab's state: %w", next.Name, err))
	}

	// What this server was, kept until the new controller answers, for
	// taking the job back by hand if it never does.
	before := filepath.Join(labnet.IdentityDir(stateDir), "before-handover")
	if err := os.MkdirAll(before, 0o700); err != nil {
		return cancel(err)
	}
	for _, f := range []string{"membership.json", "node.crt"} {
		if data, err := os.ReadFile(filepath.Join(labnet.IdentityDir(stateDir), f)); err == nil {
			fsutil.WritePrivate(filepath.Join(before, f), data)
		}
	}

	// 4. The switch: the others follow, then the new controller takes
	// over, then this server follows it.
	say("Switching")
	for _, s := range order[1:] {
		if err := remotes[s.ID].FollowHandover(ctx); err != nil {
			say("%s didn't answer (%v): it will follow by itself once it has heard nothing for %s", s.Name, err, labnet.FollowSilence)
		}
	}
	if err := remotes[next.ID].FollowHandover(ctx); err != nil {
		return fmt.Errorf("%s didn't take over (%w): the lab's state is still here, and the other servers will come back to this one "+
			"only by hand (see %s)", next.Name, err, before)
	}
	if err := plan[self.ID].SavePending(stateDir); err != nil {
		return err
	}
	if _, err := labnet.Follow(ctx, stateDir, ag); err != nil {
		return err
	}
	if err := ident.Save(certPEM, labnet.CertPEM(ca.Cert)); err != nil {
		return err
	}

	// 5. Once the new controller answers in its epoch, this server drops
	// the lab's state.
	say("Waiting for %s to answer as the lab's controller", next.Name)
	if err := waitForController(ctx, ident, next.ID, epoch); err != nil {
		return fmt.Errorf("%s hasn't answered as the lab's controller after %s (%w). The lab's state is still on this server, "+
			"and what it was before is in %s", next.Name, handoverWait, err, before)
	}
	if err := handover.Drop(ctx, lab.Paths, labPath, st, podman.NewSecrets()); err != nil {
		return fmt.Errorf("removing the lab's state from this server: %w", err)
	}
	os.RemoveAll(before)
	say("Done: %s is the lab's controller now, and this server is one of the lab's servers.", next.Name)
	return nil
}

// waitForController waits for the lab's controller to answer at
// ControllerAddr as id, with a certificate in epoch.
func waitForController(ctx context.Context, ident labnet.Identity, id string, epoch int) error {
	conf, err := ident.ClientTLS(id)
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(labnet.ControllerAddr.String(), strconv.Itoa(labnet.Port))
	deadline := time.Now().Add(handoverWait)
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
