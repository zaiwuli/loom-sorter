package rules

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DateFact holds self-extracted or overridden date metadata for an item.
type DateFact struct {
	Present        bool   `json:"present"`
	Year           int    `json:"y,omitempty"`
	Month          int    `json:"m,omitempty"`
	Day            int    `json:"d,omitempty"`
	Strength       string `json:"strength,omitempty"` // strong | weak
	Source         string `json:"source,omitempty"`   // self | override
	StrongSceneTag bool   `json:"strong_scene_tag,omitempty"`
}

// PipelineStep captures one operator's before/after transformation for UI step preview (S-UI-RUL-03).
type PipelineStep struct {
	OpID   string `json:"op_id"`
	Op     string `json:"op"`
	Before string `json:"before"`
	After  string `json:"after"`
}

var (
	safeExtRe     = regexp.MustCompile(`^\.[a-zA-Z0-9]{1,6}$`)
	fsUnsafeRe    = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
	multiSpaceRe  = regexp.MustCompile(`\s{2,}`)
	trimEdgeRe    = regexp.MustCompile(`^[\s\-_.,;·•|]+|[\s\-_.,;·•|]+$`)
	anchorRegexes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bS\d{1,2}E\d{1,3}\b`),
		regexp.MustCompile(`(?i)\bEP?\d{1,3}\b`),
		regexp.MustCompile(`(?i)\bPart[\s._-]?\d{1,2}\b`),
		regexp.MustCompile(`(?i)\bCD\d{1,2}\b`),
		regexp.MustCompile(`#\d{1,3}\b`),
		regexp.MustCompile(`\((?:19|20)\d{2}\)`),
		regexp.MustCompile(`(?i)\b(?:2160p|1080p|720p|4K|8K|HDR)\b`),
	}
	fullDateStripRe = regexp.MustCompile(`(?:^|[\s\-_.【\[\(（])(?:(?:19|20)\d{2}[-./年]\d{1,2}[-./月]\d{1,2}日?|(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])|(?:19|20)\d{2}[-./年]\d{1,2}月?)(?:[\s\-_.】\]\)）]|$)`)
	mmddDateStripRe = regexp.MustCompile(`(?:^|[\s\-_.【\[\(（])(?:0?[1-9]|1[0-2])[-./月](?:0?[1-9]|[12]\d|3[01])日?(?:[\s\-_.】\]\)）]|$)`)
)

// SafeFileExt enforces S-RUL-05: only recognizes 1-6 ASCII alphanumeric extensions for files,
// preventing domain dots like "example.com" in titles from being treated as file extensions.
func SafeFileExt(name string, isDir bool) (stem string, ext string) {
	if isDir {
		return name, ""
	}
	idx := strings.LastIndex(name, ".")
	if idx <= 0 || idx == len(name)-1 {
		return name, ""
	}
	cand := name[idx:]
	if safeExtRe.MatchString(cand) {
		return name[:idx], cand
	}
	return name, ""
}

// ApplyNamePipeline executes the ordered name_pipeline operators on rawName, enforcing S-RUL-05.
func ApplyNamePipeline(rawName string, isDir bool, date DateFact, defaultFmt string, ops []NameOp) (string, []PipelineStep) {
	stem, ext := SafeFileExt(rawName, isDir)
	cur := stem
	steps := make([]PipelineStep, 0, len(ops))

	for _, op := range ops {
		if !op.IsEnabled() {
			continue
		}
		before := cur
		switch op.Op {
		case "strip_regex":
			re, err := regexp.Compile(op.Pattern)
			if err == nil {
				reps := op.Repeat
				if reps <= 0 {
					reps = 1
				}
				if reps > 10 {
					reps = 10
				}
				for range reps {
					next := strings.TrimSpace(re.ReplaceAllString(cur, ""))
					if next == cur {
						break
					}
					cur = next
				}
			}
		case "remove_emoji":
			cur = stripEmoji(cur)
		case "strip_literals":
			for _, lit := range op.Literals {
				if lit == "" {
					continue
				}
				cur = strings.ReplaceAll(cur, lit, "")
			}
			cur = strings.TrimSpace(cur)
		case "remove_redundant_date":
			fmtMode := defaultFmt
			if fmtMode == "" {
				fmtMode = "auto"
			}
			// Preserve boundaries; never strip MM-DD if there is no year and output format won't write MM-DD (S-RUL-05).
			if date.Year > 0 {
				cur = stripWithBoundary(cur, fullDateStripRe)
				if date.Month > 0 && date.Day > 0 {
					cur = stripWithBoundary(cur, mmddDateStripRe)
				}
			} else if !op.PreserveMMDDWithoutYear {
				cur = stripWithBoundary(cur, mmddDateStripRe)
			}
		case "clear_if_regex":
			if re, err := regexp.Compile(op.Pattern); err == nil {
				if re.MatchString(strings.TrimSpace(cur)) {
					cur = ""
				}
			}
		case "prepend_date":
			fmtMode := op.Format
			if fmtMode == "" {
				fmtMode = defaultFmt
			}
			if prefix := formatDatePrefix(date, fmtMode); prefix != "" {
				trimmed := strings.TrimSpace(cur)
				if trimmed == "" {
					cur = prefix
				} else if !strings.HasPrefix(trimmed, prefix) {
					cur = prefix + " " + trimmed
				}
			}
		case "sanitize_fs":
			cur = sanitizeFS(cur)
		case "truncate_bytes":
			maxB := op.Max
			if maxB <= 0 {
				maxB = 200
			}
			cur = TruncateUTF8WithAnchors(cur, ext, maxB)
		}
		if cur != before {
			steps = append(steps, PipelineStep{OpID: op.ID, Op: op.Op, Before: before, After: cur})
		}
	}

	cur = sanitizeFS(cur)
	if cur == "" {
		// S-RUL-05: fallback to original stem if empty after cleaning
		cur = sanitizeFS(stem)
		if cur == "" {
			cur = stem
		}
	}
	final := cur + ext
	if len(final) > 200 {
		final = TruncateUTF8WithAnchors(cur, ext, 200) + ext
	}
	return final, steps
}

func stripWithBoundary(s string, re *regexp.Regexp) string {
	out := re.ReplaceAllString(s, " ")
	out = multiSpaceRe.ReplaceAllString(out, " ")
	return strings.TrimSpace(trimEdgeRe.ReplaceAllString(out, ""))
}

func formatDatePrefix(d DateFact, mode string) string {
	if !d.Present || mode == "none" {
		return ""
	}
	switch mode {
	case "year":
		if d.Year > 0 {
			return fmt.Sprintf("%04d", d.Year)
		}
	case "ym":
		if d.Year > 0 && d.Month > 0 {
			return fmt.Sprintf("%04d-%02d", d.Year, d.Month)
		}
		if d.Year > 0 {
			return fmt.Sprintf("%04d", d.Year)
		}
	default: // auto
		if d.Year > 0 && d.Month > 0 && d.Day > 0 {
			return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
		}
		if d.Year > 0 && d.Month > 0 {
			return fmt.Sprintf("%04d-%02d", d.Year, d.Month)
		}
		if d.Year > 0 {
			return fmt.Sprintf("%04d", d.Year)
		}
	}
	return ""
}

func stripEmoji(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isEmojiRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(multiSpaceRe.ReplaceAllString(b.String(), " "))
}

func isEmojiRune(r rune) bool {
	return (r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		r == 0xFE0F || r == 0x200D
}

func sanitizeFS(s string) string {
	s = fsUnsafeRe.ReplaceAllString(s, " ")
	s = multiSpaceRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(trimEdgeRe.ReplaceAllString(s, ""))
	// Remove trailing dots/spaces (Windows / SMB safety)
	s = strings.TrimRight(s, ". ")
	return s
}

// TruncateUTF8WithAnchors truncates stem so len(stem)+len(ext) <= maxBytes without breaking UTF-8 runes,
// preserving high-value tail anchors like S01E02, EP3, Part 1, CD2, (2024), 1080p, 4K (S-RUL-05).
func TruncateUTF8WithAnchors(stem, ext string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 200
	}
	budget := maxBytes - len(ext)
	if budget < 16 {
		budget = 16
	}
	if len(stem) <= budget {
		return stem
	}

	// Collect unique trailing anchors present in stem.
	var anchors []string
	seen := make(map[string]struct{})
	for _, re := range anchorRegexes {
		for _, m := range re.FindAllString(stem, -1) {
			key := strings.ToLower(m)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				anchors = append(anchors, m)
			}
		}
	}
	suffix := ""
	if len(anchors) > 0 {
		cand := " " + strings.Join(anchors, " ")
		if len(cand) < budget/2 {
			suffix = cand
		}
	}

	headBudget := budget - len(suffix)
	head := cutUTF8Bytes(stem, headBudget)
	head = strings.TrimRightFunc(head, func(r rune) bool {
		return unicode.IsSpace(r) || r == '-' || r == '_' || r == '.'
	})
	if suffix != "" && strings.Contains(head, strings.TrimSpace(suffix)) {
		return head
	}
	return strings.TrimSpace(head + suffix)
}

func cutUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		_, size := utf8.DecodeRuneInString(s[i:])
		if i+size > maxBytes {
			break
		}
		n = i + size
	}
	return s[:n]
}
