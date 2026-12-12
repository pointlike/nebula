package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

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

// A peer owns its running attempts across brief socket outages. Lease expiry
// removes the peer; a replacement with the same name inherits no offers.
func (h *Hub) allowArchive(agent, attempt, method, digest string) bool {
	if agent == "" || attempt == "" || digest == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.peers[agent]
	if p == nil || !p.registered {
		return false
	}
	o := p.pending[attempt]
	if o == nil || !o.started || o.stopping || o.faulted {
		return false
	}
	if method == http.MethodGet {
		return digest == o.archives.input
	}
	if method == http.MethodPut && o.archives.upload {
		// Each attempt produces at most one tree. Reserve it before reading
		// the body so parallel requests cannot publish additional objects.
		o.archives.upload = false
		return true
	}
	return false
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
		digest := r.PathValue("digest")
		if !h.allowArchive(r.Header.Get(agentHeader), r.Header.Get(attemptHeader), r.Method, digest) {
			http.Error(w, "artifact access denied", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet {
			f, err := store.Archive(digest)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			io.Copy(w, f)
			return
		}
		ref := artifact.Ref{Kind: "tree", Digest: digest, Size: r.ContentLength}
		if err := store.Receive(r.Context(), ref, r.Body); err != nil {
			http.Error(w, "invalid archive", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *Agent) transfer(ctx context.Context, attempt string, ref artifact.Ref, upload bool) error {
	var body io.Reader
	method := http.MethodGet
	if upload {
		f, err := a.Store.Archive(ref.Digest)
		if err != nil {
			return err
		}
		defer f.Close()
		body, method = f, http.MethodPut
	} else if a.Store.Verify(ctx, ref) == nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, method, a.Server+"/api/artifacts/"+url.PathEscape(ref.Digest), body)
	if err != nil {
		return err
	}
	if upload {
		req.ContentLength = ref.Size
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set(agentHeader, a.Info.ID)
	req.Header.Set(attemptHeader, attempt)
	resp, err := agentClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("artifact %s: HTTP %d", method, resp.StatusCode)
	}
	if upload {
		return nil
	}
	return a.Store.Receive(ctx, ref, resp.Body)
}
