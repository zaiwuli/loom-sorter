package analyzer

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

var (
	reYMD      = regexp.MustCompile(`(?:^|[^\d])((?:19|20)\d{2})[-./年](\d{1,2})[-./月](\d{1,2})日?(?:[^\d]|$)`)
	reYMDCompact = regexp.MustCompile(`(?:^|[^\d])((?:19|20)\d{2})(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])(?:[^\d]|$)`)
	reYM       = regexp.MustCompile(`(?:^|[^\d])((?:19|20)\d{2})[-./年](\d{1,2})月?(?:[^\d]|$)`)
	reYear     = regexp.MustCompile(`(?:^|[^\d])((?:19|20)\d{2})年?(?:[^\d]|$)`)
	reMMDD     = regexp.MustCompile(`(?:^|[^\d])(0?[1-9]|1[0-2])[-./月](0?[1-9]|[12]\d|3[01])日?(?:[^\d]|$)`)

	reDateShellDir = regexp.MustCompile(`^(?:\d{4}-\d{2}-\d{2}|\d{4}-\d{2}|\d{4}年?(?:\d{1,2}月)?)$`)
	reCollection   = regexp.MustCompile(`(?i)(?:合集|全集|全\d+[集话]|Complete|S\d+\s*-\s*S\d+|Vol\.?\s*\d+\s*-\s*\d+)`)
	reCreatorTag   = regexp.MustCompile(`#([\p{Han}A-Za-z0-9_]{2,24})`)
	reTelegramID   = regexp.MustCompile(`^(?:5_\d{6,}|\d{5,})$`)
	reEpisodeTail  = regexp.MustCompile(`(?i)[\s._\-]*(?:S\d{1,2}E\d{1,3}|EP?\d{1,3}|Part[\s._-]?\d{1,2}|CD\d{1,2}|第\d+[集话部期]|[\(（]\d{1,3}[\)）]|_\d{1,3}|-\d{1,3})$`)

	seriesBlacklist = map[string]bool{
		"video": true, "movie": true, "new": true, "mp4": true, "img": true, "pic": true,
		"photo": true, "image": true, "media": true, "file": true, "files": true,
		"download": true, "downloads": true, "temp": true, "test": true, "other": true,
		"视频": true, "图片": true, "合集": true, "资源": true, "新建文件夹": true, "其他": true,
	}

	systemDirNames = map[string]bool{
		"@eadir": true, "#recycle": true, "@recycle": true, "$recycle.bin": true,
		"system volume information": true, "lost+found": true,
	}

	inProgressExts = map[string]bool{
		".part": true, ".!qb": true, ".aria2": true, ".crdownload": true, ".tmp": true, ".downloading": true,
	}
)

// ExtractDateSelf extracts date strictly from the item's own name (S-RUL-06).
// Never borrows year from parent download/extract shell directories.
func ExtractDateSelf(name string, strongSceneTags []string) rules.DateFact {
	var df rules.DateFact
	lower := strings.ToLower(name)
	for _, tag := range strongSceneTags {
		if tag != "" && strings.Contains(lower, strings.ToLower(tag)) {
			df.StrongSceneTag = true
			break
		}
	}

	// 1. YYYY[-./年]M[-./月]D日?
	if m := reYMD.FindStringSubmatch(name); len(m) == 4 {
		y, mo, d := atoi(m[1]), atoi(m[2]), atoi(m[3])
		if validYMD(y, mo, d) {
			df.Present, df.Year, df.Month, df.Day = true, y, mo, d
			df.Strength, df.Source = "strong", "self"
			return df
		}
	}
	// 2. YYYYMMDD
	if m := reYMDCompact.FindStringSubmatch(name); len(m) == 4 {
		y, mo, d := atoi(m[1]), atoi(m[2]), atoi(m[3])
		if validYMD(y, mo, d) {
			df.Present, df.Year, df.Month, df.Day = true, y, mo, d
			df.Strength, df.Source = "strong", "self"
			return df
		}
	}
	// 3. YYYY[-./年]M月?
	if m := reYM.FindStringSubmatch(name); len(m) == 3 {
		y, mo := atoi(m[1]), atoi(m[2])
		if y >= 1980 && y <= 2099 && mo >= 1 && mo <= 12 {
			df.Present, df.Year, df.Month = true, y, mo
			df.Strength, df.Source = "strong", "self"
			return df
		}
	}
	// 4. YYYY年?
	if m := reYear.FindStringSubmatch(name); len(m) == 2 {
		y := atoi(m[1])
		if y >= 1980 && y <= 2099 {
			df.Present, df.Year = true, y
			df.Strength, df.Source = "weak", "self"
			return df
		}
	}
	// 5. MM[-./月]DD日? (only MM-DD, no year)
	if m := reMMDD.FindStringSubmatch(name); len(m) == 3 {
		mo, d := atoi(m[1]), atoi(m[2])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			df.Present, df.Month, df.Day = true, mo, d
			df.Strength, df.Source = "weak", "self"
			return df
		}
	}
	return df
}

// ApplyYearOverrides fills missing year from explicit year_overrides (nearest ancestor Ref first, then keyword fallback, S-RUL-06).
func ApplyYearOverrides(df rules.DateFact, ancestors []storage.DirNode, itemName string, overrides []rules.YearOverride) rules.DateFact {
	if df.Year > 0 || len(overrides) == 0 {
		return df
	}
	// 1. Nearest ancestor ref match (ancestors ordered nearest-first)
	for _, anc := range ancestors {
		for _, ov := range overrides {
			if ov.Ref == "" || ov.Year <= 0 {
				continue
			}
			if anc.Ref == ov.Ref || "cid:"+anc.Ref == ov.Ref || anc.RelPath == ov.Ref {
				df.Present = true
				df.Year = ov.Year
				df.Source = "override"
				if df.Strength == "" {
					df.Strength = "weak"
				}
				return df
			}
		}
	}
	// 2. Keyword fallback on ancestors (nearest first) then item name
	searchStrings := make([]string, 0, len(ancestors)+1)
	for _, anc := range ancestors {
		searchStrings = append(searchStrings, anc.Name)
	}
	searchStrings = append(searchStrings, itemName)
	for _, s := range searchStrings {
		sl := strings.ToLower(s)
		for _, ov := range overrides {
			if ov.Keyword == "" || ov.Year <= 0 {
				continue
			}
			if strings.Contains(sl, strings.ToLower(ov.Keyword)) {
				df.Present = true
				df.Year = ov.Year
				df.Source = "override"
				if df.Strength == "" {
					df.Strength = "weak"
				}
				return df
			}
		}
	}
	return df
}

// ExtractSeriesKey derives a normalized series grouping key enforcing S-RUL-07 guards.
func ExtractSeriesKey(name string, isDir bool) string {
	stem, _ := rules.SafeFileExt(name, isDir)
	stem = strings.TrimSpace(stem)
	if stem == "" {
		return ""
	}
	// For long marketing titles (> 28 runes), extract explicit #Creator hashtag if present.
	if len([]rune(stem)) > 28 {
		if m := reCreatorTag.FindStringSubmatch(stem); len(m) == 2 {
			cand := strings.TrimSpace(m[1])
			if isValidSeriesKey(cand) {
				return cand
			}
		}
		return ""
	}
	base := strings.TrimSpace(reEpisodeTail.ReplaceAllString(stem, ""))
	if base == "" || base == stem {
		// Also accept #Creator even in shorter titles
		if m := reCreatorTag.FindStringSubmatch(stem); len(m) == 2 && isValidSeriesKey(m[1]) {
			return strings.TrimSpace(m[1])
		}
		return ""
	}
	if !isValidSeriesKey(base) {
		return ""
	}
	return base
}

func isValidSeriesKey(cand string) bool {
	c := strings.TrimSpace(cand)
	if len([]rune(c)) < 2 {
		return false
	}
	if seriesBlacklist[strings.ToLower(c)] {
		return false
	}
	if reTelegramID.MatchString(c) {
		return false
	}
	allDigits := true
	for _, r := range c {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	return !allDigits
}

// IsCollectionName checks §6.3 collection naming patterns.
func IsCollectionName(name string) bool {
	return reCollection.MatchString(name)
}

// IsDateShellDir checks whether name matches YYYY-MM-DD.
func IsDateShellDir(name string) bool {
	return reDateShellDir.MatchString(strings.TrimSpace(name))
}

// IsHardExcluded checks system dirs, hidden items, Loom/Sorter internal dirs (§6.3).
func IsHardExcluded(name string, includeHidden bool) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return true
	}
	if systemDirNames[low] || strings.HasPrefix(low, ".trash-") {
		return true
	}
	if low == ".sorter-trash" || low == ".sorter-quarantine" || low == ".loom-work" || low == ".loom-handoff" || strings.HasPrefix(low, ".ark-stage-") || name == "原包留存" {
		return true
	}
	if !includeHidden && strings.HasPrefix(name, ".") {
		return true
	}
	return false
}

// IsInProgressDownload checks whether a file name carries an active download temp suffix.
func IsInProgressDownload(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return inProgressExts[ext]
}

// AgeDaysFromUTC computes whole days elapsed between mtimeRFC3339 and now.
func AgeDaysFromUTC(mtime string, now time.Time) int {
	if mtime == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, mtime)
	if err != nil {
		return 0
	}
	d := int(now.Sub(t).Hours() / 24)
	if d < 0 {
		return 0
	}
	return d
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func validYMD(y, m, d int) bool {
	if y < 1980 || y > 2099 || m < 1 || m > 12 || d < 1 || d > 31 {
		return false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return t.Year() == y && int(t.Month()) == m && t.Day() == d
}
