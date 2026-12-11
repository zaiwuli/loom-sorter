package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type mockLoom115 struct {
	lastFilesPriority string
	lastSecret        string
	renameCalled      bool
	moveCalled        bool
	circuitErr        bool
}

func (m *mockLoom115) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/link/p115/files", func(w http.ResponseWriter, r *http.Request) {
		m.lastFilesPriority = r.URL.Query().Get("priority")
		m.lastSecret = r.Header.Get("X-Link-Secret")
		if m.circuitErr {
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]any{
				"code": "REMOTE_CIRCUIT_OPEN", "step": "WAF", "uncertain": false, "message": "REMOTE_CIRCUIT_OPEN (WAF)",
			}})
			return
		}
		cid := r.URL.Query().Get("cid")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"files": []map[string]any{
				{"fid": "f1", "cid": cid, "name": "movie(1).mp4", "size": 1024, "pickcode": "pc1", "is_dir": false, "sha1": "abc", "mod_time": 1700000000},
			},
			"next_offset": nil,
			"breadcrumbs": []map[string]any{{"cid": "0", "name": "根"}, {"cid": cid, "name": "目录"}},
		})
	})
	mux.HandleFunc("POST /api/v1/link/p115/move", func(w http.ResponseWriter, r *http.Request) {
		m.moveCalled = true
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/link/p115/rename", func(w http.ResponseWriter, r *http.Request) {
		m.renameCalled = true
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
	if len(entries) != 1 || entries[0].BackendRef.FID != "f1" || entries[0].BackendRef.ParentCID != "100" || entries[0].SHA1 != "ABC" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
	if len(bcs) != 2 || bcs[1].CID != "100" {
		t.Fatalf("unexpected breadcrumbs: %+v", bcs)
	}
	if mock.lastFilesPriority != "interactive" {
		t.Fatalf("ListDirWithBreadcrumbs must use interactive priority, got %q", mock.lastFilesPriority)
	}
	if mock.lastSecret != "sekrit" {
		t.Fatalf("link secret header not sent, got %q", mock.lastSecret)
	}

	if _, err := be.ListDir(context.Background(), storage.BackendRef{FID: "100"}); err != nil {
		t.Fatal(err)
	}
	if mock.lastFilesPriority != "task" {
		t.Fatalf("ListDir must use task priority, got %q", mock.lastFilesPriority)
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
	if !mock.moveCalled || !mock.renameCalled {
		t.Fatalf("expected move+rename calls, move=%v rename=%v", mock.moveCalled, mock.renameCalled)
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
	if strings.Contains(ref.FID, " ") {
		t.Fatalf("bad ref %q", ref.FID)
	}
}
