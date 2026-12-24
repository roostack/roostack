package main

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/manager"
)

// A restart waits until nothing is being done to a service, then lets
// nothing new begin; past its limit, it restarts all the same.
func TestRestartWaitsForWork(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := &manager.Manager{}
	done, ok := mgr.BeginLoading("immich")
	if !ok {
		t.Fatal("nothing else has it")
	}
	waited := make(chan bool, 1)
	go func() { waited <- waitForWork(mgr, time.Minute, time.Millisecond, log) }()
	select {
	case <-waited:
		t.Fatal("it didn't wait")
	case <-time.After(50 * time.Millisecond):
	}
	done()
	if !<-waited {
		t.Error("the work finished within the limit")
	}
	if _, ok := mgr.BeginLoading("immich"); ok {
		t.Error("something new began just before the restart")
	}

	mgr = &manager.Manager{}
	if _, ok := mgr.BeginLoading("immich"); !ok {
		t.Fatal("nothing else has it")
	}
	if waitForWork(mgr, 10*time.Millisecond, time.Millisecond, log) {
		t.Error("past its limit, it should say that the work goes on")
	}
}
