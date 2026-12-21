package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/caddy"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/sso"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/web"
)

// How often a node fetches its assignment: until it has one, then as a
// fallback to the controller sending it (SPEC.md §10.3).
const (
	pullRetry = 30 * time.Second
	pullEvery = 15 * time.Minute
)

// serveNode runs a server that another server (the controller) manages
// (SPEC.md §10.3): it serves the lab API over Roostack's network, and no UI.
// Its backups' Roostack Cloud keys come through the controller (cloudKeys).
func serveNode(ctx context.Context, lab config.Lab, labPath string, st *store.Store, local *node.Local, ag *agent.Client, restart func(),
	cloudKeys *cloudBackupKeys, log *slog.Logger) error {
	m, _, err := labnet.LoadMembership(lab.Paths.StateDir)
	if err != nil {
		return err
	}
	log.Info("running as a node", "id", local.ID.ID, "name", local.ID.Name, "addr", m.Addr, "controller", m.ControllerID)
	saved := filepath.Join(labnet.IdentityDir(lab.Paths.StateDir), "assignment.json")
	api := &node.Server{Node: local, ControllerID: m.ControllerID, Saved: func(w node.WireAssignment) {
		data, _ := json.Marshal(w)
		fsutil.WritePrivate(saved, data)
	}}
	contact := &controllerContact{api: api, heard: time.Now()}
	// Removed from the lab: after replying (the reply needs WireGuard),
	// drop the network and restart as a lab of its own.
	api.Leave = func() {
		go func() {
			time.Sleep(time.Second)
			log.Info("leaving the lab", "controller", m.ControllerID)
			if err := labnet.Leave(context.Background(), lab.Paths.StateDir, ag); err != nil {
				log.Error("leaving the lab", "err", err)
			}
			restart()
		}()
	}
	// Handing the lab to another controller: kept until the switch, then
	// followed after the reply has gone (the reply needs the old link).
	api.PrepareHandover = func(h labnet.Handover) error {
		if err := h.SavePending(lab.Paths.StateDir); err != nil {
			return err
		}
		log.Info("the lab will be handed to another controller", "controller", h.ControllerID, "epoch", h.Epoch)
		return nil
	}
	// What a controller runs that a server may not have yet, downloaded
	// before a hand-over to it so that public services don't wait for it
	// after the switch (about 3 minutes for CrowdSec, docs/ASSUMPTIONS.md
	// CH17). Once started, it runs to the end; asking again says how it went.
	var images struct {
		sync.Mutex
		started bool
		status  node.HandoverImages
	}
	api.PrepareImages = func() node.HandoverImages {
		images.Lock()
		defer images.Unlock()
		if !images.started || (images.status.Done && images.status.Err != "") {
			images.started, images.status = true, node.HandoverImages{}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
				defer cancel()
				var errs []error
				for _, image := range []string{generate.CaddyImage, generate.CrowdSecImage} {
					if local.Reconciler.Pull == nil {
						break
					}
					if err := local.Reconciler.Pull(ctx, image, io.Discard); err != nil {
						errs = append(errs, err)
					}
				}
				images.Lock()
				defer images.Unlock()
				images.status.Done = true
				if err := errors.Join(errs...); err != nil {
					images.status.Err = err.Error()
					log.Warn("downloading what the lab's controller runs, before a hand-over to this server", "err", err)
				} else {
					log.Info("downloaded what the lab's controller runs, before a hand-over to this server")
				}
			}()
		}
		return images.status
	}
	staged := filepath.Join(labnet.IdentityDir(lab.Paths.StateDir), "handover-bundle")
	installed := filepath.Join(labnet.IdentityDir(lab.Paths.StateDir), "handover-installed")
	api.Follow = func() error {
		h, ok, err := labnet.LoadPending(lab.Paths.StateDir)
		if err != nil {
			return err
		} else if !ok {
			return errors.New("this server hasn't been told about a hand-over")
		}
		if h.Become {
			if _, err := os.Stat(installed); err != nil {
				return errors.New("this server hasn't installed the lab's state yet")
			}
			if err := labnet.Become(context.Background(), lab.Paths.StateDir, local.ID.ID, ag); err != nil {
				return err
			}
			os.Remove(installed)
			// Its own backup key stays aside until the old controller
			// confirms it (handover.OwnKeyFile): standing down puts it back.
			log.Info("this server is the lab's controller now", "epoch", h.Epoch)
			go func() {
				time.Sleep(time.Second)
				restart()
			}()
			return nil
		}
		go func() {
			time.Sleep(time.Second)
			followHandover(context.Background(), lab, st, ag, restart, log)
		}()
		return nil
	}
	// The lab's state, installed beside this server's own before the
	// switch, so that one that doesn't install stops the hand-over with
	// nothing changed.
	api.HandoverBundle = func(ctx context.Context, bundle io.Reader) error {
		h, ok, err := labnet.LoadPending(lab.Paths.StateDir)
		if err != nil {
			return err
		}
		if !ok || !h.Become {
			return errors.New("this server isn't taking the lab's controller's job over")
		}
		os.RemoveAll(staged)
		if err := handover.Stage(bundle, staged); err != nil {
			os.RemoveAll(staged)
			return err
		}
		if err := handover.Install(ctx, staged, lab.Paths, labPath, st, podman.NewSecrets()); err != nil {
			os.RemoveAll(staged)
			// Whatever got in place goes again.
			if derr := handover.Drop(context.Background(), lab.Paths, labPath, st, podman.NewSecrets(), handover.OwnKey(lab.Paths), nil); derr != nil {
				log.Error("removing the lab's state after a failed install", "err", derr)
			}
			return fmt.Errorf("installing the lab's state: %w", err)
		}
		log.Info("installed the lab's state for the hand-over")
		return fsutil.WritePrivate(installed, []byte(time.Now().UTC().Format(time.RFC3339)))
	}
	api.CancelHandover = func() error {
		h, ok, err := labnet.LoadPending(lab.Paths.StateDir)
		if err != nil || !ok {
			return err
		}
		if h.Become {
			os.RemoveAll(staged)
			if _, err := os.Stat(installed); err == nil {
				if err := handover.Drop(context.Background(), lab.Paths, labPath, st, podman.NewSecrets(), handover.OwnKey(lab.Paths), nil); err != nil {
					return fmt.Errorf("removing the lab's state: %w", err)
				}
				os.Remove(installed)
			}
		}
		log.Info("the hand-over to another controller won't happen")
		return labnet.ClearPending(lab.Paths.StateDir)
	}
	api.Rename = func(name string) error {
		id := local.ID
		id.Name = name
		return id.Save(lab.Paths.StateDir)
	}
	// Keep running the last assignment while the controller is away.
	if data, err := os.ReadFile(saved); err == nil {
		var w node.WireAssignment
		if err := json.Unmarshal(data, &w); err == nil {
			w.Reason = "Roostack started (after a restart or an update)"
			if err := api.Take(w); err != nil {
				log.Error("applying the saved assignment", "err", err)
			}
		}
	}
	go pullAssignments(ctx, lab, m, api, contact, func() { followHandover(context.Background(), lab, st, ag, restart, log) }, func() {
		h, _, _ := labnet.LoadFallback(lab.Paths.StateDir)
		ok, err := labnet.FollowBack(context.Background(), lab.Paths.StateDir, ag)
		if err != nil {
			log.Error("coming back to the lab's old controller", "err", err)
			return
		}
		if ok {
			if h.Returned.IsValid() {
				st.RewriteRepositories(context.Background(), func(r string) string { return labnet.ReturnedStore(r, h.Returned) })
			}
			log.Info("the new controller never answered, so this server is following the old one again")
			restart()
		}
	}, func() { seekController(context.Background(), lab, local, ag, restart, log) }, log)
	// Offering storage for other labs: their requests go to the controller.
	go serveGuestAPI(ctx, local, m, labnet.Identity{Dir: labnet.IdentityDir(lab.Paths.StateDir)}, log)
	// Its Caddy's walls, serving directly, ask the controller's sign-in
	// page, and its DNS challenges, serving at home, are set by the
	// controller.
	go serveWallRelay(ctx, lab, m, labnet.Identity{Dir: labnet.IdentityDir(lab.Paths.StateDir)}, local.WallMemoryOn, log)
	go serveChallengeRelay(ctx, lab, m, labnet.Identity{Dir: labnet.IdentityDir(lab.Paths.StateDir)}, log)
	// Renew this server's lab certificate before it expires.
	labID := labnet.Identity{Dir: labnet.IdentityDir(lab.Paths.StateDir)}
	go labnet.KeepRenewed(ctx, labID, local.ID.ID, labnet.RenewFromController(labnet.ControllerURL(m), m.ControllerID, labID), log)
	// Roostack Cloud backup's keys, for this server's folder only, through
	// the controller (which asks Cloud).
	cloudKeys.set(labnet.StorageKeysFromController(labnet.ControllerURL(m), m.ControllerID, labID))

	// Its own web address says which lab it's part of, and where to manage
	// it (SPEC.md §10.2).
	fenced := func() *backup.Fence {
		v, _ := local.State.Setting(context.Background(), backup.FenceKey)
		return backup.ParseFence(v)
	}
	promoter := &pagePromoter{lab: lab, labPath: labPath, st: st, local: local, contact: contact, restart: restart, log: log}
	if page, err := web.NodePage(local.ID.Name, m.LabName, m.UI, fenced, promoter); err == nil {
		// Over HTTPS from other computers too, for taking the lab over.
		var addrs []netip.Addr
		for _, a := range labnet.HomeAddresses() {
			if ip, err := netip.ParseAddr(a.IP); err == nil {
				addrs = append(addrs, ip)
			}
		}
		go serveServerPage(ctx, lab, page, addrs, log)
		ui := &http.Server{Addr: fmt.Sprintf("%s:%d", lab.UIBind, lab.UIPort), Handler: page, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			ui.Close()
		}()
		go func() {
			if err := ui.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Warn("this server's page", "err", err)
			}
		}()
	} else {
		log.Error("this server's page", "err", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/", api.Handler())
	labnet.Serve(ctx, lab.Paths.StateDir, mux, log)
	return nil
}

// seekController looks for a controller promoted from a replica among the
// lab's other servers (labnet.Seek), and follows it, restarting Roostack.
func seekController(ctx context.Context, lab config.Lab, local *node.Local, ag *agent.Client, restart func(), log *slog.Logger) {
	var candidates []labnet.Candidate
	for _, s := range local.Successors() {
		candidates = append(candidates, labnet.Candidate{ID: s.ID, Key: s.Key, Endpoint: s.Endpoint})
	}
	if len(candidates) == 0 {
		return
	}
	log.Info("the controller has been silent, so this server is looking for one promoted from a replica")
	ok, err := labnet.Seek(ctx, lab.Paths.StateDir, ag, candidates, local.LinkKeys(), nil)
	if err != nil {
		log.Error("looking for a promoted controller", "err", err)
		return
	}
	if ok {
		log.Info("following a controller promoted from a replica")
		restart()
	}
}

// followHandover follows a pending hand-over to another controller, then
// restarts Roostack so that every part of it takes the new one.
func followHandover(ctx context.Context, lab config.Lab, st *store.Store, ag *agent.Client, restart func(), log *slog.Logger) {
	h, _, _ := labnet.LoadPending(lab.Paths.StateDir)
	ok, err := labnet.Follow(ctx, lab.Paths.StateDir, ag)
	if err != nil {
		log.Error("following the lab's new controller", "err", err)
		return
	}
	if ok && h.Moved.IsValid() {
		// Its backup runs follow the old controller's store, as its
		// lab.yaml did (labnet.Follow).
		if err := st.RewriteRepositories(ctx, func(r string) string { return labnet.MovedStore(r, h.Moved) }); err != nil {
			log.Error("following the old controller's backup store", "err", err)
		}
	}
	if ok {
		log.Info("following the lab's new controller")
		restart()
	}
}

// later is the later of two times.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// pullAssignments fetches the node's assignment from the controller. With
// a pending hand-over, a controller silent for labnet.FollowSilence means
// the switch has happened without this server, so it follows (follow).
func pullAssignments(ctx context.Context, lab config.Lab, m labnet.Membership, api *node.Server, contact *controllerContact,
	follow, followBack, seek func(), log *slog.Logger) {
	tlsConf, err := labnet.Identity{Dir: labnet.IdentityDir(lab.Paths.StateDir)}.ClientTLS(m.ControllerID)
	if err != nil {
		log.Error("reaching the controller", "err", err)
		return
	}
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{TLSClientConfig: tlsConf}}
	heard, sought := time.Now(), time.Time{}
	for {
		wait := pullEvery
		if err := pull(ctx, client, m, api); err != nil {
			log.Warn("fetching this server's assignment", "err", err)
			wait = pullRetry
			silent := time.Since(later(heard, api.Heard())) > labnet.FollowSilence
			if _, pending, _ := labnet.LoadPending(lab.Paths.StateDir); pending && silent {
				follow()
			} else if _, standDown, back := labnet.LoadFallback(lab.Paths.StateDir); back && standDown.IsZero() && silent {
				// The controller it followed after a hand-over has been
				// silent since: it never took over, and the old one has
				// taken the job back.
				followBack()
			} else if silent && time.Since(later(heard, api.Heard())) > labnet.SeekSilence && time.Since(sought) > labnet.SeekSilence {
				// No hand-over: the controller may be gone, and another
				// server promoted from its replica.
				sought = time.Now()
				seek()
			}
		} else {
			heard = time.Now()
			contact.Heard()
		}
		if !sleep.For(ctx, wait) {
			return
		}
	}
}

func pull(ctx context.Context, client *http.Client, m labnet.Membership, api *node.Server) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.ControllerURL()+"/v1/assignment", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var w node.WireAssignment
	if err := labnet.DecodeResponse(resp, &w); err != nil {
		return err
	}
	if w.Version == 0 {
		return errors.New("empty assignment")
	}
	return api.Take(w)
}

// serveGuestAPI forwards other labs' requests (joining, usage) from the
// guests' link to the controller, which keeps their records, while this
// server offers storage for others (it follows the assignment).
func serveGuestAPI(ctx context.Context, local *node.Local, m labnet.Membership, id labnet.Identity, log *slog.Logger) {
	tlsConf, err := id.ClientTLS(m.ControllerID)
	if err != nil {
		log.Error("forwarding other labs' requests", "err", err)
		return
	}
	target, _ := url.Parse(labnet.ControllerURL(m))
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = "/v1/guest-api" + pr.In.URL.Path
			pr.Out.URL.RawPath = ""
		},
		Transport: &http.Transport{TLSClientConfig: tlsConf},
	}
	mux := http.NewServeMux()
	mux.Handle("POST /v1/guest/join", proxy)
	mux.Handle("GET /v1/guest/usage", proxy)
	for {
		if addr := local.GuestAddr(); addr != "" {
			if ln, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(labnet.GuestAPIPort))); err == nil {
				serveWhile(ctx, ln, mux, func() bool { return local.GuestAddr() == addr }, log)
			}
		}
		if !sleep.For(ctx, 10*time.Second) {
			return
		}
	}
}

// serveWallRelay passes this server's Caddy's walls on to the controller's
// sign-in page (SPEC.md §5.2, §10.5), on the sign-in listener's address,
// where the controller's Caddy asks its own: the check for each request to
// a walled service it serves directly, and the sign-in's hand-off on the
// service's address. The controller answers only for this server's own
// walled services. Its own Caddy alone reaches the listener, as Roostack's
// pages' (docs/ASSUMPTIONS.md V1b). While it can't reach the controller,
// the checks let in the people the sign-in page said yes to in the last 24
// hours, if memory says so (node.WallMemory).
func serveWallRelay(ctx context.Context, lab config.Lab, m labnet.Membership, id labnet.Identity, memory func() bool, log *slog.Logger) {
	tlsConf, err := id.ClientTLS(m.ControllerID)
	if err != nil {
		log.Error("passing walled services' sign-ins on", "err", err)
		return
	}
	target, _ := url.Parse(labnet.ControllerURL(m))
	// A short dial timeout: while the controller can't be reached, the
	// first check falls back to the wall's memory after it rather than
	// after the system's two minutes.
	transport := &http.Transport{
		TLSClientConfig:       tlsConf,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: 10 * time.Second,
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = labnet.PathWall + pr.In.URL.Path
			pr.Out.URL.RawPath = ""
			pr.Out.Header.Set(labnet.WallHostHeader, pr.In.Host)
			// Rewrite drops these, and the check needs the address asked
			// about.
			for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-For"} {
				if v := pr.In.Header.Get(h); v != "" {
					pr.Out.Header.Set(h, v)
				}
			}
		},
		Transport: transport,
	}
	// Any answer from the controller's sign-in check, even a refusal,
	// means it can be reached again.
	probe := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.JoinPath(labnet.PathWall, sso.PathCheck).String(), nil)
		if err != nil {
			return err
		}
		req.Header.Set(labnet.WallHostHeader, "probe.invalid")
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	check := *proxy
	mux := http.NewServeMux()
	mux.Handle("GET "+sso.PathCheck, (&node.WallMemory{On: memory, Log: log, Probe: probe}).Wrap(ctx, &check))
	mux.Handle(caddy.WallCallbackPath+"/", proxy)
	srv := &http.Server{Addr: fmt.Sprintf("%s:%d", lab.UIBind, config.SignInPort), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("passing walled services' sign-ins on", "err", err)
	}
}

// serveChallengeRelay passes this server's Caddy's DNS challenges on to
// the controller (SPEC.md §10.5, "Serving directly"), on its loopback at
// config.ChallengePort: Caddy speaks acme-dns to it (an update naming the
// certificate's name as its subdomain), and the controller sets the record
// through the lab's DNS provider, for this server's own private names
// alone. Its own Caddy alone reaches the listener, as Roostack's pages'.
func serveChallengeRelay(ctx context.Context, lab config.Lab, m labnet.Membership, id labnet.Identity, log *slog.Logger) {
	tlsConf, err := id.ClientTLS(m.ControllerID)
	if err != nil {
		log.Error("passing DNS challenges on", "err", err)
		return
	}
	target, _ := url.Parse(labnet.ControllerURL(m))
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path, pr.Out.URL.RawPath = labnet.PathChallenge, ""
			// acme-dns's login is for the listener alone.
			pr.Out.Header.Del("X-Api-User")
			pr.Out.Header.Del("X-Api-Key")
		},
		Transport: &http.Transport{TLSClientConfig: tlsConf, ResponseHeaderTimeout: time.Minute},
	}
	mux := http.NewServeMux()
	mux.Handle("POST /update", proxy)
	srv := &http.Server{Addr: fmt.Sprintf("%s:%d", lab.UIBind, config.ChallengePort), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("passing DNS challenges on", "err", err)
	}
}

// serveWhile serves on ln until ctx ends or still reports false.
func serveWhile(ctx context.Context, ln net.Listener, h http.Handler, still func() bool, log *slog.Logger) {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan struct{})
	go func() {
		defer srv.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-time.After(10 * time.Second):
				if !still() {
					log.Info("no longer offering storage for others")
					return
				}
			}
		}
	}()
	log.Info("forwarding other labs' requests to the controller", "addr", ln.Addr())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		log.Error("forwarding other labs' requests", "err", err)
	}
	close(done)
}
