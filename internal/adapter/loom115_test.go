package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type mockLoom115 struct {
	mu                sync.Mutex
	lastFilesPriority string
	lastSecret        string
	renameCalled      bool
	moveCalled        bool
	circuitErr        bool
	ensureParents     []string
	writeContentType  string
}

func (m *mockLoom115) snapshot() (prio, secret string, moved, renamed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastFilesPriority, m.lastSecret, m.moveCalled, m.renameCalled
}

func (m *mockLoom115) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/link/p115/files", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.lastFilesPriority = r.URL.Query().Get("priority")
		m.lastSecret = r.Header.Get("X-Link-Secret")
		m.mu.Unlock()
		if m.circuitErr {
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]any{
				"code": "REMOTE_CIRCUIT_OPEN", "step": "WAF", "uncertain": false, "message": "REMOTE_CIRCUIT_OPEN (WAF)",
			}})
			return
		}
		cid := r.URL.Query().Get("cid")
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		var files []map[string]any
		var next any
		if offset == 0 {
			files = []map[string]any{
				{"fid": "f1", "cid": cid, "name": "movie(1).mp4", "size": 1024, "pickcode": "pc1", "is_dir": false, "sha1": "abc", "mod_time": 1700000000},
			}
			next = 1
		} else {
			files = []map[string]any{
				{"fid": "f2", "cid": cid, "name": "second.mp4", "size": 2048, "pickcode": "pc2", "is_dir": false, "sha1": "def", "mod_time": 1700000001},
			}
			next = nil
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          true,
			"files":       files,
			"next_offset": next,
			"breadcrumbs": []map[string]any{{"cid": "0", "name": "根"}, {"cid": cid, "name": "目录"}},
		})
	})
	mux.HandleFunc("POST /api/v1/link/p115/move", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.moveCalled = true
		m.writeContentType = r.Header.Get("Content-Type")
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/link/p115/rename", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.renameCalled = true
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/link/p115/delete", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/link/p115/ensure-folder", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ParentCID string `json:"parent_cid"`
			Name      string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		m.ensureParents = append(m.ensureParents, body.ParentCID)
		m.writeContentType = r.Header.Get("Content-Type")
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "cid": "cid-" + body.Name})
	})
	return mux
}

func TestLoom115ListDirMapsAndPriority(t *testing.T) {
	mock := &mockLoom115{}
	ts := httptest.NewServer(mock.handler())
	defer ts.Close()

	be := NewCloud115Backend(ts.URL, "sekrit")
	entries, bcs, err := be.ListDirWithBreadcrumbs(context.Background(), storage.BackendRef{FID: "100"})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].BackendRef.FID != "f1" || entries[1].BackendRef.FID != "f2" || entries[0].BackendRef.ParentCID != "100" || entries[0].SHA1 != "ABC" {
		t.Fatalf("expected paginated entries f1+f2, got %+v", entries)
	}
	if len(bcs) != 2 || bcs[1].CID != "100" {
		t.Fatalf("unexpected breadcrumbs: %+v", bcs)
	}
	prio, secret, _, _ := mock.snapshot()
	if prio != "interactive" {
		t.Fatalf("ListDirWithBreadcrumbs must use interactive priority, got %q", prio)
	}
	if secret != "sekrit" {
		t.Fatalf("link secret header not sent, got %q", secret)
	}

	if _, err := be.ListDir(context.Background(), storage.BackendRef{FID: "100"}); err != nil {
		t.Fatal(err)
	}
	prio, _, _, _ = mock.snapshot()
	if prio != "task" {
		t.Fatalf("ListDir must use task priority, got %q", prio)
	}
}

func TestLoom115MoveRenameReadback(t *testing.T) {
	mock := &mockLoom115{}
	ts := httptest.NewServer(mock.handler())
	defer ts.Close()
	be := NewCloud115Backend(ts.URL, "sekrit")

	res, err := be.MoveRename(context.Background(),
		storage.BackendRef{FID: "f1", ParentCID: "100"},
		storage.BackendRef{FID: "200"},
		"movie.mp4")
	if err != nil {
		t.Fatal(err)
	}
	_, _, moved, renamed := mock.snapshot()
	if !moved || !renamed {
		t.Fatalf("expected move+rename calls, move=%v rename=%v", moved, renamed)
	}
	// Mock listing returns "movie(1).mp4" for the readback Stat -> remote renamed.
	if !res.RemoteRenamed {
		t.Fatalf("expected RemoteRenamed=true when readback name differs, got %+v", res)
	}
	if res.Actual.Name != "movie(1).mp4" || res.Actual.Parent != "fid:200" {
		t.Fatalf("unexpected actual: %+v", res.Actual)
	}
}

func TestLoom115ErrorMappingAndUncertainWrite(t *testing.T) {
	mock := &mockLoom115{circuitErr: true}
	ts := httptest.NewServer(mock.handler())
	be := NewCloud115Backend(ts.URL, "sekrit")

	_, err := be.ListDir(context.Background(), storage.BackendRef{FID: "100"})
	var aErr *AdapterError
	if !errors.As(err, &aErr) || aErr.Code != "REMOTE_CIRCUIT_OPEN" || aErr.Step != "WAF" {
		t.Fatalf("expected preserved circuit AdapterError, got %T %+v", err, err)
	}
	if !IsFatalRiskError(err) {
		t.Fatalf("circuit error must be fatal-risk")
	}
	ts.Close()

	// Network failure on a write must surface as Uncertain (rollback semantics).
	_, err = be.MoveRename(context.Background(),
		storage.BackendRef{FID: "f1", ParentCID: "100"},
		storage.BackendRef{FID: "200"}, "")
	if !errors.As(err, &aErr) || !aErr.Uncertain {
		t.Fatalf("expected Uncertain AdapterError on write transport failure, got %T %+v", err, err)
	}
}

// TestLoom115InvalidRemoteResponseStaysUncertain pins the cross-repo code
// contract: INVALID_REMOTE_RESPONSE (legacy Loom) and REMOTE_RESPONSE_INVALID
// (current Loom) describe possibly-applied writes and must NOT be downgraded
// to certain by the INVALID_ prefixdefinite-rejection rule.
func TestLoom115InvalidRemoteResponseStaysUncertain(t *testing.T) {
	for _, code := range []string{"INVALID_REMOTE_RESPONSE", "REMOTE_RESPONSE_INVALID"} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]any{
				"code": code, "uncertain": true, "message": "bad response",
			}})
		}))
		be := NewCloud115Backend(ts.URL, "sekrit")
		_, err := be.MoveRename(context.Background(),
			storage.BackendRef{FID: "f1", ParentCID: "100"},
			storage.BackendRef{FID: "200"}, "")
		ts.Close()
		var aErr *AdapterError
		if !errors.As(err, &aErr) {
			t.Fatalf("%s: expected AdapterError, got %T %+v", code, err, err)
		}
		if aErr.Code != code || !aErr.Uncertain {
			t.Fatalf("%s: Uncertain must be preserved, got %+v", code, aErr)
		}
	}
}

func TestLoom115EnsureDirSegments(t *testing.T) {
	mock := &mockLoom115{}
	ts := httptest.NewServer(mock.handler())
	defer ts.Close()
	be := NewCloud115Backend(ts.URL, "sekrit")

	ref, err := be.EnsureDir(context.Background(), storage.BackendRef{FID: "0"}, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	if ref.FID != "cid-b" {
		t.Fatalf("expected cid-b from chained ensure-folder, got %q", ref.FID)
	}
	mock.mu.Lock()
	parents := append([]string(nil), mock.ensureParents...)
	ct := mock.writeContentType
	mock.mu.Unlock()
	if len(parents) != 2 || parents[0] != "0" || parents[1] != "cid-a" {
		t.Fatalf("expected parent chain [0 cid-a], got %v", parents)
	}
	if !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("write must send JSON content type, got %q", ct)
	}
	if strings.Contains(ref.FID, " ") {
		t.Fatalf("bad ref %q", ref.FID)
	}
}
