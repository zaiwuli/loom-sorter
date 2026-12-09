package rules

// DefaultRuleSetYAML returns the built-in sorter.rules/v1 starter configuration matching §6.1.
func DefaultRuleSetYAML() string {
	return `schema: sorter.rules/v1
version: 1
defaults:
  conflict: skip
  dir_conflict: merge_into
  max_depth: 6
  collection_policy: keep_whole
  split_photo_set: false
  auto_clean_empty_dirs: true
  date_prefix_format: auto
  delete_before_year: 2020
  max_auto_items: 50
year_overrides: []
protected_dirs:
  - 离线下载
  - 解压输出
  - 原包留存
  - 过渡待定
strong_scene_tags:
  - 酒店
  - 偷拍
  - 探花
  - 民宿
media_extensions:
  video: [.mp4, .mkv, .avi, .mov, .wmv, .flv, .ts, .m2ts, .m4v, .rmvb, .webm, .mpg, .mpeg]
  image: [.jpg, .jpeg, .png, .webp, .gif, .bmp, .heic, .avif]
  audio: [.mp3, .flac, .wav, .aac, .m4a, .ogg]
  subtitle: [.srt, .ass, .ssa, .vtt, .sub, .sup, .idx, .nfo]
  archive: [.zip, .rar, .7z, .tar, .gz, .tgz, .bz2, .xz, .001]
hash_lists:
  junk_blacklist: []
name_pipeline:
  - id: strip-url-prefix
    op: strip_regex
    repeat: 5
    pattern: '(?i)^(?:\[email[\s\xa0]+protected\]@*\s*|https?://[^\s/]+[/\s@_-]*|(?:www\.)?[a-z0-9][a-z0-9.-]*\.(?:com|net|org|la|cc|tv|me|vip|xyz|top|info|club|cn)(?:[@_\-\s\[]+|$))'
  - id: drop-emoji
    op: remove_emoji
  - id: strip-prefixes
    op: strip_literals
    literals: ['新片推荐', '最新流出', 'HD增强版']
  - id: strip-today
    op: strip_regex
    pattern: '(?:[【\[]\s*今日\s*\d{1,2}\s*[-./月]\s*\d{1,2}\s*日?\s*[】\]]|今日\s*\d{1,2}\s*月\s*\d{1,2}\s*日)'
  - id: drop-dup-date
    op: remove_redundant_date
    preserve_mmdd_without_year: true
  - id: trailing-idx
    op: strip_regex
    enabled: false
    pattern: '(?:\s*[\(（]\d{1,3}[\)）])$'
  - id: meaningless
    op: clear_if_regex
    pattern: '(?i)^(?:img[_\-]?\d+|mp4[_\-]?\d+|vid[_\-]?\d+|v\d+|p\d+|\d{1,12}|video|movie|new)$'
  - id: emit-date-prefix
    op: prepend_date
    format: auto
  - id: sanitize
    op: sanitize_fs
  - id: truncate
    op: truncate_bytes
    max: 200
    keep_anchors: [episode, year, resolution]
rules:
  - id: junk-sha1-and-ads
    tier: junk
    priority: 10
    match:
      any:
        - sha1_in: junk_blacklist
        - ext_in: [.html, .htm, .mht, .txt, .xlsx, .url, .apk, .lnk]
        - all:
            - name_contains_any: ['新址', '防迷路', '推广', '广告']
            - size_between: [1, 20971520]
        - all:
            - media_type_in: [video]
            - size_between: [1, 104857600]
    action:
      type: trash
  - id: quarantine-old-and-dup
    tier: quarantine
    priority: 20
    match:
      any:
        - fact: duplicate
        - fact: date.year_lt_threshold
    action:
      type: quarantine
      subdir: '{quarantine_reason}'
  - id: archive-files
    tier: explicit
    priority: 200
    match:
      all:
        - media_type_in: [archive]
    action:
      type: move
      target: '压缩包'
    keep_name: true
    auto_safe: true
  - id: strong-date-tree
    tier: pattern
    priority: 400
    match:
      all:
        - fact: date.strong_scene_tag
        - fact: date.has_year
    action:
      type: move
      target: '日期归档/{date.y}年/{date.y}-{date.m|default:00}'
    auto_safe: true
  - id: date-tree
    tier: pattern
    priority: 500
    match:
      all:
        - fact: date.has_year
    action:
      type: move
      target: '按日期/{date.y}年/{date.y}-{date.m|default:00}'
    auto_safe: true
  - id: date-mmdd-only
    tier: pattern
    priority: 510
    match:
      all:
        - fact: date.only_mmdd
    action:
      type: move
      target: '仅标注月日_无年份'
      review_required: true
  - id: series-group
    tier: pattern
    priority: 600
    match:
      all:
        - fact: series.present
    action:
      type: group_series
      target: '系列合集/{series_key}'
    auto_safe: true
  - id: fallback
    tier: fallback
    priority: 9999
    action:
      type: move
      target: '过渡待定'
      review_required: true
`
}
