package analyzer

import (
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestDateExtractionNeverBorrowsShellYear(t *testing.T) {
	// 5 supported formats
	cases := []struct {
		name      string
		y, m, d   int
		strongTag bool
	}{
		{"2024-05-12 酒店实拍.mp4", 2024, 5, 12, true},
		{"20230809_clip.mkv", 2023, 8, 9, false},
		{"2022年07月 精选.mp4", 2022, 7, 0, false},
		{"作品集 2021年.mp4", 2021, 0, 0, false},
		{"05-18 片段.mp4", 0, 5, 18, false},
	}
	for _, tc := range cases {
		df := ExtractDateSelf(tc.name, []string{"酒店"})
		if !df.Present || df.Year != tc.y || df.Month != tc.m || df.Day != tc.d || df.StrongSceneTag != tc.strongTag {
			t.Fatalf("ExtractDateSelf(%q) = %+v, want %d-%d-%d tag=%v", tc.name, df, tc.y, tc.m, tc.d, tc.strongTag)
		}
	}

	// Outer 2026-12-09 shell directory MUST NOT leak year into child "05-18 片段.mp4" (S-RUL-06)
	rs, _ := rules.ParseYAML(rules.DefaultRuleSetYAML())
	snap := storage.Snapshot{
		ID: "snap1", Backend: "local", RootRef: "/media/in",
		DirNodes: []storage.DirNode{{ItemID: "d1", Ref: "/media/in/2026-12-09", Name: "2026-12-09", RelPath: "2026-12-09", Depth: 1}},
		Items: []storage.SnapshotItem{
			{ItemID: "d1", StableKey: "k1", Name: "2026-12-09", RelPath: "2026-12-09", Kind: "dir", Depth: 1},
			{ItemID: "f1", ParentItemID: "d1", StableKey: "k2", Name: "05-18 片段.mp4", RelPath: "2026-12-09/05-18 片段.mp4", Kind: "file", Size: 200 * 1024 * 1024, Depth: 2},
		},
	}
	res := Analyze(snap, rs, AnalyzeOptions{Now: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)})
	if len(res.Units) != 1 {
		t.Fatalf("expected 1 unit after shell penetration, got %d", len(res.Units))
	}
	if res.Units[0].Date.Year != 0 || res.Units[0].Date.Month != 5 || res.Units[0].Date.Day != 18 {
		t.Fatalf("shell year leaked into child! got %+v", res.Units[0].Date)
	}

	// Explicit year_override via ancestor CID fills year with source="override"
	df := ApplyYearOverrides(res.Units[0].Date, []storage.DirNode{{Ref: "123456", Name: "老档"}}, "05-18 片段.mp4", []rules.YearOverride{
		{Ref: "cid:123456", Year: 2019},
	})
	if df.Year != 2019 || df.Source != "override" {
		t.Fatalf("year override failed: %+v", df)
	}
}

func TestAtomicBundlesSidecarsAndSeriesGuards(t *testing.T) {
	// S-RUL-07 SeriesKey checks
	if sk := ExtractSeriesKey("超长营销标题推荐精品高清无删减完整版本合集分享 #创作者A 1080p.mp4", false); sk != "创作者A" {
		t.Fatalf("expected #Creator extraction for >28 rune title, got %q", sk)
	}
	if sk := ExtractSeriesKey("5_61234567890_1.mp4", false); sk != "" {
		t.Fatalf("expected Telegram ID rejected, got %q", sk)
	}

	rs, _ := rules.ParseYAML(rules.DefaultRuleSetYAML())
	snap := storage.Snapshot{
		ID: "snap2", Backend: "local", RootRef: "/media/in",
		DirNodes: []storage.DirNode{
			{ItemID: "bd", Name: "MovieBD", RelPath: "MovieBD", Depth: 1},
			{ItemID: "bdmv", ParentItemID: "bd", Name: "BDMV", RelPath: "MovieBD/BDMV", Depth: 2},
			{ItemID: "ps", Name: "PhotoSet", RelPath: "PhotoSet", Depth: 1},
		},
		Items: []storage.SnapshotItem{
			// Atomic BDMV
			{ItemID: "bd", StableKey: "bd", Name: "MovieBD", RelPath: "MovieBD", Kind: "dir", Depth: 1},
			{ItemID: "bdmv", ParentItemID: "bd", StableKey: "bdmv", Name: "BDMV", RelPath: "MovieBD/BDMV", Kind: "dir", Depth: 2},
			{ItemID: "m2ts", ParentItemID: "bdmv", StableKey: "m2ts", Name: "00001.m2ts", RelPath: "MovieBD/BDMV/00001.m2ts", Kind: "file", Size: 5000, Depth: 3},
			// Atomic PhotoSet (>=5 images + 1 video, split_photo_set=false)
			{ItemID: "ps", StableKey: "ps", Name: "PhotoSet", RelPath: "PhotoSet", Kind: "dir", Depth: 1},
			{ItemID: "i1", ParentItemID: "ps", StableKey: "i1", Name: "1.jpg", RelPath: "PhotoSet/1.jpg", Kind: "file", Size: 100, Depth: 2},
			{ItemID: "i2", ParentItemID: "ps", StableKey: "i2", Name: "2.jpg", RelPath: "PhotoSet/2.jpg", Kind: "file", Size: 100, Depth: 2},
			{ItemID: "i3", ParentItemID: "ps", StableKey: "i3", Name: "3.jpg", RelPath: "PhotoSet/3.jpg", Kind: "file", Size: 100, Depth: 2},
			{ItemID: "i4", ParentItemID: "ps", StableKey: "i4", Name: "4.jpg", RelPath: "PhotoSet/4.jpg", Kind: "file", Size: 100, Depth: 2},
			{ItemID: "i5", ParentItemID: "ps", StableKey: "i5", Name: "5.jpg", RelPath: "PhotoSet/5.jpg", Kind: "file", Size: 100, Depth: 2},
			{ItemID: "pv", ParentItemID: "ps", StableKey: "pv", Name: "bts.mp4", RelPath: "PhotoSet/bts.mp4", Kind: "file", Size: 200000000, Depth: 2},
			// Loose video + sidecar subtitle
			{ItemID: "v1", StableKey: "v1", Name: "Film.2024.mp4", RelPath: "Film.2024.mp4", Kind: "file", Size: 300000000, Depth: 1},
			{ItemID: "s1", StableKey: "s1", Name: "Film.2024.chs.srt", RelPath: "Film.2024.chs.srt", Kind: "file", Size: 1024, Depth: 1},
		},
	}

	res := Analyze(snap, rs, AnalyzeOptions{})
	byID := map[string]rules.UnitFacts{}
	for _, u := range res.Units {
		byID[u.UnitID] = u
	}
	if byID["bd"].BundleKind != "bdmv" {
		t.Fatalf("expected bdmv atomic unit, got %+v", byID["bd"])
	}
	if byID["ps"].BundleKind != "photo_video_set" {
		t.Fatalf("expected photo_video_set atomic unit, got %+v", byID["ps"])
	}
	if len(byID["v1"].SidecarItemIDs) != 1 || byID["v1"].SidecarItemIDs[0] != "s1" {
		t.Fatalf("expected s1 bound as sidecar of v1, got %+v", byID["v1"].SidecarItemIDs)
	}
}

func TestFindSidecarPrimaryUsesLongestDelimitedStem(t *testing.T) {
	primaries := map[string]string{
		"film":        "short",
		"film.2024":   "long",
		"exact_match": "exact",
	}
	if got := findSidecarPrimary("film.2024.chs", primaries); got != "long" {
		t.Fatalf("longest delimited primary = %q, want long", got)
	}
	if got := findSidecarPrimary("exact_match", primaries); got != "exact" {
		t.Fatalf("exact primary = %q, want exact", got)
	}
	if got := findSidecarPrimary("film2024.chs", primaries); got != "" {
		t.Fatalf("undelimited stem should not match, got %q", got)
	}
}

func TestAnalyzeSubtreeSummaryPreservesEmptyAndInProgressGuards(t *testing.T) {
	rs, err := rules.ParseYAML(rules.DefaultRuleSetYAML())
	if err != nil {
		t.Fatalf("parse default rules: %v", err)
	}
	snap := storage.Snapshot{
		ID: "subtree-summary", Backend: "local", RootRef: "/media/in",
		Items: []storage.SnapshotItem{
			{ItemID: "empty", Name: "empty-pack", RelPath: "empty-pack", Kind: "dir", Depth: 1},
			{ItemID: "empty-child", ParentItemID: "empty", Name: "nested", RelPath: "empty-pack/nested", Kind: "dir", Depth: 2},
			{ItemID: "active", Name: "active-pack", RelPath: "active-pack", Kind: "dir", Depth: 1},
			{ItemID: "active-child", ParentItemID: "active", Name: "nested", RelPath: "active-pack/nested", Kind: "dir", Depth: 2},
			{ItemID: "partial", ParentItemID: "active-child", Name: "download.part", RelPath: "active-pack/nested/download.part", Kind: "file", Depth: 3},
		},
	}
	res := Analyze(snap, rs, AnalyzeOptions{Now: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)})
	if len(res.Units) != 1 || res.Units[0].UnitID != "empty" || !res.Units[0].EmptyDir {
		t.Fatalf("unexpected empty/progress subtree analysis: %+v", res.Units)
	}
}
