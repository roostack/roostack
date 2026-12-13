package web

import (
	"context"
	"errors"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"time"

	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/usererr"
)

// NodePage is the web page of a server that's part of a lab (a node): it
// has no UI of its own, so its address says which lab it belongs to and
// where to manage it (SPEC.md §10.2). While the server hasn't heard from
// its controller for a while, it also offers to run the lab from here,
// from the server's replica (SPEC.md §10.1, "Promotion"; the maintainer's
// choices of 2026-12-06), when p is set.
func NodePage(name, labName, ui string, fenced func() *backup.Fence, p NodePromoter) (http.Handler, error) {
	t, err := template.New("layout.html").Funcs(templateFuncs()).ParseFS(templateFS,
		"templates/layout.html", "templates/components.html", "templates/parts.html", "templates/node-home.html")
	if err != nil {
		return nil, err
	}
	static, _ := fs.Sub(staticFS, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(static)))
	render := func(w http.ResponseWriter, r *http.Request, status int, extra map[string]any) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data := map[string]any{"Name": name, "Lab": labName, "UI": ui, "Now": time.Now()}
		if fenced != nil {
			data["Fenced"] = fenced()
		}
		data["Promote"] = PromoteState{}
		if p != nil {
			data["Promote"] = p.PromoteState(r.Context())
		}
		for k, v := range extra {
			data[k] = v
		}
		w.WriteHeader(status)
		t.Execute(w, data)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { render(w, r, http.StatusOK, nil) })
	mux.HandleFunc("POST /promote", func(w http.ResponseWriter, r *http.Request) {
		if p == nil {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		from, _, _ := net.SplitHostPort(r.RemoteAddr)
		req := PromoteRequest{RecoveryKey: r.FormValue("recovery_key"), Username: r.FormValue("username"),
			Password: r.FormValue("password"), Code: r.FormValue("code"), From: from}
		if r.FormValue("gone") == "" {
			render(w, r, http.StatusBadRequest, map[string]any{"Error": "Tick that the server that ran the lab won't come back, or that you've turned it off.",
				"Username": req.Username})
			return
		}
		if err := p.Promote(r.Context(), req); err != nil {
			msg, ok := usererr.Message(err)
			if !ok {
				msg = "Roostack couldn't take over here: " + err.Error()
			}
			render(w, r, http.StatusBadRequest, map[string]any{"Error": msg, "Username": req.Username})
			return
		}
		render(w, r, http.StatusOK, map[string]any{"Promoted": true})
	})
	mux.Handle("/", http.RedirectHandler("/", http.StatusSeeOther))
	return securityHeaders(mux), nil
}

// NodePromoter is a server's side of taking the lab over (cmd/roostack).
type NodePromoter interface {
	// PromoteState says whether the server may take over now.
	PromoteState(ctx context.Context) PromoteState
	// Promote makes the server the lab's controller from its replica
	// (usererr for what the Owner can fix), then restarts Roostack.
	Promote(ctx context.Context, req PromoteRequest) error
}

// PromoteState is what a server's page says about taking the lab over.
type PromoteState struct {
	// Silent: the server hasn't heard from its controller for a while
	// (since Since), so it offers to take over. Controller is its name.
	Silent     bool
	Since      time.Time
	Controller string
	// Replica is when the server's copy of the lab was made (zero: it has
	// none, so it can't take over).
	Replica time.Time
}

// PromoteRequest is what the Owner typed to take over.
type PromoteRequest struct {
	RecoveryKey, Username, Password, Code string
	// From is the address the try came from, for the server's log.
	From string
}

// ErrPromoteNotNow: the server can't take over now (its controller
// answers, or it has no replica).
var ErrPromoteNotNow = errors.New("this server can't take over the lab now")
