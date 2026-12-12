package external

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestExportSnapshotAndParseUTF16TreeAndProposal(t *testing.T) {
	rs, _ := rules.ParseYAML(rules.DefaultRuleSetYAML())

	// Build UTF-16LE 115 exported text tree with single root wrapper
	treeText := "|-- 导出根目录\r\n|  |-- 2024-06-01 测试影片.mp4\r\n|  |-- 子目录\r\n|  |  |-- pic.jpg\r\n"
	u16 := utf16.Encode([]rune(treeText))
	var buf bytes.Buffer
	buf.Write([]byte{0xFF, 0xFE}) // UTF-16LE BOM
	for _, r := range u16 {
		_ = binary.Write(&buf, binary.LittleEndian, r)
	}

	snap, err := Parse115ExportTextTree(buf.Bytes(), "cid:100", rs)
	if err != nil {
		t.Fatalf("parse utf16 tree: %v", err)
	}
	// Single root "导出根目录" should be stripped, leaving 3 items
	if len(snap.Items) != 3 {
		t.Fatalf("expected 3 items after stripping single root, got %d: %+v", len(snap.Items), snap.Items)
	}

	// Export with names-hashed + gzip
	analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{})
	gzBytes, err := ExportSnapshot(snap, rs, analysis, "names-hashed", true)
	if err != nil {
		t.Fatalf("export snapshot: %v", err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, _ := io.ReadAll(gr)
	if strings.Contains(string(plain), "测试影片") {
		t.Fatalf("names-hashed redaction leaked original name: %s", string(plain))
	}

	// Import sorter.plan-proposal/v1 referencing snapshot_id + item_id, rejecting traversal & unknown ID
	prop := PlanProposal{
		Schema:     ProposalSchemaV1,
		SnapshotID: snap.ID,
		Entries: []ProposalEntry{
			{ItemID: snap.Items[0].ItemID, Action: "move", Target: "电影/2024", NewName: "clean.mp4"},
			{ItemID: snap.Items[0].ItemID, Action: "move", Target: "../escape", NewName: "bad.mp4"},
			{ItemID: "unknown_id", Action: "move", Target: "电影"},
		},
	}
	rawProp, _ := json.Marshal(prop)
	res, err := ImportProposal(rawProp, snap, "cid:200")
	if err != nil {
		t.Fatalf("import proposal: %v", err)
	}
	if len(res.Rejected) != 2 {
		t.Fatalf("expected 2 rejected entries (traversal + unknown id), got %v", res.Rejected)
	}
	if res.Plan.Stats.SafeMoveOps != 1 {
		t.Fatalf("expected 1 valid move op, got %+v", res.Plan.Stats)
	}
}

func TestParse115ExportTextTreeUTF8PipeAndDuplicateRedaction(t *testing.T) {
	rs, _ := rules.ParseYAML(rules.DefaultRuleSetYAML())

	// UTF-8 box-drawing vertical bar "│  " is 5 bytes (3-byte rune + 2 spaces).
	treeText := "├── RootDir\n│  ├── SubDir\n│  │  ├── secret_clip.mp4\n"
	snap, err := Parse115ExportTextTree([]byte(treeText), "cid:100", rs)
	if err != nil {
		t.Fatalf("parse utf8 tree: %v", err)
	}
	if len(snap.Items) != 2 || snap.Items[0].RelPath != "SubDir" || snap.Items[1].RelPath != "SubDir/secret_clip.mp4" {
		t.Fatalf("unexpected parsed tree items: %+v", snap.Items)
	}

	analysis := analyzer.AnalysisResult{
		Duplicates: []analyzer.DuplicateSummary{{
			ItemID:     snap.Items[1].ItemID,
			RelPath:    "SubDir/secret_clip.mp4",
			SHA1:       "0123456789abcdef0123456789abcdef01234567",
			Size:       1024,
			Scope:      "lib",
			MatchedRef: "/lib/private_match.mp4",
		}},
	}

	for _, mode := range []string{"names-hashed", "structure-only"} {
		raw, err := ExportSnapshot(snap, rs, analysis, mode, false)
		if err != nil {
			t.Fatalf("export %s: %v", mode, err)
		}
		text := string(raw)
		for _, leak := range []string{"secret_clip", "private_match", "0123456789abcdef"} {
			if strings.Contains(text, leak) {
				t.Fatalf("mode %s leaked %q in export: %s", mode, leak, text)
			}
		}
		var doc SnapshotExport
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", mode, err)
		}
		if len(doc.Duplicates) != 1 || doc.Duplicates[0].SHA1 != "" || doc.Duplicates[0].RelPath == "" || doc.Duplicates[0].MatchedRef == "" {
			t.Fatalf("unexpected redacted duplicate for %s: %+v", mode, doc.Duplicates)
		}
	}
}

func TestImportProposalInPlaceRename(t *testing.T) {
	cases := []struct {
		name        string
		backend     string
		libRoot     string
		itemRef     storage.BackendRef
		wantParent  storage.BackendRef
	}{
		{
			name:       "local",
			backend:    "local",
			libRoot:    filepath.FromSlash("/lib"),
			itemRef:    storage.BackendRef{Path: filepath.FromSlash("/lib/sub/old.mp4")},
			wantParent: storage.BackendRef{Path: filepath.FromSlash("/lib/sub")},
		},
		{
			name:       "cd2",
			backend:    "cd2",
			libRoot:    "/media",
			itemRef:    storage.BackendRef{Path: "/media/sub/old.mp4"},
			wantParent: storage.BackendRef{Path: "/media/sub"},
		},
		{
			name:       "p115",
			backend:    "p115",
			libRoot:    "cid:200",
			itemRef:    storage.BackendRef{FID: "f1", ParentCID: "555"},
			wantParent: storage.BackendRef{FID: "555"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := storage.Snapshot{
				ID:      "snap-" + tc.name,
				Backend: tc.backend,
				RootRef: tc.libRoot,
				Items: []storage.SnapshotItem{{
					ItemID:     "it-1",
					RelPath:    "sub/old.mp4",
					Name:       "old.mp4",
					Kind:       "file",
					BackendRef: tc.itemRef,
				}},
			}
			prop := PlanProposal{
				Schema:     ProposalSchemaV1,
				SnapshotID: snap.ID,
				Entries:    []ProposalEntry{{ItemID: "it-1", Action: "rename", NewName: "new.mp4"}},
			}
			raw, _ := json.Marshal(prop)
			res, err := ImportProposal(raw, snap, tc.libRoot)
			if err != nil {
				t.Fatalf("ImportProposal: %v", err)
			}
			if len(res.Plan.Operations) != 1 {
				t.Fatalf("expected 1 op (no mkdir for in-place rename), got %+v", res.Plan.Operations)
			}
			op := res.Plan.Operations[0]
			if op.OpType != "rename" || op.DstName != "new.mp4" || op.DstParentRef != tc.wantParent {
				t.Fatalf("unexpected op: got %+v, want DstParentRef=%+v", op, tc.wantParent)
			}
		})
	}
}
