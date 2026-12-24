package node

import (
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/nodeid"
)

// statusNode answers with the apply status it's given.
type statusNode struct {
	*fakeNode
	st ApplyStatus
}

func (s *statusNode) Status() ApplyStatus { return s.st }

// remoteOf serves n on the lab API, and returns the controller's side.
func remoteOf(t *testing.T, n Node) (*Remote, *Server) {
	t.Helper()
	ctrl, nodeID, lab := servers(t)
	api := &Server{Node: n, ControllerID: "n-0000000001"}
	srv := httptest.NewUnstartedServer(api.Handler())
	srv.TLS, _ = nodeID.ServerTLS()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	r, err := NewRemote(ctrl, nodeid.Identity{ID: "n-0000000002", Name: "vps"}, netip.MustParseAddr("100.96.0.2"), lab,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r.URL = srv.URL
	return r, api
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The controller hears whose an apply's errors are.
func TestApplyErrorsByServiceReachTheController(t *testing.T) {
	immich, server := "roostack-immich-app.service didn't start", errors.New("applying the firewall: exit status 1")
	for _, c := range []struct {
		name          string
		st            ApplyStatus
		immich, other string
	}{
		{"one service's", ApplyStatus{LastErr: errors.New(immich), ServiceErrs: map[string]string{"immich": immich}}, immich, ""},
		{"the server's too", ApplyStatus{LastErr: errors.Join(server, errors.New(immich)), ServerErr: server,
			ServiceErrs: map[string]string{"immich": immich}}, immich, server.Error()},
		{"only the server's", ApplyStatus{LastErr: server, ServerErr: server}, server.Error(), server.Error()},
		{"an older Roostack's", ApplyStatus{LastErr: server}, server.Error(), server.Error()},
		{"none", ApplyStatus{}, "", ""},
	} {
		c.st.Finished = true
		r, _ := remoteOf(t, &statusNode{fakeNode: &fakeNode{}, st: c.st})
		st := r.Status()
		if errText(st.LastErr) != errText(c.st.LastErr) {
			t.Errorf("%s: last error %v", c.name, st.LastErr)
		}
		if got := errText(st.ErrFor("immich")); got != c.immich {
			t.Errorf("%s: for Immich %q, want %q", c.name, got, c.immich)
		}
		if got := errText(st.ErrFor("forgejo")); got != c.other {
			t.Errorf("%s: for Forgejo %q, want %q", c.name, got, c.other)
		}
	}
}

// Versions go up even when the controller's clock goes back, or the server
// has one from a controller whose clock was ahead: it would ignore an older
// assignment, and the wait for it would take the old one for the change.
func TestAssignmentVersionsGoUp(t *testing.T) {
	fn := &fakeNode{applied: make(chan Assignment, 1)}
	fn.healthy.Store(true)
	r, api := remoteOf(t, fn)
	ahead := time.Now().Add(24 * time.Hour).UnixNano()
	if err := api.Take(WireAssignment{Version: ahead, Reason: "an earlier controller"}); err != nil {
		t.Fatal(err)
	}
	<-fn.applied
	apply := func(domain string) bool {
		r.Apply(Assignment{Lab: LabContext{Domain: domain}})
		select {
		case a := <-fn.applied:
			if st := r.Status(); a.Version != st.Newest || a.Version <= ahead {
				t.Errorf("%s: applied version %d, newest %d, before %d", domain, a.Version, st.Newest, ahead)
			}
			return true
		case <-time.After(time.Second):
			return false
		}
	}
	// Before it has heard from the server, it can't know: ignored.
	if apply("one.example.com") {
		t.Fatal("an older version was applied")
	}
	r.fetchStatus()
	if !apply("one.example.com") {
		t.Error("the same assignment, ignored before, wasn't sent again")
	}
	if !apply("two.example.com") {
		t.Error("a change wasn't applied")
	}
}

// Applying the current assignment again, overtaken by a newer one, applies
// the newer.
func TestReapplyDoesNotGoBack(t *testing.T) {
	n := &Local{status: ApplyStatus{Running: true}} // so nothing starts
	n.Apply(Assignment{Glances: "old"})
	old := n.assignment
	n.Apply(Assignment{Glances: "new"})
	n.Apply(old)
	n.nowWG.Wait()
	if n.assignment.Glances != "new" || n.Status().Newest != 2 {
		t.Errorf("went back to %q, version %d", n.assignment.Glances, n.Status().Newest)
	}
}
