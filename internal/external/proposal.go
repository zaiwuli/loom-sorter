package external

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const ProposalSchemaV1 = "sorter.plan-proposal/v1"

// ProposalEntry is one proposed action bound directly to Snapshot.item_id (S-EXT-03).
type ProposalEntry struct {
	ItemID  string `json:"item_id"`
	Action  string `json:"action"` // move | rename | move_rename | trash | quarantine | skip
	Target  string `json:"target,omitempty"`
	NewName string `json:"new_name,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// PlanProposal is the external AI / Git proposal schema (sorter.plan-proposal/v1).
type PlanProposal struct {
	Schema     string           `json:"schema"`
	SnapshotID string           `json:"snapshot_id"`
	Summary    string           `json:"summary,omitempty"`
	Entries    []ProposalEntry  `json:"entries"`
	RulePatch  *rules.RulePatch `json:"rule_patch,omitempty"`
}

// ImportProposalResult reports accepted operations and rejected proposal entries.
type ImportProposalResult struct {
	Plan     storage.PlanRecord `json:"plan"`
	Rejected []string           `json:"rejected,omitempty"`
}

// ImportProposal validates a sorter.plan-proposal/v1 document against snap and produces a draft Plan for Review (S-EXT-03).
func ImportProposal(raw []byte, snap storage.Snapshot, libraryRoot string) (ImportProposalResult, error) {
	var prop PlanProposal
	if err := json.Unmarshal(raw, &prop); err != nil {
		return ImportProposalResult{}, fmt.Errorf("INVALID_PROPOSAL_JSON: %w", err)
	}
	if prop.Schema != ProposalSchemaV1 {
		return ImportProposalResult{}, fmt.Errorf("UNSUPPORTED_PROPOSAL_SCHEMA: %q (expected %s)", prop.Schema, ProposalSchemaV1)
	}
	if prop.SnapshotID != "" && prop.SnapshotID != snap.ID {
		return ImportProposalResult{}, fmt.Errorf("SNAPSHOT_ID_MISMATCH: proposal=%s current=%s", prop.SnapshotID, snap.ID)
	}

	itemsByID := make(map[string]storage.SnapshotItem, len(snap.Items))
	for _, it := range snap.Items {
		itemsByID[it.ItemID] = it
	}

	var ops []storage.PlanOperation
	var rejected []string
	mkdirSeen := map[string]bool{}
	seq := 0
	stats := storage.PlanStats{ByOpType: map[string]int{}}

	for i, ent := range prop.Entries {
		it, exists := itemsByID[ent.ItemID]
		if !exists {
			rejected = append(rejected, fmt.Sprintf("entry[%d]: item_id %q not found in snapshot %s", i, ent.ItemID, snap.ID))
			continue
		}
		if ent.Action == "skip" {
			continue
		}
		if ent.Target != "" {
			if err := rules.ValidateRelativeTarget(ent.Target); err != nil {
				rejected = append(rejected, fmt.Sprintf("entry[%d]: %v", i, err))
				continue
			}
		}
		dstName := strings.TrimSpace(ent.NewName)
		if dstName == "" {
			dstName = it.Name
		}
		if strings.ContainsAny(dstName, `/\`) || dstName == "." || dstName == ".." {
			rejected = append(rejected, fmt.Sprintf("entry[%d]: invalid new_name %q", i, dstName))
			continue
		}

		targetRel := strings.TrimPrefix(path.Clean(strings.ReplaceAll(ent.Target, "\\", "/")), "/")
		if targetRel == "." {
			targetRel = ""
		}
		destructive := false
		inPlaceRename := false
		opType := ent.Action
		switch ent.Action {
		case "move", "move_rename":
		case "rename":
			if targetRel == "" {
				inPlaceRename = true
				relDir := strings.TrimPrefix(path.Clean(strings.ReplaceAll(path.Dir(it.RelPath), "\\", "/")), "/")
				if relDir != "." {
					targetRel = relDir
				}
			}
		case "trash":
			destructive = true
			stats.TrashCount++
			targetRel = path.Join(".sorter-trash", "pending", path.Dir(it.RelPath))
		case "quarantine":
			destructive = true
			stats.QuarantineCount++
			if targetRel == "" {
				targetRel = ".sorter-quarantine/外部提案"
			} else if !strings.HasPrefix(targetRel, ".sorter-quarantine/") {
				targetRel = path.Join(".sorter-quarantine", targetRel)
			}
		default:
			rejected = append(rejected, fmt.Sprintf("entry[%d]: unsupported action %q", i, ent.Action))
			continue
		}

		if !inPlaceRename && targetRel != "" && !mkdirSeen[targetRel] {
			mkdirSeen[targetRel] = true
			seq++
			ops = append(ops, storage.PlanOperation{
				Seq:          seq,
				OpType:       "mkdir",
				SrcRef:       storage.BackendRef{Path: libraryRoot},
				DstParentRef: targetRef(snap.Backend, libraryRoot, targetRel),
				DstName:      targetRel,
				Precondition: storage.JournalPre{Exists: true},
				Reversible:   true,
				Wave:         1,
				RuleID:       "external:proposal",
				Reason:       "ensure target dir",
			})
			stats.ByOpType["mkdir"]++
		}

		seq++
		ops = append(ops, storage.PlanOperation{
			Seq:          seq,
			OpType:       opType,
			UnitID:       it.ItemID,
			SrcRef:       it.BackendRef,
			DstParentRef: resolveProposalDstParent(snap.Backend, libraryRoot, targetRel, it, inPlaceRename),
			DstName:      dstName,
			Precondition: storage.JournalPre{Exists: true, Size: it.Size, SHA1: it.SHA1, Mtime: it.Mtime},
			Inverse:      storage.JournalRef{Ref: it.BackendRef.RefString(), Parent: it.BackendRef.ParentCID, Name: it.Name},
			Reversible:   true,
			Destructive:  destructive,
			Wave:         1 + (seq-1)/50,
			RuleID:       "external:proposal",
			Reason:       ent.Reason,
		})
		stats.TotalUnits++
		stats.ByOpType[opType]++
		if destructive {
			stats.DestructiveCount++
		} else {
			stats.SafeMoveOps++
		}
	}

	planID := id.NewULID()
	for i := range ops {
		ops[i].PlanID = planID
	}
	stats.TotalOps = len(ops)
	now := id.NowUTC()
	plan := storage.PlanRecord{
		ID:          planID,
		LineageID:   id.NewULID(),
		Revision:    1,
		SnapshotID:  snap.ID,
		Kind:        "apply",
		Backend:     snap.Backend,
		LibraryRoot: libraryRoot,
		Status:      "draft",
		ContentHash: planner.ComputePlanContentHash(snap.ID, 0, "apply", snap.Backend, libraryRoot, ops),
		Stats:       stats,
		Operations:  ops,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return ImportProposalResult{Plan: plan, Rejected: rejected}, nil
}

// DecodeLegacyLOOM1 provides read-only migration compatibility for legacy LOOM1: payloads (S-EXT-02).
// Sorter NEVER emits LOOM1: payloads; exports always use open sorter.snapshot/v1.
func DecodeLegacyLOOM1(blob string) ([]byte, error) {
	blob = strings.TrimSpace(blob)
	if !strings.HasPrefix(blob, "LOOM1:") {
		return nil, errors.New("NOT_LEGACY_LOOM1_PAYLOAD")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(blob, "LOOM1:"))
	if err != nil {
		raw, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(blob, "LOOM1:"))
		if err != nil {
			return nil, fmt.Errorf("LEGACY_LOOM1_BASE64: %w", err)
		}
	}
	// Legacy Loom XOR salt
	salt := []byte("LoomCloudArchiveCodecV1#2026")
	unxored := make([]byte, len(raw))
	for i, b := range raw {
		unxored[i] = b ^ salt[i%len(salt)]
	}
	// Try gzip decompress, fallback to raw JSON
	gr, err := gzip.NewReader(strings.NewReader(string(unxored)))
	if err == nil {
		defer gr.Close()
		out, err := io.ReadAll(io.LimitReader(gr, 32*1024*1024))
		if err == nil {
			return out, nil
		}
	}
	return unxored, nil
}

func resolveProposalDstParent(backend, libraryRoot, rel string, it storage.SnapshotItem, inPlaceRename bool) storage.BackendRef {
	if inPlaceRename {
		switch backend {
		case "p115":
			if it.BackendRef.ParentCID != "" {
				return storage.BackendRef{FID: it.BackendRef.ParentCID}
			}
		case "local":
			if filepath.IsAbs(it.BackendRef.Path) {
				return storage.BackendRef{Path: filepath.Dir(it.BackendRef.Path)}
			}
		case "cd2":
			if strings.HasPrefix(it.BackendRef.Path, "/") {
				return storage.BackendRef{Path: path.Dir(it.BackendRef.Path)}
			}
		}
	}
	return targetRef(backend, libraryRoot, rel)
}

func targetRef(backend, libraryRoot, rel string) storage.BackendRef {
	switch backend {
	case "local":
		if rel == "" {
			return storage.BackendRef{Path: libraryRoot}
		}
		return storage.BackendRef{Path: filepath.Join(libraryRoot, filepath.FromSlash(rel))}
	case "cd2":
		if rel == "" {
			return storage.BackendRef{Path: path.Clean("/" + strings.TrimPrefix(libraryRoot, "/"))}
		}
		return storage.BackendRef{Path: path.Join(path.Clean("/"+strings.TrimPrefix(libraryRoot, "/")), rel)}
	default:
		return storage.BackendRef{Path: rel, ParentCID: libraryRoot}
	}
}
