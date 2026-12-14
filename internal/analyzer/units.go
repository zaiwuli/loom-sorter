package analyzer

import (
	"path"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// AnalysisResult holds the deterministic set of resolved organizing units and empty/shell directories.
type AnalysisResult struct {
	Units      []rules.UnitFacts               `json:"units"`
	ShellDirs  []storage.SnapshotItem          `json:"shell_dirs,omitempty"`
	EmptyDirs  []storage.SnapshotItem          `json:"empty_dirs,omitempty"`
	Duplicates []DuplicateSummary              `json:"duplicates,omitempty"`
	ItemsByID  map[string]storage.SnapshotItem `json:"-"`
}

// DuplicateSummary reports a detected SHA1+size duplicate for export/UI.
type DuplicateSummary struct {
	ItemID     string `json:"item_id"`
	RelPath    string `json:"rel_path"`
	SHA1       string `json:"sha1"`
	Size       int64  `json:"size"`
	Scope      string `json:"scope"` // lib | batch
	MatchedRef string `json:"matched_ref"`
}

// AnalyzeOptions configures deterministic pure analysis over a Snapshot.
type AnalyzeOptions struct {
	Now            time.Time
	LibraryIndex   map[string]storage.LibraryIndexEntry // SHA1 -> entry
	LockedDirRefs  map[string]bool                      // e.g. active_offline_cids from Loom
	PinnedKeys     map[string]bool
	CollectionKeys map[string]bool
	FolderPolicies map[string]string // folder_key (stable_key / fid / rel_path / path) -> KEEP_WHOLE | UNPACK | STAGING
}

type subtreeSummary struct {
	empty         bool
	hasInProgress bool
	hasBDMV       bool
	hasVideoTS    bool
	images        int
	videos        int
	archives      int
	otherFiles    int
}

// Analyze runs the deterministic top-down organizing unit resolution algorithm (§6.3) over snap.
func Analyze(snap storage.Snapshot, rs *rules.RuleSet, opts AnalyzeOptions) AnalysisResult {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	todayStr := opts.Now.UTC().Format("2006-01-02")

	itemsByID := make(map[string]storage.SnapshotItem, len(snap.Items))
	childrenByParent := make(map[string][]storage.SnapshotItem)
	dirByID := make(map[string]storage.DirNode, len(snap.DirNodes))
	for _, dn := range snap.DirNodes {
		dirByID[dn.ItemID] = dn
	}
	for _, it := range snap.Items {
		itemsByID[it.ItemID] = it
		childrenByParent[it.ParentItemID] = append(childrenByParent[it.ParentItemID], it)
	}
	for k := range childrenByParent {
		sort.Slice(childrenByParent[k], func(i, j int) bool {
			return childrenByParent[k][i].RelPath < childrenByParent[k][j].RelPath
		})
	}
	subtrees := summarizeSubtrees(childrenByParent, rs)

	protectedNames := make(map[string]bool, len(rs.ProtectedDirs))
	for _, p := range rs.ProtectedDirs {
		protectedNames[strings.ToLower(strings.TrimSpace(p))] = true
	}

	res := AnalysisResult{ItemsByID: itemsByID}
	batchSeen := make(map[string]string) // "SHA1:size" -> relPath

	ancestorsOf := func(parentID string) []storage.DirNode {
		var out []storage.DirNode
		cur := parentID
		for range 32 {
			if cur == "" {
				break
			}
			dn, ok := dirByID[cur]
			if !ok {
				break
			}
			out = append(out, dn)
			cur = dn.ParentItemID
		}
		return out
	}

	var resolveDir func(parentID string, depth int)
	resolveDir = func(parentID string, depth int) {
		children := childrenByParent[parentID]
		// Split children into dirs and loose files at this level.
		var subDirs []storage.SnapshotItem
		var looseFiles []storage.SnapshotItem
		for _, ch := range children {
			if IsHardExcluded(ch.Name, rs.Defaults.IncludeHidden) || ch.Flags.System {
				continue
			}
			if ch.Kind == "dir" {
				subDirs = append(subDirs, ch)
			} else {
				looseFiles = append(looseFiles, ch)
			}
		}

		// Check if any in-progress download file exists in looseFiles -> skip loose files in this dir
		hasInProgress := false
		for _, f := range looseFiles {
			if IsInProgressDownload(f.Name) || f.Flags.Temp {
				hasInProgress = true
				break
			}
		}
		if !hasInProgress && len(looseFiles) > 0 {
			units, dups := resolveLooseFiles(looseFiles, ancestorsOf(parentID), rs, opts, batchSeen)
			res.Units = append(res.Units, units...)
			res.Duplicates = append(res.Duplicates, dups...)
		}

		for _, d := range subDirs {
			if opts.LockedDirRefs[d.BackendRef.FID] || opts.LockedDirRefs[d.BackendRef.Path] || d.Flags.Locked {
				res.Units = append(res.Units, buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, "", false, false, true, false, nil))
				continue
			}
			summary := subtrees[d.ItemID]
			if summary.hasInProgress {
				continue
			}
			var allDesc []storage.SnapshotItem
			descendants := func() []storage.SnapshotItem {
				if allDesc == nil {
					allDesc = collectSubtree(d.ItemID, childrenByParent)
				}
				return allDesc
			}
			// Rule 2: .sorter-keep, protected, pinned
			isProtected := d.Flags.Protected || protectedNames[strings.ToLower(d.Name)] || hasSorterKeep(childrenByParent[d.ItemID])
			isPinned := opts.PinnedKeys[d.StableKey]
			if isProtected || isPinned {
				u := buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, "", false, false, false, false, descendants())
				u.Protected = isProtected
				u.Pinned = isPinned
				res.Units = append(res.Units, u)
				continue
			}
			// Rule 3: recursive empty dir (never today's YYYY-MM-DD)
			if summary.empty {
				if d.Name != todayStr {
					res.EmptyDirs = append(res.EmptyDirs, d)
					u := buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, "", false, false, false, true, nil)
					res.Units = append(res.Units, u)
				}
				continue
			}
			// Rule 3.5: explicit persisted folder_policies package-boundary state machine (KEEP_WHOLE / UNPACK / STAGING)
			if fp := lookupFolderPolicy(d, opts.FolderPolicies); fp != "" {
				switch fp {
				case storage.FolderPolicyStaging:
					u := buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, "staging", false, false, false, false, descendants())
					u.FolderPolicy = storage.FolderPolicyStaging
					res.Units = append(res.Units, u)
					continue
				case storage.FolderPolicyKeepWhole:
					bKind := detectAtomicBundleFromSummary(summary, rs)
					if bKind == "" {
						bKind = "keep_whole"
					}
					u := buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, bKind, false, false, false, false, descendants())
					u.FolderPolicy = storage.FolderPolicyKeepWhole
					res.Units = append(res.Units, u)
					continue
				case storage.FolderPolicyUnpack:
					res.ShellDirs = append(res.ShellDirs, d)
					resolveDir(d.ItemID, depth+1)
					continue
				}
			}
			// Rule 4: atomic bundles (BDMV / VIDEO_TS / pure gallery / photo_video_set)
			if bKind := detectAtomicBundleFromSummary(summary, rs); bKind != "" {
				res.Units = append(res.Units, buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, bKind, false, false, false, false, descendants()))
				continue
			}
			// Rule 5: collection check
			isColl := opts.CollectionKeys[d.StableKey] || IsCollectionName(d.Name) || hasSeriesMajority(childrenByParent[d.ItemID], rs)
			if isColl && rs.Defaults.CollectionPolicy != "split" {
				res.Units = append(res.Units, buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, "collection", true, false, false, false, descendants()))
				continue
			}
			// Rule 6: shell dir penetration (YYYY-MM-DD date shell or single-subdir wrapper with zero loose files)
			if IsDateShellDir(d.Name) || isSingleWrapperShell(childrenByParent[d.ItemID]) {
				res.ShellDirs = append(res.ShellDirs, d)
				resolveDir(d.ItemID, depth+1)
				continue
			}
			// Rule 7 vs 8: recurse if depth < max_depth, else conservative unit
			if depth < rs.Defaults.MaxDepth {
				resolveDir(d.ItemID, depth+1)
			} else {
				res.Units = append(res.Units, buildDirUnit(d, ancestorsOf(d.ParentItemID), rs, opts, "", isColl, false, false, false, descendants()))
			}
		}
	}

	resolveDir("", 0)
	sort.Slice(res.Units, func(i, j int) bool {
		return res.Units[i].RelPath < res.Units[j].RelPath
	})
	return res
}

// summarizeSubtrees evaluates aggregate directory facts bottom-up. This keeps
// in-progress, empty-directory, and atomic-bundle checks linear in snapshot size.
func summarizeSubtrees(byParent map[string][]storage.SnapshotItem, rs *rules.RuleSet) map[string]subtreeSummary {
	summaries := make(map[string]subtreeSummary)
	var summarize func(string) subtreeSummary
	summarize = func(dirID string) subtreeSummary {
		if cached, ok := summaries[dirID]; ok {
			return cached
		}
		sum := subtreeSummary{empty: true}
		for _, child := range byParent[dirID] {
			if child.Kind == "dir" {
				childSum := summarize(child.ItemID)
				sum.empty = sum.empty && childSum.empty
				sum.hasInProgress = sum.hasInProgress || childSum.hasInProgress
				sum.hasBDMV = sum.hasBDMV || childSum.hasBDMV || strings.EqualFold(child.Name, "BDMV")
				sum.hasVideoTS = sum.hasVideoTS || childSum.hasVideoTS || strings.EqualFold(child.Name, "VIDEO_TS")
				sum.images += childSum.images
				sum.videos += childSum.videos
				sum.archives += childSum.archives
				sum.otherFiles += childSum.otherFiles
				continue
			}
			sum.empty = false
			if IsInProgressDownload(child.Name) || child.Flags.Temp {
				sum.hasInProgress = true
			}
			_, ext := rules.SafeFileExt(child.Name, false)
			mediaType := child.MediaType
			if mediaType == "" {
				mediaType = rs.MediaTypeForExt(ext)
			}
			switch mediaType {
			case "image":
				sum.images++
			case "video":
				sum.videos++
			case "archive":
				sum.archives++
			case "subtitle":
			default:
				sum.otherFiles++
			}
		}
		summaries[dirID] = sum
		return sum
	}
	for parentID, children := range byParent {
		for _, child := range children {
			if child.Kind == "dir" {
				summarize(child.ItemID)
			}
		}
		if parentID != "" {
			summarize(parentID)
		}
	}
	return summaries
}

func detectAtomicBundleFromSummary(sum subtreeSummary, rs *rules.RuleSet) string {
	if sum.hasBDMV {
		return "bdmv"
	}
	if sum.hasVideoTS {
		return "video_ts"
	}
	if sum.images > 0 && sum.videos == 0 && sum.archives == 0 && sum.otherFiles == 0 {
		return "gallery"
	}
	if sum.images >= 5 && sum.videos > 0 && !rs.Defaults.SplitPhotoSet {
		return "photo_video_set"
	}
	return ""
}

func resolveLooseFiles(files []storage.SnapshotItem, ancestors []storage.DirNode, rs *rules.RuleSet, opts AnalyzeOptions, batchSeen map[string]string) ([]rules.UnitFacts, []DuplicateSummary) {
	// Separate primary files and potential sidecars (subtitles / .nfo).
	var primaries []storage.SnapshotItem
	var sidecars []storage.SnapshotItem
	for _, f := range files {
		_, ext := rules.SafeFileExt(f.Name, false)
		mt := f.MediaType
		if mt == "" {
			mt = rs.MediaTypeForExt(ext)
		}
		if mt == "subtitle" {
			sidecars = append(sidecars, f)
		} else {
			primaries = append(primaries, f)
		}
	}

	// Longest-stem sidecar binding (exact, stem., stem_, stem-) (§6.3 step 7)
	attachedSidecars := make(map[string][]string) // primary ItemID -> sidecar ItemIDs
	boundSidecar := make(map[string]bool)
	primaryByStem := make(map[string]string, len(primaries))
	for _, p := range primaries {
		pStem, _ := rules.SafeFileExt(p.Name, false)
		pStem = strings.ToLower(pStem)
		if pStem != "" {
			primaryByStem[pStem] = p.ItemID
		}
	}
	for _, sc := range sidecars {
		scStem, _ := rules.SafeFileExt(sc.Name, false)
		bestID := findSidecarPrimary(strings.ToLower(scStem), primaryByStem)
		if bestID != "" {
			attachedSidecars[bestID] = append(attachedSidecars[bestID], sc.ItemID)
			boundSidecar[sc.ItemID] = true
		}
	}

	// Unbound sidecars remain standalone files.
	for _, sc := range sidecars {
		if !boundSidecar[sc.ItemID] {
			primaries = append(primaries, sc)
		}
	}

	// Count series_key frequency among loose primaries so group_series only triggers when >= 2 share a key.
	seriesCount := make(map[string]int)
	seriesKeys := make(map[string]string, len(primaries))
	for _, f := range primaries {
		sk := ExtractSeriesKey(f.Name, false)
		if sk != "" {
			seriesKeys[f.ItemID] = sk
			seriesCount[sk]++
		}
	}

	parentName := ""
	if len(ancestors) > 0 {
		parentName = ancestors[0].Name
	}

	var units []rules.UnitFacts
	var dups []DuplicateSummary
	for _, f := range primaries {
		_, ext := rules.SafeFileExt(f.Name, false)
		mt := f.MediaType
		if mt == "" {
			mt = rs.MediaTypeForExt(ext)
		}
		df := ExtractDateSelf(f.Name, rs.StrongSceneTags)
		df = ApplyYearOverrides(df, ancestors, f.Name, rs.YearOverrides)

		var dupFact *rules.DuplicateFact
		if f.SHA1 != "" && f.Size > 0 {
			sha := strings.ToUpper(f.SHA1)
			if libEntry, ok := opts.LibraryIndex[sha]; ok && libEntry.Size == f.Size {
				dupFact = &rules.DuplicateFact{Scope: "lib", MatchedRef: libEntry.Ref}
				dups = append(dups, DuplicateSummary{ItemID: f.ItemID, RelPath: f.RelPath, SHA1: sha, Size: f.Size, Scope: "lib", MatchedRef: libEntry.Ref})
			} else {
				bKey := sha + ":" + strings.TrimSpace(string(rune(0))) + strconvInt64(f.Size)
				if prev, ok := batchSeen[bKey]; ok {
					dupFact = &rules.DuplicateFact{Scope: "batch", MatchedRef: prev}
					dups = append(dups, DuplicateSummary{ItemID: f.ItemID, RelPath: f.RelPath, SHA1: sha, Size: f.Size, Scope: "batch", MatchedRef: prev})
				} else {
					batchSeen[bKey] = f.RelPath
				}
			}
		}

		sk := ""
		if cand := seriesKeys[f.ItemID]; cand != "" && seriesCount[cand] >= 2 {
			sk = cand
		}
		bKind := ""
		if len(attachedSidecars[f.ItemID]) > 0 {
			bKind = "sidecar_group"
		}
		units = append(units, rules.UnitFacts{
			UnitID:         f.ItemID,
			StableKey:      f.StableKey,
			Name:           f.Name,
			RelPath:        f.RelPath,
			ParentName:     parentName,
			Kind:           "file",
			Size:           f.Size,
			AgeDays:        AgeDaysFromUTC(f.Mtime, opts.Now),
			Depth:          f.Depth,
			SHA1:           strings.ToUpper(f.SHA1),
			Ext:            strings.ToLower(ext),
			MediaType:      mt,
			Date:           df,
			SeriesKey:      sk,
			BundleKind:     bKind,
			Duplicate:      dupFact,
			Pinned:         opts.PinnedKeys[f.StableKey],
			SidecarItemIDs: attachedSidecars[f.ItemID],
		})
	}
	return units, dups
}

// findSidecarPrimary finds the longest primary stem that exactly matches the
// sidecar stem or precedes a conventional language/track separator.
func findSidecarPrimary(sidecarStem string, primaryByStem map[string]string) string {
	if id := primaryByStem[sidecarStem]; id != "" {
		return id
	}
	for i := len(sidecarStem) - 1; i > 0; i-- {
		if sidecarStem[i] != '.' && sidecarStem[i] != '_' && sidecarStem[i] != '-' {
			continue
		}
		if id := primaryByStem[sidecarStem[:i]]; id != "" {
			return id
		}
	}
	return ""
}

func buildDirUnit(d storage.SnapshotItem, ancestors []storage.DirNode, rs *rules.RuleSet, opts AnalyzeOptions, bundleKind string, isColl, isShell, locked, empty bool, desc []storage.SnapshotItem) rules.UnitFacts {
	parentName := ""
	if len(ancestors) > 0 {
		parentName = ancestors[0].Name
	}
	df := ExtractDateSelf(d.Name, rs.StrongSceneTags)
	df = ApplyYearOverrides(df, ancestors, d.Name, rs.YearOverrides)

	var totalSize int64
	memberIDs := make([]string, 0, len(desc))
	for _, c := range desc {
		totalSize += c.Size
		memberIDs = append(memberIDs, c.ItemID)
	}
	return rules.UnitFacts{
		UnitID:        d.ItemID,
		StableKey:     d.StableKey,
		Name:          d.Name,
		RelPath:       d.RelPath,
		ParentName:    parentName,
		Kind:          "dir",
		Size:          totalSize,
		AgeDays:       AgeDaysFromUTC(d.Mtime, opts.Now),
		Depth:         d.Depth,
		MediaType:     "dir",
		Date:          df,
		SeriesKey:     ExtractSeriesKey(d.Name, true),
		BundleKind:    bundleKind,
		IsCollection:  isColl,
		IsShell:       isShell,
		EmptyDir:      empty,
		Locked:        locked,
		Pinned:        opts.PinnedKeys[d.StableKey],
		MemberItemIDs: memberIDs,
	}
}

func collectSubtree(dirID string, byParent map[string][]storage.SnapshotItem) []storage.SnapshotItem {
	var out []storage.SnapshotItem
	var walk func(pid string)
	walk = func(pid string) {
		for _, ch := range byParent[pid] {
			out = append(out, ch)
			if ch.Kind == "dir" {
				walk(ch.ItemID)
			}
		}
	}
	walk(dirID)
	return out
}

func hasSorterKeep(children []storage.SnapshotItem) bool {
	for _, ch := range children {
		if ch.Kind == "file" && ch.Name == ".sorter-keep" {
			return true
		}
	}
	return false
}

func hasSeriesMajority(children []storage.SnapshotItem, rs *rules.RuleSet) bool {
	counts := map[string]int{}
	mediaTotal := 0
	for _, ch := range children {
		if ch.Kind != "file" {
			continue
		}
		_, ext := rules.SafeFileExt(ch.Name, false)
		mt := rs.MediaTypeForExt(ext)
		if mt != "video" && mt != "image" && mt != "audio" {
			continue
		}
		mediaTotal++
		if sk := ExtractSeriesKey(ch.Name, false); sk != "" {
			counts[sk]++
		}
	}
	if mediaTotal < 3 {
		return false
	}
	for _, c := range counts {
		if c >= 3 && float64(c)/float64(mediaTotal) >= 0.8 {
			return true
		}
	}
	return false
}

func isSingleWrapperShell(children []storage.SnapshotItem) bool {
	if len(children) != 1 {
		return false
	}
	return children[0].Kind == "dir"
}

func lookupFolderPolicy(d storage.SnapshotItem, policies map[string]string) string {
	if len(policies) == 0 {
		return ""
	}
	candidates := []string{
		d.StableKey,
		d.BackendRef.FID,
		d.BackendRef.Path,
		d.RelPath,
	}
	if d.BackendRef.FID != "" {
		candidates = append(candidates, "p115:"+d.BackendRef.FID, "cid:"+d.BackendRef.FID)
	}
	for _, key := range candidates {
		k := strings.TrimSpace(key)
		if k == "" {
			continue
		}
		if p, ok := policies[k]; ok && p != "" {
			return strings.ToUpper(strings.TrimSpace(p))
		}
	}
	return ""
}

func strconvInt64(v int64) string {
	return path.Base(strings.TrimSpace(string(append([]byte{}, []byte(formatInt64(v))...))))
}

func formatInt64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
