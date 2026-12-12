package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/manager"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/replace"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/store"
)

// Replicas of the lab's state (SPEC.md §10.1, "Promotion"; the
// maintainer's choices of 2026-12-06): hourly, the controller makes its
// bundle of the lab's state, sealed with the recovery key
// (handover.MakeReplica), and sends it to each of the lab's other servers
// whose replica isn't the same already. A lab with no recovery key yet
// (backups not set up) has nothing to seal with, and none is sent.

// replicaEvery is how often the controller looks.
const replicaEvery = time.Hour

// replicaRetry is how soon to try again when a server couldn't be reached
// or didn't take its replica.
const replicaRetry = 5 * time.Minute

// sendReplicas runs the controller's replica job until ctx ends.
func sendReplicas(ctx context.Context, lab config.Lab, labPath string, st *store.Store, mgr *manager.Manager, self string, wg wireGuardReader, log *slog.Logger) {
	for {
		missed, err := sendReplicasOnce(ctx, lab, labPath, st, mgr, self, wg, log)
		if err != nil {
			log.Warn("sending the lab's replicas", "err", err)
		}
		// A server that couldn't be reached (such as one still restarting
		// after a hand-over, or every server just after this one started)
		// gets another try soon rather than in an hour.
		wait := replicaEvery
		if missed {
			wait = replicaRetry
		}
		if !sleep.For(ctx, wait) {
			return
		}
	}
}

// wireGuardReader reads a WireGuard interface (roostack-agent).
type wireGuardReader interface {
	WireGuardStatus(ctx context.Context, iface string) (agent.WireGuardStatus, error)
}

func sendReplicasOnce(ctx context.Context, lab config.Lab, labPath string, st *store.Store, mgr *manager.Manager, self string, wg wireGuardReader, log *slog.Logger) (missed bool, err error) {
	key, err := os.ReadFile(backup.KeyFile(lab.Paths))
	if err != nil || strings.TrimSpace(string(key)) == "" {
		return false, nil // no recovery key yet: it's made with the first backup
	}
	// Not while the lab's state is changing hands.
	if p, ok, _ := replace.Load(ctx, st); ok && p.Running() && p.Now == replace.StepHandover {
		return true, nil
	}
	servers, err := mgr.Servers()
	if err != nil {
		return true, err
	}
	var targets []node.ReplicaKeeper
	var names []string
	for _, s := range servers {
		if s.This {
			continue
		}
		if !s.Reachable {
			missed = true
			continue
		}
		if k := node.Capability(mgr.NodeByID(s.ID), node.Node.Replica); k != nil {
			targets, names = append(targets, k), append(names, s.Name)
		}
	}
	if len(targets) == 0 {
		return missed, nil
	}
	m, _, err := labnet.LoadMembership(lab.Paths.StateDir)
	if err != nil {
		return true, err
	}
	// This server's record as one of the lab's servers, for the one
	// promoted from a replica to list it.
	wgst, err := wg.WireGuardStatus(ctx, agent.WireGuardInterface)
	if err != nil {
		return true, err
	}
	own := store.Server{ID: lab.NodeID, Name: self, Addr: lab.OverlayAddr, PublicKey: wgst.PublicKey}
	sealed, sum, err := handover.MakeReplica(ctx, handover.Source{Paths: lab.Paths, LabFile: labPath, Store: st,
		Secrets: podman.NewSecrets(), Self: lab.NodeID, Old: own}, string(key))
	if err != nil {
		return true, err
	}
	info := node.ReplicaInfo{Made: time.Now(), Sum: sum, Controller: lab.NodeID, Epoch: m.Epoch}
	for i, k := range targets {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		have, ok, err := k.ReplicaInfo(cctx)
		if err == nil && ok && have.Sum == sum && have.Epoch == m.Epoch {
			cancel()
			continue
		}
		err = k.SaveReplica(cctx, info, bytes.NewReader(sealed))
		cancel()
		if err != nil {
			log.Warn("sending a replica of the lab's state", "server", names[i], "err", err)
			missed = true
			continue
		}
		log.Info("sent a replica of the lab's state", "server", names[i], "bytes", len(sealed))
	}
	return missed, nil
}
