package node

import (
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"testing"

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
