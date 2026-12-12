package cluster

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"

	"nebula/internal/artifact"
)

func usesArchives(handler string) bool {
	return handler == "exec" || handler == "workspace.exec" || handler == "workspace.snapshot"
}

type treeInput struct{ Input *artifact.Ref }

func (in treeInput) digest() string {
	if ref := in.Input; ref != nil && ref.Kind == "tree" && ref.Size >= 0 {
		return ref.Digest
	}
	return ""
}

// InputDigest is a placement hint. Avoid decoding output lists on the
// scheduler path, which also runs for commands that never leave this host.
func InputDigest(handler string, input json.RawMessage) string {
	var in treeInput
	if !usesArchives(handler) || json.Unmarshal(input, &in) != nil {
		return ""
	}
	return in.digest()
}

type archiveGrant struct {
	input  string
	upload bool
	output *archiveWrite
}

// Derive access from the assigned command, never an agent's description of it.
func grantArchives(handler string, input json.RawMessage) archiveGrant {
	if !usesArchives(handler) {
		return archiveGrant{}
	}
	var build struct {
		treeInput
		Outputs, Paths []string
	}
	if json.Unmarshal(input, &build) != nil {
		return archiveGrant{}
	}
	return archiveGrant{
		input: build.digest(),
		upload: handler == "exec" && len(build.Outputs) > 0 ||
			handler == "workspace.snapshot" && len(build.Paths) > 0,
	}
}

// The control and relay paths share one authenticated route. Only the
// coordinator creates, completes or aborts an upload. A retry may replace an
// interrupted upload but cannot change the reserved digest or size.
const (
	transferHeader = "X-Nebula-Transfer"
	sizeHeader     = "X-Nebula-Size"
)

type archiveWrite struct {
	ref     artifact.Ref
	mu      sync.Mutex
	staging *artifact.Upload
	done    bool
}

// A peer owns its running attempts across brief socket outages. Lease expiry
// removes the peer; a replacement with the same name inherits no offers.
func (h *Hub) allowArchive(r *http.Request, ref artifact.Ref) (*archiveWrite, bool) {
	agent, attempt := r.Header.Get(agentHeader), r.Header.Get(attemptHeader)
	if agent == "" || attempt == "" || ref.Digest == "" {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.peers[agent]
	if p == nil || !p.registered {
		return nil, false
	}
	o := p.pending[attempt]
	if o == nil || !o.started || o.stopping || o.faulted {
		return nil, false
	}
	g := &o.archives
	if r.Method == http.MethodGet {
		return nil, ref.Digest == g.input
	}
	if !g.upload {
		return nil, false
	}
	if g.output == nil {
		g.output = &archiveWrite{ref: ref}
	} else if g.output.ref != ref || r.Header.Get(transferHeader) == "" {
		return nil, false
	}
	return g.output, true
}

// Archives expects the caller to authenticate X-Nebula-Agent and hold the
// store lock. Never hold the hub lock across archive or network I/O.
func (h *Hub) Archives(store *artifact.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodPut {
			http.Error(w, "GET or PUT required", http.StatusMethodNotAllowed)
			return
		}
		if !h.current() {
			http.Error(w, "coordinator unavailable", http.StatusServiceUnavailable)
			return
		}
		mode := r.Header.Get(transferHeader)
		ref := artifact.Ref{Kind: "tree", Digest: r.PathValue("digest"), Size: r.ContentLength}
		if r.Method == http.MethodPut && mode != "" {
			n, err := strconv.ParseInt(r.Header.Get(sizeHeader), 10, 64)
			if err != nil || n < 0 {
				http.Error(w, "invalid archive size", http.StatusBadRequest)
				return
			}
			ref.Size = n
		}
		out, ok := h.allowArchive(r, ref)
		if !ok {
			http.Error(w, "artifact access denied", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet {
			if mode == "direct" && store.Remote() {
				target, err := store.DownloadURL(ref.Digest)
				if err != nil {
					http.NotFound(w, r)
					return
				}
				sendGrant(w, []string{target})
				return
			}
			f, err := store.ArchiveContext(r.Context(), ref.Digest)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			io.Copy(w, f)
			return
		}

		if !out.mu.TryLock() {
			http.Error(w, "upload busy", http.StatusConflict)
			return
		}
		defer out.mu.Unlock()
		if out.done {
			w.Header().Set(transferHeader, "complete")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		switch {
		case mode == "begin" && !store.Remote():
			w.Header().Set(transferHeader, "relay")
			w.WriteHeader(http.StatusNoContent)
			return
		case mode == "" || mode == "relay" && !store.Remote():
			if err := store.Receive(r.Context(), ref, r.Body); err != nil {
				http.Error(w, "invalid archive", http.StatusBadRequest)
				return
			}
		case mode == "begin":
			out.abort()
			u, targets, err := store.BeginUpload(r.Context(), ref)
			if err != nil {
				uploadFailure(w, err)
				return
			}
			out.staging = u
			// Issuing many part grants can outlive the offer or term.
			if current, ok := h.allowArchive(r, ref); !ok || current != out || !h.current() {
				out.abort()
				http.Error(w, "upload revoked", http.StatusForbidden)
				return
			}
			if err := sendGrant(w, targets); err != nil {
				out.abort()
			}
			return
		case mode == "commit":
			if out.staging == nil {
				// A newly adopted attempt needs a fresh staging upload.
				http.Error(w, "restart upload", http.StatusConflict)
				return
			}
			u := out.staging
			out.staging = nil
			var tags []string
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&tags); err != nil {
				u.Abort()
				http.Error(w, "invalid upload", http.StatusBadRequest)
				return
			}
			if current, ok := h.allowArchive(r, ref); !ok || current != out || !h.current() {
				u.Abort()
				http.Error(w, "upload revoked", http.StatusForbidden)
				return
			}
			if err := u.Commit(r.Context(), tags); err != nil {
				uploadFailure(w, err)
				return
			}
		case mode == "abort":
			out.abort()
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			http.Error(w, "unsupported transfer", http.StatusBadRequest)
			return
		}
		out.done = true
		w.WriteHeader(http.StatusNoContent)
	}
}

func uploadFailure(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	if artifact.Interrupted(err) {
		code = http.StatusBadGateway
	}
	http.Error(w, "upload failed", code)
}

func (out *archiveWrite) abort() {
	if out.staging != nil {
		out.staging.Abort()
		out.staging = nil
	}
}

func sendGrant(w http.ResponseWriter, targets []string) error {
	w.Header().Set(transferHeader, "direct")
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(targets)
}
