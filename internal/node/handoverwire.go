package node

import (
	"context"
	"net/http"

	"roostack.cloud/roostack/internal/labnet"
)

// Handing the lab to another controller on the lab API
// (docs/CONTROLLER-HANDOVER-PLAN.md): the controller tells each server
// about the hand-over first, then tells it to follow.

const (
	handoverPath = "/v1/handover"
	followPath   = "/v1/handover/follow"
)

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

func (s *Server) handoverRoutes(handle handleFunc) {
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
	handle("POST "+followPath, func(r *http.Request) (any, error) {
		if s.Follow == nil {
			return nil, ErrNotFound
		}
		return nil, s.Follow()
	})
}
