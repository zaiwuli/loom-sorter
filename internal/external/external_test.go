package external

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/rules"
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
