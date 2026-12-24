package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/web"
)

// A server's own page, for taking the lab over (SPEC.md §10.1,
// "Promotion"; the maintainer's choices of 2026-12-06 and 07): on
// config.SetupPort over HTTPS with the server's own certificate, from
// anywhere it can be reached, and offering to run the lab from here only
// while the server hasn't heard from its controller for
// labnet.SeekSilence and has a replica.

// controllerContact is when this server last heard from its controller
// (its assignment fetched, or a call from it).
type controllerContact struct {
	mu    sync.Mutex
	heard time.Time
	api   *node.Server
}

func (c *controllerContact) Heard() {
	c.mu.Lock()
	c.heard = time.Now()
	c.mu.Unlock()
}

// last is when it last heard from it, either way.
func (c *controllerContact) last() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return later(c.heard, c.api.Heard())
}

// promoteTries is how many wrong Owner's sign-ins an hour the page takes,
// each with the lab's recovery key. A wrong recovery key doesn't count: it's
// 256 random bits, so nobody can guess it, and counting it would let anyone
// who finds the page use the hour's tries up.
const promoteTries = 10

// promotePause slows wrong tries down, as signing in does.
const promotePause = 2 * time.Second

// pagePromoter is a server's side of taking over from its page.
type pagePromoter struct {
	lab     config.Lab
	labPath string
	st      *store.Store
	local   *node.Local
	contact *controllerContact
	restart func()
	log     *slog.Logger
	pause   time.Duration // promotePause

	// turn is held by the try being checked: tries take turns, and the
	// others wait. failed is when wrong sign-ins were tried this hour,
	// guarded by it.
	turn   chan struct{}
	failed []time.Time
}

func newPagePromoter(lab config.Lab, labPath string, st *store.Store, local *node.Local, contact *controllerContact,
	restart func(), log *slog.Logger) *pagePromoter {
	return &pagePromoter{lab: lab, labPath: labPath, st: st, local: local, contact: contact, restart: restart, log: log,
		pause: promotePause, turn: make(chan struct{}, 1)}
}

func (p *pagePromoter) PromoteState(ctx context.Context) web.PromoteState {
	since := p.contact.last()
	st := web.PromoteState{Since: since, Silent: time.Since(since) > labnet.SeekSilence, Controller: p.local.ControllerName()}
	if info, has, err := p.local.ReplicaInfo(ctx); err == nil && has {
		st.Replica = info.Made
	}
	return st
}

func (p *pagePromoter) Promote(ctx context.Context, req web.PromoteRequest) error {
	tried, err := p.try(ctx, req)
	if err != nil {
		if msg, ok := usererr.Message(err); ok && tried {
			// What was typed stays out of the log; the reason and where
			// the try came from show the Owner if someone is guessing.
			p.log.Warn("a try at taking the lab over from this server's page was refused", "reason", msg, "from", req.From)
			time.Sleep(p.pause) // not in its turn, so the next try needn't wait for it
		}
		return err
	}
	p.log.Info("this server runs the lab now, taken over from its page")
	go func() {
		time.Sleep(2 * time.Second) // the page answers first
		p.restart()
	}()
	return nil
}

// try takes the lab over in its turn; tried says it got as far as checking
// what was typed.
func (p *pagePromoter) try(ctx context.Context, req web.PromoteRequest) (tried bool, err error) {
	select {
	case p.turn <- struct{}{}:
		defer func() { <-p.turn }()
	case <-ctx.Done(): // they've gone
		return false, ctx.Err()
	}
	if st := p.PromoteState(ctx); !st.Silent || st.Replica.IsZero() {
		return false, usererr.New("This server can reach the server that runs the lab again, or has no copy of the lab, so it won't take over.")
	}
	cut := time.Now().Add(-time.Hour)
	for len(p.failed) > 0 && p.failed[0].Before(cut) {
		p.failed = p.failed[1:]
	}
	if len(p.failed) >= promoteTries {
		p.log.Warn("a try at taking the lab over from this server's page was refused: too many wrong tries this hour",
			"from", req.From)
		return false, usererr.New("Too many wrong tries: wait an hour, then try again.")
	}
	err = promoteWith(context.WithoutCancel(ctx), p.lab, p.labPath, p.st, promoteAnswers{RecoveryKey: req.RecoveryKey,
		Owner: &ownerSignIn{Username: req.Username, Password: req.Password, Code: req.Code}}, func(format string, args ...any) {
		p.log.Info(fmt.Sprintf(format, args...))
	})
	if errors.Is(err, errWrongOwner) {
		p.failed = append(p.failed, time.Now())
		p.log.Warn("the recovery key was right, but the Owner's sign-in was wrong", "from", req.From,
			"tries_this_hour", len(p.failed), "allowed", promoteTries)
	}
	return true, err
}

// serveServerPage serves a server's own page over HTTPS on
// config.SetupPort, until ctx ends.
func serveServerPage(ctx context.Context, lab config.Lab, page http.Handler, addrs []netip.Addr, log *slog.Logger) {
	cert, _, err := web.ServerPageCert(lab.Paths, addrs, time.Now())
	if err != nil {
		log.Error("this server's page's certificate", "err", err)
		return
	}
	srv := &http.Server{Addr: fmt.Sprintf(":%d", config.SetupPort), Handler: page, ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("this server's page over HTTPS", "err", err)
	}
}
