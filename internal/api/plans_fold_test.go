package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestFoldDateDirsRespectsKeepDaysAndRejectsUnknownFields(t *testing.T) {
	srv, h, mediaRoot, _ := setupTestServer(t)

	now := time.Now().UTC()
	recentDate := now.AddDate(0, 0, -10).Format("2006-01-02")
	oldDate := now.AddDate(0, 0, -45).Format("2006-01-02")

	snap := storage.Snapshot{
		ID:        "snap-fold-test",
		Backend:   "local",
		RootRef:   mediaRoot,
		CreatedAt: now.Format(time.RFC3339),
		Items: []storage.SnapshotItem{
			{ItemID: "i1", StableKey: "k1", Kind: "dir", Depth: 1, Name: recentDate, RelPath: recentDate, BackendRef: storage.BackendRef{Path: mediaRoot + "/" + recentDate}},
			{ItemID: "i2", StableKey: "k2", Kind: "dir", Depth: 1, Name: oldDate, RelPath: oldDate, BackendRef: storage.BackendRef{Path: mediaRoot + "/" + oldDate}},
		},
	}
	if err := srv.store.SaveSnapshot(snap); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	// 1. Unknown legacy field recent_days must return 400
	badRec := doReq(t, h, http.MethodPost, "/api/v1/plans/fold-date-dirs", map[string]any{
		"snapshot_id": snap.ID,
		"config": map[string]any{
			"recent_days": 30,
		},
	})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown field recent_days, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Valid keep_days=30 folds only oldDate (45 days ago), skipping recentDate (10 days ago)
	okRec := doReq(t, h, http.MethodPost, "/api/v1/plans/fold-date-dirs", map[string]any{
		"snapshot_id": snap.ID,
		"config": map[string]any{
			"mode":          "local",
			"keep_days":     30,
			"archive_title": "按月归档",
		},
	})
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", okRec.Code, okRec.Body.String())
	}
	var resp struct {
		Plan storage.PlanRecord `json:"plan"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	moveCount := 0
	for _, op := range resp.Plan.Operations {
		if op.OpType == "move" || op.OpType == "move_rename" {
			moveCount++
			if op.DstName != oldDate {
				t.Fatalf("expected only oldDate %s moved, got %s", oldDate, op.DstName)
			}
		}
	}
	if moveCount != 1 {
		t.Fatalf("expected exactly 1 folded dir move op, got %d (ops=%+v)", moveCount, resp.Plan.Operations)
	}
}
