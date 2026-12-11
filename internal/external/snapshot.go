package external

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"unicode/utf16"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const SnapshotSchemaV1 = "sorter.snapshot/v1"

// ExportedItem is a redacted or raw snapshot item in sorter.snapshot/v1 (S-EXT-01).
type ExportedItem struct {
	ItemID    string `json:"item_id"`
	RelPath   string `json:"rel_path"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Size      int64  `json:"size,omitempty"`
	Ext       string `json:"ext,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Depth     int    `json:"depth"`
	SHA1      string `json:"sha1,omitempty"`
}

// ExportedYearOverride reports resolved year override scope (root | subdir | keyword).
type ExportedYearOverride struct {
	Scope string `json:"scope"` // root | subdir | keyword
	Ref   string `json:"ref,omitempty"`
	Label string `json:"label,omitempty"`
	Year  int    `json:"year"`
}

// SnapshotExport is the open schema sorter.snapshot/v1 document (S-EXT-01).
type SnapshotExport struct {
	Schema        string                      `json:"schema"`
	ExportedAt    string                      `json:"exported_at"`
	SnapshotID    string                      `json:"snapshot_id"`
	Backend       string                      `json:"backend"`
	Redaction     string                      `json:"redaction"` // none | names-hashed | structure-only
	RulesSnapshot *rules.RuleSet              `json:"rules_snapshot,omitempty"`
	YearOverrides []ExportedYearOverride      `json:"year_overrides,omitempty"`
	EmptyDirs     []string                    `json:"empty_dirs,omitempty"`
	Duplicates    []analyzer.DuplicateSummary `json:"duplicates,omitempty"`
	Items         []ExportedItem              `json:"items"`
}

// ExportSnapshot builds a sorter.snapshot/v1 JSON (or gzip-compressed JSON) payload with the requested redaction level.
func ExportSnapshot(snap storage.Snapshot, rs *rules.RuleSet, analysis analyzer.AnalysisResult, redaction string, compressGzip bool) ([]byte, error) {
	switch redaction {
	case "", "none":
		redaction = "none"
	case "names-hashed", "structure-only":
	default:
		return nil, fmt.Errorf("INVALID_REDACTION: %q (want none|names-hashed|structure-only)", redaction)
	}

	items := make([]ExportedItem, 0, len(snap.Items))
	redactedRelByID := make(map[string]string, len(snap.Items))
	for _, it := range snap.Items {
		name := it.Name
		rel := it.RelPath
		if redaction == "names-hashed" {
			name = redactNameHashed(it.Name, it.Kind == "dir")
			rel = redactPathHashed(it.RelPath, it.Kind == "dir")
		} else if redaction == "structure-only" {
			if it.Kind == "dir" {
				name = "dir_" + it.ItemID[len(it.ItemID)-6:]
			} else {
				name = "file_" + it.ItemID[len(it.ItemID)-6:] + it.Ext
			}
			rel = fmt.Sprintf("d%d/%s", it.Depth, name)
		}
		ei := ExportedItem{
			ItemID:    it.ItemID,
			RelPath:   rel,
			Name:      name,
			Kind:      it.Kind,
			Size:      it.Size,
			Ext:       it.Ext,
			MediaType: it.MediaType,
			Depth:     it.Depth,
		}
		if redaction == "none" {
			ei.SHA1 = it.SHA1
		}
		redactedRelByID[it.ItemID] = rel
		items = append(items, ei)
	}

	var emptyDirs []string
	for _, ed := range analysis.EmptyDirs {
		if redaction == "none" {
			emptyDirs = append(emptyDirs, ed.RelPath)
		} else {
			emptyDirs = append(emptyDirs, ed.ItemID)
		}
	}

	var yovs []ExportedYearOverride
	if rs != nil {
		for _, yo := range rs.YearOverrides {
			scope := "keyword"
			if yo.Ref != "" {
				if yo.Ref == snap.RootRef || yo.Ref == "cid:"+snap.RootRef {
					scope = "root"
				} else {
					scope = "subdir"
				}
			}
			yovs = append(yovs, ExportedYearOverride{Scope: scope, Ref: yo.Ref, Label: yo.Label, Year: yo.Year})
		}
	}

	var duplicates []analyzer.DuplicateSummary
	if len(analysis.Duplicates) > 0 {
		duplicates = make([]analyzer.DuplicateSummary, 0, len(analysis.Duplicates))
		for _, d := range analysis.Duplicates {
			switch redaction {
			case "names-hashed":
				d.RelPath = redactPathHashed(d.RelPath, false)
				if d.MatchedRef != "" {
					d.MatchedRef = redactPathHashed(d.MatchedRef, false)
				}
				d.SHA1 = ""
			case "structure-only":
				if r, ok := redactedRelByID[d.ItemID]; ok {
					d.RelPath = r
				} else {
					d.RelPath = d.ItemID
				}
				if d.MatchedRef != "" {
					d.MatchedRef = "redacted:" + id.SHA256Hex([]byte(d.MatchedRef))[:12]
				}
				d.SHA1 = ""
			}
			duplicates = append(duplicates, d)
		}
	}

	doc := SnapshotExport{
		Schema:        SnapshotSchemaV1,
		ExportedAt:    id.NowUTC(),
		SnapshotID:    snap.ID,
		Backend:       snap.Backend,
		Redaction:     redaction,
		RulesSnapshot: rs,
		YearOverrides: yovs,
		EmptyDirs:     emptyDirs,
		Duplicates:    duplicates,
		Items:         items,
	}

	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	if !compressGzip {
		return raw, nil
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func redactNameHashed(name string, isDir bool) string {
	stem, ext := rules.SafeFileExt(name, isDir)
	return "h_" + id.SHA256Hex([]byte(stem))[:12] + ext
}

func redactPathHashed(rel string, isDir bool) string {
	parts := strings.Split(strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/"), "/")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = redactNameHashed(p, isDir || i < len(parts)-1)
	}
	return strings.Join(parts, "/")
}

// Parse115ExportTextTree parses a 115 server-side exported directory tree file (UTF-16LE/UTF-16BE/UTF-8)
// and strips a single root wrapper directory automatically (S-EXT-03).
func Parse115ExportTextTree(raw []byte, rootRef string, rs *rules.RuleSet) (storage.Snapshot, error) {
	text := decodeTextBytes(raw)
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	type node struct {
		depth int
		name  string
		isDir bool
		id    string
		pid   string
		rel   string
	}

	var parsed []node
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		depth, name := parseTreeLine(ln)
		if name == "" {
			continue
		}
		parsed = append(parsed, node{depth: depth, name: name})
	}
	if len(parsed) == 0 {
		return storage.Snapshot{}, fmt.Errorf("EMPTY_TEXT_TREE")
	}

	// Mark directories: a line whose successor has greater depth is a directory (or has no safe file ext).
	for i := range parsed {
		if i+1 < len(parsed) && parsed[i+1].depth > parsed[i].depth {
			parsed[i].isDir = true
		} else {
			_, ext := rules.SafeFileExt(parsed[i].name, false)
			parsed[i].isDir = ext == ""
		}
	}

	// Strip single root wrapper if depth 0 has exactly 1 entry (S-EXT-03).
	rootCount := 0
	for _, n := range parsed {
		if n.depth == 0 {
			rootCount++
		}
	}
	if rootCount == 1 && len(parsed) > 1 && parsed[0].depth == 0 {
		parsed = parsed[1:]
		for i := range parsed {
			if parsed[i].depth > 0 {
				parsed[i].depth--
			}
		}
	}

	snapID := id.NewULID()
	var items []storage.SnapshotItem
	var dirNodes []storage.DirNode
	stack := map[int]node{}

	for i := range parsed {
		n := &parsed[i]
		n.id = id.NewULID()
		if n.depth > 0 {
			if parent, ok := stack[n.depth-1]; ok {
				n.pid = parent.id
				n.rel = path.Join(parent.rel, n.name)
			} else {
				n.rel = n.name
			}
		} else {
			n.rel = n.name
		}
		if n.isDir {
			stack[n.depth] = *n
		}

		kind := "file"
		mt := ""
		_, ext := rules.SafeFileExt(n.name, n.isDir)
		if n.isDir {
			kind = "dir"
			mt = "dir"
			dirNodes = append(dirNodes, storage.DirNode{
				ItemID:       n.id,
				ParentItemID: n.pid,
				Ref:          n.rel,
				Name:         n.name,
				RelPath:      n.rel,
				Depth:        n.depth + 1,
			})
		} else if rs != nil {
			mt = rs.MediaTypeForExt(ext)
		}
		items = append(items, storage.SnapshotItem{
			SnapshotID:   snapID,
			ItemID:       n.id,
			StableKey:    "tree:" + n.rel,
			BackendRef:   storage.BackendRef{Path: n.rel},
			ParentItemID: n.pid,
			Name:         n.name,
			RelPath:      n.rel,
			Kind:         kind,
			Ext:          strings.ToLower(ext),
			MediaType:    mt,
			Depth:        n.depth + 1,
		})
	}

	payload, _ := json.Marshal(items)
	return storage.Snapshot{
		ID:          snapID,
		Backend:     "p115",
		RootRef:     rootRef,
		ItemCount:   len(items),
		Complete:    true,
		ContentHash: id.SHA256Hex(payload),
		DirNodes:    dirNodes,
		Items:       items,
		CreatedAt:   id.NowUTC(),
	}, nil
}

func decodeTextBytes(raw []byte) string {
	// UTF-16LE BOM
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16(raw[2:], binary.LittleEndian)
	}
	// UTF-16BE BOM
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16(raw[2:], binary.BigEndian)
	}
	// UTF-8 BOM
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	return string(raw)
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	u16 := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u16 = append(u16, order.Uint16(b[i:i+2]))
	}
	return string(utf16.Decode(u16))
}

func parseTreeLine(line string) (int, string) {
	// Handles 115 export format "|-- name", "|  |-- name", or indentation-based trees.
	s := strings.TrimRight(line, " \t\r")
	depth := 0
	for {
		switch {
		case strings.HasPrefix(s, "|  "):
			depth++
			s = strings.TrimPrefix(s, "|  ")
		case strings.HasPrefix(s, "│  "):
			depth++
			s = strings.TrimPrefix(s, "│  ")
		case strings.HasPrefix(s, "   "):
			depth++
			s = strings.TrimPrefix(s, "   ")
		case strings.HasPrefix(s, "|--"):
			return depth, strings.TrimSpace(strings.TrimPrefix(s, "|--"))
		case strings.HasPrefix(s, "|-"):
			return depth, strings.TrimSpace(strings.TrimPrefix(s, "|-"))
		case strings.HasPrefix(s, "├──") || strings.HasPrefix(s, "└──"):
			return depth, strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "├──"), "└──"))
		case strings.HasPrefix(s, "\t"):
			depth++
			s = s[1:]
		default:
			return depth, strings.TrimSpace(s)
		}
	}
}
