package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
)

// A server's replica of the lab's state (SPEC.md §10.1, "Promotion";
// handover.MakeReplica): the controller sends it, sealed with the recovery
// key, which this server hasn't got, at most hourly when the lab's state
// has changed. The Owner opens it with the recovery key to run the lab
// from this server once the controller is gone for good.

// ReplicaInfo describes a replica: when the controller made it, the
// checksum of the bundle in it, which controller (in which epoch), and
// its size sealed.
type ReplicaInfo struct {
	Made       time.Time `json:"made"`
	Sum        string    `json:"sum"`
	Controller string    `json:"controller"`
	Epoch      int       `json:"epoch"`
	Size       int64     `json:"size"`
}

// ReplicaKeeper keeps this server's replica.
type ReplicaKeeper interface {
	// SaveReplica keeps a new sealed replica in place of the one before.
	SaveReplica(ctx context.Context, info ReplicaInfo, sealed io.Reader) error
	// ReplicaInfo describes the replica kept, if any.
	ReplicaInfo(ctx context.Context) (ReplicaInfo, bool, error)
}

// Replica is this server, which keeps a replica of the lab's state.
func (n *Local) Replica() ReplicaKeeper { return n }

// Replica asks the server to keep a replica.
func (r *Remote) Replica() ReplicaKeeper { return r }

// ReplicaFiles are where a server keeps its sealed replica and what it
// knows of it, in its state folder.
func ReplicaFiles(stateDir string) (sealed, info string) {
	dir := filepath.Join(stateDir, "replica")
	return filepath.Join(dir, "lab.sealed"), filepath.Join(dir, "lab.json")
}

func (n *Local) SaveReplica(ctx context.Context, info ReplicaInfo, sealed io.Reader) error {
	file, infoFile := ReplicaFiles(n.Lab.Paths.StateDir)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	size, err := io.Copy(f, io.LimitReader(sealed, handover.MaxReplica+1))
	if err == nil && size > handover.MaxReplica {
		err = fmt.Errorf("a copy of the lab may be at most %d MB", handover.MaxReplica>>20)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, file)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	info.Size = size
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return fsutil.WritePrivate(infoFile, data)
}

func (n *Local) ReplicaInfo(context.Context) (ReplicaInfo, bool, error) {
	file, infoFile := ReplicaFiles(n.Lab.Paths.StateDir)
	data, err := os.ReadFile(infoFile)
	if errors.Is(err, os.ErrNotExist) {
		return ReplicaInfo{}, false, nil
	}
	if err != nil {
		return ReplicaInfo{}, false, err
	}
	var info ReplicaInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return ReplicaInfo{}, false, err
	}
	if _, err := os.Stat(file); err != nil {
		return ReplicaInfo{}, false, nil
	}
	return info, true, nil
}

const replicaPath = "/v1/replica"

func (r *Remote) SaveReplica(ctx context.Context, info ReplicaInfo, sealed io.Reader) error {
	q := url.Values{"made": {strconv.FormatInt(info.Made.Unix(), 10)}, "sum": {info.Sum}, "controller": {info.Controller},
		"epoch": {strconv.Itoa(info.Epoch)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.URL+replicaPath+"?"+q.Encode(), sealed)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := r.streamClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return wireError(labnet.DecodeResponse(resp, nil))
}

// replicaReply is a replica's description on the wire.
type replicaReply struct {
	Info ReplicaInfo `json:"info"`
	Has  bool        `json:"has"`
}

func (r *Remote) ReplicaInfo(ctx context.Context) (ReplicaInfo, bool, error) {
	var out replicaReply
	err := r.call(ctx, http.MethodGet, replicaPath, nil, &out)
	return out.Info, out.Has, err
}

// replicaRoutes serves ReplicaKeeper on the lab API; the sealed replica
// goes straight on mux.
func (s *Server) replicaRoutes(mux *http.ServeMux, handle handleFunc) {
	keeper := offered(s.Node.Replica)
	mux.HandleFunc("PUT "+replicaPath, func(w http.ResponseWriter, r *http.Request) {
		if !s.fromController(w, r) {
			return
		}
		k, ok := keeper()
		if !ok {
			writeErr(w, ErrNotFound)
			return
		}
		q := r.URL.Query()
		made, err := strconv.ParseInt(q.Get("made"), 10, 64)
		epoch, eerr := strconv.Atoi(q.Get("epoch"))
		if err != nil || eerr != nil {
			writeErr(w, errors.New("a replica needs when it was made and its epoch"))
			return
		}
		info := ReplicaInfo{Made: time.Unix(made, 0), Sum: q.Get("sum"), Controller: q.Get("controller"), Epoch: epoch}
		if err := k.SaveReplica(r.Context(), info, r.Body); err != nil {
			writeErr(w, err)
			return
		}
		labnet.WriteJSON(w, http.StatusOK, okReply{true})
	})
	capRoute(handle, keeper)("GET "+replicaPath, func(k ReplicaKeeper, r *http.Request) (any, error) {
		info, has, err := k.ReplicaInfo(r.Context())
		return replicaReply{info, has}, err
	})
}

// Successor is one of the lab's other servers, as a server would look for
// a controller promoted from a replica: its ID and name, its key on
// Roostack's network, and where this server can reach it (host:port; it
// listens there once it runs the lab).
type Successor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Key      string `json:"key"`
	Endpoint string `json:"endpoint"`
}

// Successors are the lab's other servers this one would look for a
// promoted controller among, from its latest assignment.
func (n *Local) Successors() []Successor {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.assignment.Successors)
}

// LinkKeys are the keys of this server's direct links to other servers,
// from its latest assignment: peers on its link that aren't the hub.
func (n *Local) LinkKeys() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.assignment.Links == nil {
		return nil
	}
	var out []string
	for _, p := range n.assignment.Links.Peers {
		out = append(out, p.PublicKey)
	}
	return out
}

// ControllerName is the name of the server that runs the lab, from this
// server's latest assignment ("" if unknown).
func (n *Local) ControllerName() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.assignment.Lab.ControllerName
}
