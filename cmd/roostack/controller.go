package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"roostack.cloud/roostack/internal/handover"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/cloudapi"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/caddy"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/maintenance"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/public"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/sso"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/web"
)

// The controller's parts that its wiring (serve.go) doesn't need to spell
// out: its lab API, how it opens backup repositories, and its recurring
// jobs.

// controllerAPI is the lab API the controller serves to its servers
// (SPEC.md §10.3): joining, assignments, certificate renewal, guests'
// requests forwarded by the server offering storage for others, and
// Roostack Cloud backup's short-lived keys (storageKeys: nil without
// Cloud), each server getting only its own folder's.
func controllerAPI(paths config.Paths, hub *labnet.Hub, guestHub *labnet.GuestHub, mgr *manager.Manager,
	storageKeys func(ctx context.Context, server string) (cloudapi.StorageKeys, error), wall http.Handler,
	challenge func(ctx context.Context, host, value string) error) http.Handler {
	api := http.NewServeMux()
	api.Handle("POST /v1/join", hub.JoinHandler())
	// The old controller confirms this one after a hand-over, which then
	// keeps the job rather than standing down (standDownIfUnconfirmed).
	api.Handle("POST "+labnet.PathConfirm, hub.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fb, at, ok := labnet.LoadFallback(paths.StateDir)
		if ok && !at.IsZero() {
			if labnet.Caller(r) != fb.ControllerID {
				labnet.WriteError(w, http.StatusForbidden, errors.New("only the old controller confirms a hand-over"))
				return
			}
			if err := labnet.ClearFallback(paths.StateDir); err != nil {
				labnet.WriteError(w, http.StatusInternalServerError, err)
				return
			}
			// Its own backup key, kept in case it stood down, goes.
			os.Remove(handover.OwnKeyFile(paths))
		}
		labnet.WriteJSON(w, http.StatusOK, struct {
			OK bool `json:"ok"`
		}{true})
	})))
	// A server fetches its assignment when it starts (SPEC.md §10.3).
	// Everything else is for servers still in the lab, with the
	// certificate the controller last gave them (revocation, renewal).
	api.Handle("GET /v1/assignment", hub.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, err := mgr.PendingFor(labnet.Caller(r))
		switch {
		case errors.Is(err, manager.ErrPullTooSoon):
			labnet.WriteError(w, http.StatusTooManyRequests, err)
			return
		case err != nil:
			labnet.WriteError(w, http.StatusNotFound, errors.New("no assignment for this server"))
			return
		}
		labnet.WriteJSON(w, http.StatusOK, a)
	})))
	api.Handle("POST /v1/renew", hub.Require(hub.RenewHandler()))
	api.Handle("POST "+labnet.PathStorageKeys, hub.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if storageKeys == nil {
			labnet.WriteError(w, http.StatusNotFound, errors.New("this lab isn't linked to Roostack Cloud"))
			return
		}
		// Only its own folder's (a replacement's may be the old server's),
		// and only while it backs up there.
		folder, ok := mgr.CloudFolder(r.Context(), labnet.Caller(r))
		if !ok {
			labnet.WriteError(w, http.StatusForbidden, errors.New("this server doesn't back up to Roostack Cloud"))
			return
		}
		k, err := storageKeys(r.Context(), folder)
		if err != nil {
			labnet.WriteError(w, http.StatusBadGateway, err)
			return
		}
		labnet.WriteJSON(w, http.StatusOK, k)
	})))
	// A server serving directly asks the sign-in page about its walled
	// services' visitors (SPEC.md §5.2): only its own, for its Caddy's
	// walls, as the controller's Caddy asks for the rest (wallRelay).
	api.Handle(labnet.PathWall+"/", hub.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		walled := mgr.WalledOn(labnet.Caller(r))
		host := public.HostOnly(r.Header.Get(labnet.WallHostHeader))
		path := strings.TrimPrefix(r.URL.Path, labnet.PathWall)
		var ok bool
		switch {
		case path == sso.PathCheck:
			// The service asked about, at the address Caddy asks for.
			svc := r.URL.Query().Get("service")
			ok = svc != "" && walled[public.HostOnly(r.Header.Get("X-Forwarded-Host"))] == svc
		case strings.HasPrefix(path, caddy.WallCallbackPath+"/"):
			ok = walled[host] != ""
		}
		if !ok || host == "" {
			labnet.WriteError(w, http.StatusForbidden, errors.New("not a walled service this server serves"))
			return
		}
		in := r.Clone(r.Context())
		in.Host, in.URL.Path, in.URL.RawPath = host, path, ""
		in.Header.Del(labnet.WallHostHeader)
		wall.ServeHTTP(w, in)
	})))
	// A server serving its private routes at home has its Caddy's DNS
	// challenges set (an acme-dns update, relayed): only for those names.
	api.Handle("POST "+labnet.PathChallenge, hub.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var u labnet.ChallengeUpdate
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&u); err != nil {
			labnet.WriteError(w, http.StatusBadRequest, err)
			return
		}
		if !slices.Contains(mgr.HomeHostsOn(labnet.Caller(r)), u.Subdomain) {
			labnet.WriteError(w, http.StatusForbidden, errors.New("not a name this server serves at home"))
			return
		}
		if err := challenge(r.Context(), u.Subdomain, u.TXT); err != nil {
			labnet.WriteError(w, http.StatusBadGateway, err)
			return
		}
		labnet.WriteJSON(w, http.StatusOK, map[string]string{"txt": u.TXT})
	})))
	// Guests' requests, forwarded by the server offering storage for others.
	guestAPI := http.StripPrefix("/v1/guest-api", guestHub.Handler())
	api.Handle("/v1/guest-api/", hub.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server other labs' backups moved from passes on their usage
		// requests until it leaves, so each hears where they went.
		moved := false
		if mv, ok := mgr.GuestMove(r.Context()); ok && labnet.Caller(r) == mv.From {
			moved = r.Method == http.MethodGet && r.URL.Path == "/v1/guest-api/v1/guest/usage"
		}
		if labnet.Caller(r) != mgr.Guests().GuestServer(r.Context()) && !moved {
			labnet.WriteError(w, http.StatusForbidden, errors.New("this server doesn't offer storage for others"))
			return
		}
		guestAPI.ServeHTTP(w, r)
	})))
	return api
}

// repoOpener opens a backup repository with the recovery key, for the
// controller's work on every server's backups (creating, pruning).
func repoOpener(lab config.Lab) func(url string, env []string) *backup.Repo {
	return func(url string, env []string) *backup.Repo {
		bin, err := exec.LookPath("restic")
		if err != nil {
			bin = "restic"
		}
		repo := &backup.Repo{Bin: bin, URL: url, PasswordFile: backup.KeyFile(lab.Paths), Env: env,
			Hints: backup.Hints(lab.Paths)}
		// A folder (a drive) is written outside Roostack's sandbox, as backups are.
		if strings.HasPrefix(url, "/") {
			repo.Launch = unshared(userLaunch)
		}
		return repo
	}
}

// startControllerJobs runs the controller's recurring work until ctx ends.
func startControllerJobs(ctx context.Context, mgr *manager.Manager, coord *maintenance.Coordinator, st *store.Store, nodeID string, log *slog.Logger) {
	// Backup set-ups that a restart of Roostack cut short are undone.
	go mgr.UndoInterruptedBackupSetUps(ctx)
	// Weekly, the controller removes old backups from every server's
	// repository (servers may only add backups), first removing files
	// there restic can't read, which would stop the prune (quarantine.go),
	// at its own few minutes past the hour (maintenance.Offset).
	go maintenance.Every(ctx,
		func(now time.Time) time.Time {
			return maintenance.NextWeekly(now, maintenance.DefaultMaintenanceOn,
				maintenance.DefaultMaintenanceAt+maintenance.Offset(nodeID))
		},
		func() { coord.Submit(mgr.JunkJob(nil), mgr.PruneJob()) })
	// Nightly, after each server's backup: services whose update policy
	// takes their update (SPEC.md §3.2, §7). At 02:00 itself, before any
	// server's backup starts (each starts within maintenance.Spread), since
	// it waits for backups started after it.
	go maintenance.Every(ctx,
		func(now time.Time) time.Time { return maintenance.NextDaily(now, maintenance.DefaultBackupAt) },
		func() { go mgr.AutoUpdate(ctx, time.Now().Add(-time.Minute)) })
	// Services waiting for their setup: their addresses open once their
	// servers say it has succeeded (SPEC.md §8.1).
	go mgr.WatchSetUps(ctx)
	// Every couple of minutes while a lab storing this one's backups is
	// moving them to a new server of its own, so this lab follows soon.
	go mgr.WatchRemoteMoves(ctx)
	// Hourly, from the start: hear from labs storing this one's backups (a
	// removal, a new name), and delete removed guest labs' backups once
	// their grace ends.
	go func() {
		for {
			// A recovery key change waiting for a backup that couldn't be
			// reached (SPEC.md §6.9) tries again.
			mgr.KeyChanges().ResumeKeyChange()
			mgr.CheckRemotes(ctx)
			// A backup that failed as junk in its repository makes it fail
			// gets that repository checked now, not at the weekly check.
			mgr.CheckForJunk(ctx)
			if err := mgr.Guests().PurgeRemovedGuests(ctx, time.Now()); err != nil {
				log.Error("deleting removed guest labs' backups", "err", err)
			}
			if !sleep.For(ctx, time.Hour) {
				return
			}
		}
	}()
	// Direct links between servers that don't connect fall back to the
	// controller (SPEC.md §10.10).
	go sleep.Every(ctx, time.Minute, func() { mgr.CheckLinks(ctx) })
	go maintenance.Every(ctx, func(now time.Time) time.Time { return now.Add(time.Hour) }, func() {
		// Sessions past their expiry or the idle limit (SPEC.md §5).
		if err := st.DeleteExpiredSessions(ctx, web.IdleLimit(ctx, st)); err != nil {
			log.Error("cleaning sessions", "err", err)
		}
	})
}
