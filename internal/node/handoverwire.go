package node

import (
	"context"
	"io"
	"net/http"

	"roostack.cloud/roostack/internal/labnet"
)

// Handing the lab to another controller on the lab API
// (docs/CONTROLLER-HANDOVER-PLAN.md): the controller tells each server
// about the hand-over first, then tells it to follow.

const (
	handoverPath = "/v1/handover"
	followPath   = "/v1/handover/follow"
	bundlePath   = "/v1/handover/bundle"
	imagesPath   = "/v1/handover/images"
)

// HandoverImages is how the download of what a controller runs (Caddy and
// CrowdSec) is going on the server taking the job over: Done once it has
// finished, with Err if it didn't work.
type HandoverImages struct {
	Done bool   `json:"done"`
	Err  string `json:"err,omitempty"`
}

// PrepareImages starts the download, if it hasn't started, and says how
// it's going: the controller asks again until it's done, so that public
// services don't wait for it after the switch.
func (r *Remote) PrepareImages(ctx context.Context) (HandoverImages, error) {
	var out HandoverImages
	err := r.call(ctx, http.MethodPost, imagesPath, struct{}{}, &out)
	return out, err
}

// PrepareHandover tells the server who the next controller will be and
// how to reach it. Nothing changes on the server until Follow.
func (r *Remote) PrepareHandover(ctx context.Context, h labnet.Handover) error {
	return r.call(ctx, http.MethodPost, handoverPath, h, nil)
}

// FollowHandover tells the server to follow the next controller now: it
// answers first, then changes its link to the hub and restarts.
func (r *Remote) FollowHandover(ctx context.Context) error {
	return r.call(ctx, http.MethodPost, followPath, struct{}{}, nil)
}

// SendHandoverBundle sends the lab's state to the server taking the job
// over (package handover), which installs it beside its own before the
// switch.
func (r *Remote) SendHandoverBundle(ctx context.Context, bundle io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.URL+bundlePath, bundle)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := r.streamClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return wireError(labnet.DecodeResponse(resp, nil))
}

// CancelHandover tells the server the hand-over won't happen: it forgets
// it, and the server that was taking over drops the lab's state it had
// installed.
func (r *Remote) CancelHandover(ctx context.Context) error {
	return r.call(ctx, http.MethodDelete, handoverPath, nil, nil)
}

func (s *Server) handoverRoutes(mux *http.ServeMux, handle handleFunc) {
	mux.HandleFunc("PUT "+bundlePath, func(w http.ResponseWriter, r *http.Request) {
		if !s.fromController(w, r) {
			return
		}
		if s.HandoverBundle == nil {
			writeErr(w, ErrNotFound)
			return
		}
		if err := s.HandoverBundle(r.Context(), r.Body); err != nil {
			writeErr(w, err)
			return
		}
		labnet.WriteJSON(w, http.StatusOK, okReply{true})
	})
	handle("DELETE "+handoverPath, func(r *http.Request) (any, error) {
		if s.CancelHandover == nil {
			return nil, ErrNotFound
		}
		return nil, s.CancelHandover()
	})
	handle("POST "+handoverPath, func(r *http.Request) (any, error) {
		if s.PrepareHandover == nil {
			return nil, ErrNotFound
		}
		h, err := body[labnet.Handover](r)
		if err != nil {
			return nil, err
		}
		return nil, s.PrepareHandover(h)
	})
	handle("POST "+imagesPath, func(r *http.Request) (any, error) {
		if s.PrepareImages == nil {
			return nil, ErrNotFound
		}
		return s.PrepareImages(), nil
	})
	handle("POST "+followPath, func(r *http.Request) (any, error) {
		if s.Follow == nil {
			return nil, ErrNotFound
		}
		return nil, s.Follow()
	})
}
