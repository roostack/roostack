package node

import (
	"context"
	"io"
	"net/http"

	"roostack.cloud/roostack/internal/labnet"
)

// Making a copy of a service's data exact (DataSyncer, datasync.go) on the
// lab API. Lists and names go as streams, since a photo library has more
// files than fit in one JSON body.

// remoteSync is another server's DataSyncer.
type remoteSync struct{ r *Remote }

// stream sends in (nil for none) to a route and copies its answer to out
// (nil for a route with nothing to say).
func (r *Remote) stream(ctx context.Context, method, path string, in io.Reader, out io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, method, r.URL+path, in)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := r.streamClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode != http.StatusOK {
		return wireError(labnet.DecodeResponse(resp, nil))
	}
	_, err = io.Copy(out, resp.Body)
	return err
}

func (d remoteSync) ListFiles(ctx context.Context, service string, dir int, w io.Writer) error {
	return d.r.stream(ctx, http.MethodGet, dataPath(service, "/files", dir), nil, w)
}

func (d remoteSync) StartCopy(ctx context.Context, service string, dir int, list io.Reader) error {
	return d.r.stream(ctx, http.MethodPost, dataPath(service, "/start-copy", dir), list, nil)
}

func (d remoteSync) CompareData(ctx context.Context, service string, dir int, list io.Reader, names io.Writer) error {
	return d.r.stream(ctx, http.MethodPost, dataPath(service, "/compare", dir), list, names)
}

func (d remoteSync) ExportFiles(ctx context.Context, service string, dir int, names io.Reader, w io.Writer) error {
	return d.r.stream(ctx, http.MethodPost, dataPath(service, "/export", dir), names, w)
}

// syncRoutes serves DataSyncer on the lab API. An error after an answer has
// started can only cut it short, which each reader notices.
func (s *Server) syncRoutes(mux *http.ServeMux) {
	stream := streamRoute(s, mux, func() (DataSyncer, bool) {
		d, ok := s.Node.Mover().(DataSyncer)
		return d, ok
	})
	octets := func(w http.ResponseWriter) { w.Header().Set("Content-Type", "application/octet-stream") }
	stream("GET /v1/services/{service}/data/files", func(w http.ResponseWriter, r *http.Request, d DataSyncer) error {
		octets(w)
		return d.ListFiles(r.Context(), svcOf(r), dirOf(r), w)
	})
	stream("POST /v1/services/{service}/data/start-copy", func(w http.ResponseWriter, r *http.Request, d DataSyncer) error {
		if err := d.StartCopy(r.Context(), svcOf(r), dirOf(r), r.Body); err != nil {
			return err
		}
		labnet.WriteJSON(w, http.StatusOK, okReply{true})
		return nil
	})
	stream("POST /v1/services/{service}/data/compare", func(w http.ResponseWriter, r *http.Request, d DataSyncer) error {
		octets(w)
		return d.CompareData(r.Context(), svcOf(r), dirOf(r), r.Body, w)
	})
	stream("POST /v1/services/{service}/data/export", func(w http.ResponseWriter, r *http.Request, d DataSyncer) error {
		w.Header().Set("Content-Type", "application/x-tar")
		return d.ExportFiles(r.Context(), svcOf(r), dirOf(r), r.Body, w)
	})
}
