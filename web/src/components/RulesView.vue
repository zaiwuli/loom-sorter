<script setup>
import { ref, computed, onMounted } from 'vue'
import { api } from '../api'
import PluginIcon from './PluginIcon.vue'

const emit = defineEmits(['toast'])

const subTab = ref('categories') // categories | rename | safety
const formModel = ref(null)
const previousVer = ref(0)
const saving = ref(false)

const protectedDirsText = ref('')
const strongTagsText = ref('')
const sampleName = ref('[email protected]@ 新片推荐 2026-05-01 酒店测试作品.mp4')
const testResult = ref(null)

const ACTION_CN = {
  move: '移动到分类目录',
  rename: '仅重命名',
  group_series: '按系列归类',
  flatten_shell: '展开外壳目录',
  skip: '保持在原位不动',
  quarantine: '移入待核对区',
  trash: '清理到回收站（保留30天）'
}

const PIPELINE_LABEL = {
  'strip-url-prefix': { title: '清理开头网址与邮箱广告', desc: '自动去掉文件名开头的网址、域名和邮箱前缀' },
  'drop-emoji': { title: '去掉表情符号 (Emoji)', desc: '自动清除文件名中的各类表情符号' },
  'strip-prefixes': { title: '清理指定推广词', desc: '去掉常见广告词（多个词用逗号隔开）' },
  'strip-today': { title: '清理「今日 XX月XX日」标签', desc: '去掉发布者附带的今日日期前缀' },
  'drop-dup-date': { title: '去掉重复日期', desc: '避免文件名中出现两次相同日期' },
  'trailing-idx': { title: '清理末尾序号 (1) / (2)', desc: '可选去掉末尾多余的数字括号' },
  'meaningless': { title: '识别无意义文件名', desc: '如 img_001、vid_123 这类纯编号文件名' },
  'emit-date-prefix': { title: '统一添加日期前缀', desc: '按选定格式把提取到的日期放在文件名开头' },
  'sanitize': { title: '自动替换非法字符', desc: '避免出现系统不允许的特殊符号' },
  'truncate': { title: '超长文件名自动截断', desc: '保留年份、集数和清晰度等关键信息' }
}

const RULE_NAME_CN = {
  'archive-author': '压缩包 · 大神与作者',
  'archive-hotel': '压缩包 · 酒店与场景',
  'archive-leak': '压缩包 · 私拍与泄密',
  'archive-tanhua': '压缩包 · 约拍与探花',
  'archive-files': '其他压缩包兜底',
  'author-tangbohu': '作者专题 · 唐伯虎',
  'author-yuge': '作者专题 · 鱼哥',
  'author-shanjisuiyue': '作者专题 · 山鸡岁月',
  'author-weixiaobao': '作者专题 · 韦小宝',
  'author-simage': '作者专题 · SIMAGE',
  'strong-date-tree': '强场景标签按年月归档',
  'theme-leak': '主题分类 · 私拍泄密',
  'theme-tanhua': '主题分类 · 约拍探花',
  'theme-selfie': '主题分类 · 自拍与散片',
  'pure-gallery': '纯图片图集归档',
  'date-tree': '带年份文件按年月归档',
  'date-mmdd-only': '仅含月日（无年份）归档',
  'series-group': '同系列文件自动聚拢',
  'fallback': '未匹配到分类时的默认位置'
}

// Extract editable simple fields EVEN when rule.match is wrapped in match.all: [...]
function extractRuleMatchFields(match) {
  const out = {
    contains: [],
    regex: '',
    mediaType: '',
    extIn: [],
    facts: [],
    uneditable: false
  }
  if (!match) return out

  const inspectLeaf = (m) => {
    if (!m) return
    if (m.any?.length || m.none?.length || m.all?.length) {
      out.uneditable = true
      return
    }
    if (m.name_contains_any?.length) out.contains.push(...m.name_contains_any)
    if (m.name_regex) out.regex = m.name_regex
    if (m.media_type_in?.length) out.mediaType = m.media_type_in[0]
    if (m.ext_in?.length) out.extIn.push(...m.ext_in)
    if (m.fact) out.facts.push(m.fact)
    if (m.sha1_in || m.size_between?.length || m.path_contains_any?.length || m.parent_contains_any?.length) {
      out.uneditable = true
    }
  }

  if (match.all?.length) {
    for (const sub of match.all) inspectLeaf(sub)
  } else {
    inspectLeaf(match)
  }
  return out
}

function hydrateFromRuleset(rs) {
  if (!rs) return
  const clone = JSON.parse(JSON.stringify(rs))
  clone.defaults = clone.defaults || {}
  clone.name_pipeline = (clone.name_pipeline || []).map((st) => ({
    ...st,
    enabled: st.enabled !== false,
    _literalsText: (st.literals || []).join(', ')
  }))
  clone.rules = (clone.rules || []).map((r) => {
    const f = extractRuleMatchFields(r.match)
    return {
      ...r,
      enabled: r.enabled !== false,
      action: r.action || { type: 'move', target: '' },
      _containsText: f.contains.join(', '),
      _regex: f.regex,
      _mediaType: f.mediaType,
      _extInText: f.extIn.join(', '),
      _facts: f.facts,
      _uneditable: f.uneditable
    }
  })
  formModel.value = clone
  protectedDirsText.value = (clone.protected_dirs || []).join(', ')
  strongTagsText.value = (clone.strong_scene_tags || []).join(', ')
}

function buildRulesetPayload() {
  const rs = JSON.parse(JSON.stringify(formModel.value))
  rs.protected_dirs = protectedDirsText.value.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean)
  rs.strong_scene_tags = strongTagsText.value.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean)

  // Rebuild name_pipeline
  rs.name_pipeline = (rs.name_pipeline || []).map((st) => {
    const out = { ...st }
    delete out._literalsText
    if (out.op === 'strip_literals') {
      out.literals = (st._literalsText || '').split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean)
    }
    if (out.op === 'prepend_date' && rs.defaults?.date_prefix_format) {
      out.format = rs.defaults.date_prefix_format
    }
    return out
  })

  // Rebuild rules preserving exact semantics while writing back edited keywords / regex / media_type / ext
  rs.rules = (rs.rules || []).map((r) => {
    const out = {
      id: r.id,
      tier: r.tier,
      priority: Number(r.priority) || 100,
      enabled: r.enabled !== false,
      action: {
        type: r.action?.type || 'move',
        target: r.action?.target || undefined,
        subdir: r.action?.subdir || undefined,
        review_required: !!r.action?.review_required || undefined
      },
      keep_name: !!r.keep_name || undefined,
      auto_safe: !!r.auto_safe || undefined
    }
    if (r.scope) out.scope = r.scope
    if (r.unless && r.unless.length) out.unless = r.unless

    if (r._uneditable) {
      out.match = r.match
      return out
    }

    const parts = []
    if (r._mediaType) {
      parts.push({ media_type_in: [r._mediaType] })
    }
    const exts = (r._extInText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
    if (exts.length) {
      parts.push({ ext_in: exts })
    }
    const contains = (r._containsText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
    if (contains.length) {
      parts.push({ name_contains_any: contains })
    }
    if ((r._regex || '').trim()) {
      parts.push({ name_regex: r._regex.trim() })
    }
    for (const fct of r._facts || []) {
      parts.push({ fact: fct })
    }

    if (parts.length === 1) {
      out.match = parts[0]
    } else if (parts.length > 1) {
      out.match = { all: parts }
    }
    return out
  })

  return rs
}

// All user-facing classification rules (explicit + pattern + fallback, excluding internal junk/quarantine)
const classificationRules = computed(() => {
  if (!formModel.value?.rules) return []
  return formModel.value.rules
    .map((r, idx) => ({ r, idx }))
    .filter(({ r }) => r.action?.type !== 'trash' && r.action?.type !== 'quarantine')
})

const editablePipelineSteps = computed(() => {
  if (!formModel.value?.name_pipeline) return []
  return formModel.value.name_pipeline.filter((st) =>
    ['strip_regex', 'strip_literals', 'remove_emoji', 'clear_if_regex', 'remove_redundant_date'].includes(st.op)
  )
})

const junkCleanEnabled = computed({
  get() {
    if (!formModel.value?.rules) return true
    const junkRules = formModel.value.rules.filter((r) => r.action?.type === 'trash')
    return junkRules.length === 0 || junkRules.some((r) => r.enabled)
  },
  set(val) {
    if (!formModel.value?.rules) return
    for (const r of formModel.value.rules) {
      if (r.action?.type === 'trash') r.enabled = val
    }
  }
})

const quarantineEnabled = computed({
  get() {
    if (!formModel.value?.rules) return true
    const qRules = formModel.value.rules.filter((r) => r.action?.type === 'quarantine')
    return qRules.length === 0 || qRules.some((r) => r.enabled)
  },
  set(val) {
    if (!formModel.value?.rules) return
    for (const r of formModel.value.rules) {
      if (r.action?.type === 'quarantine') r.enabled = val
    }
  }
})

function ruleTitle(r) {
  if (RULE_NAME_CN[r.id]) return RULE_NAME_CN[r.id]
  if (r.action?.target) return `归类 · ${r.action.target}`
  return '自定义分类规则'
}

function addClassificationRule() {
  if (!formModel.value) return
  const n = (formModel.value.rules || []).length + 1
  // Insert right after junk/quarantine rules so new rules take priority
  let insertAt = formModel.value.rules.findIndex((r) => r.tier !== 'guard' && r.tier !== 'junk' && r.tier !== 'quarantine')
  if (insertAt < 0) insertAt = 0
  formModel.value.rules.splice(insertAt, 0, {
    id: `custom-rule-${n}`,
    tier: 'explicit',
    priority: 105,
    enabled: true,
    action: { type: 'move', target: '我的自定义分类' },
    keep_name: false,
    auto_safe: true,
    _containsText: '',
    _regex: '',
    _mediaType: '',
    _extInText: '',
    _facts: [],
    _uneditable: false
  })
}

function addRegexCleanStep() {
  if (!formModel.value) return
  const n = (formModel.value.name_pipeline || []).length + 1
  formModel.value.name_pipeline.unshift({
    id: `custom-regex-${n}`,
    op: 'strip_regex',
    enabled: true,
    pattern: '',
    _literalsText: ''
  })
}

function removePipelineStep(id) {
  if (!formModel.value?.name_pipeline) return
  formModel.value.name_pipeline = formModel.value.name_pipeline.filter((st) => st.id !== id)
}

function removeRule(idx) {
  formModel.value.rules.splice(idx, 1)
}

async function load() {
  try {
    const [cur, vers] = await Promise.all([api('/api/v1/rules'), api('/api/v1/rules/versions')])
    hydrateFromRuleset(cur.ruleset)
    const list = vers.items || []
    previousVer.value = list.length > 1 ? list[1].version : 0
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function saveRules() {
  saving.value = true
  try {
    const res = await api('/api/v1/rules', {
      method: 'PUT',
      body: { ruleset: buildRulesetPayload(), summary: '更新分类与清洗规则' }
    })
    hydrateFromRuleset(res.ruleset)
    emit('toast', '规则已保存并生效')
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function undoLastChange() {
  if (!previousVer.value) return
  try {
    await api('/api/v1/rules/restore', { method: 'POST', body: { version: previousVer.value } })
    emit('toast', '已恢复到上一版本规则')
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function runLiveTest() {
  if (!formModel.value) return
  try {
    const rendered = await api('/api/v1/rules/render', { method: 'POST', body: { ruleset: buildRulesetPayload() } })
    testResult.value = await api('/api/v1/rules/test', {
      method: 'POST',
      body: {
        body_yaml: rendered.body_yaml,
        sample_name: sampleName.value,
        size: 250000000
      }
    })
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div v-if="formModel" class="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_320px] gap-4 items-start">
    <!-- Left Main Panel -->
    <section class="loom-panel rounded-xl p-4 space-y-4 text-xs">
      <!-- Top Bar: 3 Plain Sub-Tabs + Save -->
      <div class="flex flex-wrap items-center justify-between gap-2.5 border-b border-subtle pb-3">
        <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
          <button
            v-for="t in [
              { key: 'categories', label: `分类与正则 (${classificationRules.length})` },
              { key: 'rename', label: '文件名清洗与正则' },
              { key: 'safety', label: '安全与保护' }
            ]"
            :key="t.key"
            type="button"
            class="h-7 px-3 rounded-md font-medium transition-colors cursor-pointer"
            :class="subTab === t.key ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
            @click="subTab = t.key"
          >
            {{ t.label }}
          </button>
        </div>

        <div class="flex items-center gap-2">
          <button
            v-if="previousVer > 0"
            type="button"
            class="h-8 px-3 rounded-lg border border-subtle bg-surface text-ink-secondary hover:text-ink cursor-pointer"
            @click="undoLastChange"
          >
            恢复到上一版本
          </button>
          <button
            type="button"
            :disabled="saving"
            class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white font-semibold cursor-pointer disabled:opacity-50"
            @click="saveRules"
          >
            {{ saving ? '保存中...' : '保存修改' }}
          </button>
        </div>
      </div>

      <!-- ============================================================ -->
      <!-- SUB-TAB 1: ALL EDITABLE CLASSIFICATION & REGEX RULES         -->
      <!-- ============================================================ -->
      <div v-if="subTab === 'categories'" class="space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="text-ink-muted">
            已展示全部内置和自定义分类（按从上到下顺序匹配），都可以直接开关、改关键词、改正则或改目标文件夹
          </div>
          <button
            type="button"
            class="h-8 px-3 rounded-lg bg-accent/10 text-accent hover:bg-accent/15 font-semibold flex items-center gap-1 cursor-pointer shrink-0"
            @click="addClassificationRule"
          >
            <PluginIcon icon="plus" class="w-3.5 h-3.5" />
            <span>加一条分类规则</span>
          </button>
        </div>

        <div class="space-y-2.5 max-h-[62vh] overflow-y-auto loom-scroll pr-1">
          <div
            v-for="{ r, idx } in classificationRules"
            :key="r.id + idx"
            class="p-3.5 rounded-xl border border-subtle bg-subtle/15 space-y-2.5 transition-opacity"
            :class="!r.enabled ? 'opacity-55' : ''"
          >
            <!-- Row Header -->
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="flex items-center gap-2 min-w-0">
                <input v-model="r.enabled" type="checkbox" class="h-4 w-4 rounded cursor-pointer shrink-0" />
                <span class="font-semibold text-ink truncate">{{ ruleTitle(r) }}</span>
                <span v-if="r._facts?.length" class="px-1.5 py-0.5 rounded bg-subtle text-ink-muted text-[10px]">
                  自动识别条件
                </span>
              </div>
              <div class="flex items-center gap-2 shrink-0">
                <label class="inline-flex items-center gap-1 text-[11px] text-ink-secondary cursor-pointer">
                  <input v-model="r.keep_name" type="checkbox" />
                  <span>保留原名</span>
                </label>
                <button
                  v-if="r.tier !== 'fallback'"
                  type="button"
                  class="text-ink-muted hover:text-red-600 p-1 cursor-pointer"
                  aria-label="删除这条规则"
                  @click="removeRule(idx)"
                >
                  <PluginIcon icon="trash" class="w-3.5 h-3.5" />
                </button>
              </div>
            </div>

            <!-- Target folder & Media Type -->
            <div class="grid grid-cols-1 md:grid-cols-3 gap-2">
              <label class="space-y-1 md:col-span-2">
                <span class="text-[11px] text-ink-muted">放到哪个目标文件夹（相对于成品总目录）</span>
                <input
                  v-model="r.action.target"
                  placeholder="例如：主题视频/私拍泄密 或 日期归档/{date.y}年"
                  class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono"
                />
              </label>
              <label class="space-y-1">
                <span class="text-[11px] text-ink-muted">适用文件类型</span>
                <select v-model="r._mediaType" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface">
                  <option value="">全部文件</option>
                  <option value="video">仅视频</option>
                  <option value="archive">仅压缩包</option>
                  <option value="image">仅图片</option>
                  <option value="audio">仅音频</option>
                </select>
              </label>
            </div>

            <!-- Editable Keywords + Regex + Extensions (unless fallback) -->
            <div v-if="r.tier !== 'fallback'" class="grid grid-cols-1 md:grid-cols-2 gap-2">
              <label class="space-y-1">
                <span class="text-[11px] text-ink-muted">文件名包含关键词（多个用逗号隔开）</span>
                <input
                  v-model="r._containsText"
                  placeholder="例如：唐伯虎, 酒店, 精品"
                  class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface"
                />
              </label>
              <label class="space-y-1">
                <span class="text-[11px] text-ink-muted">正则表达式匹配（选填，支持高级正则）</span>
                <input
                  v-model="r._regex"
                  placeholder="例如：(?i)(hotel|酒店)\d+"
                  class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono"
                />
              </label>
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================ -->
      <!-- SUB-TAB 2: FILENAME CLEANUP & REGEX PIPELINE                 -->
      <!-- ============================================================ -->
      <div v-else-if="subTab === 'rename'" class="space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="text-ink-muted">
            整理时自动清洗文件名中的网址广告、多余标签、表情符号，可直接修改或新增正则
          </div>
          <button
            type="button"
            class="h-8 px-3 rounded-lg bg-accent/10 text-accent hover:bg-accent/15 font-semibold flex items-center gap-1 cursor-pointer shrink-0"
            @click="addRegexCleanStep"
          >
            <PluginIcon icon="plus" class="w-3.5 h-3.5" />
            <span>新增去广告正则</span>
          </button>
        </div>

        <label class="block p-3 rounded-xl border border-subtle bg-subtle/20 space-y-1">
          <span class="font-medium text-ink">日期前缀添加格式</span>
          <select v-model="formModel.defaults.date_prefix_format" class="w-full sm:w-64 h-8 px-2.5 rounded-lg border border-subtle bg-surface block">
            <option value="auto">自动（有完整日期就加在开头）</option>
            <option value="ym">只加年月（如 2026-05）</option>
            <option value="year">只加年份（如 2026）</option>
            <option value="none">不自动添加日期前缀</option>
          </select>
        </label>

        <div class="space-y-2.5 max-h-[55vh] overflow-y-auto loom-scroll pr-1">
          <div
            v-for="st in editablePipelineSteps"
            :key="st.id"
            class="p-3.5 rounded-xl border border-subtle bg-surface space-y-2"
            :class="!st.enabled ? 'opacity-55' : ''"
          >
            <div class="flex items-center justify-between gap-2">
              <label class="flex items-center gap-2 cursor-pointer">
                <input v-model="st.enabled" type="checkbox" class="h-4 w-4 rounded" />
                <span class="font-semibold text-ink">{{ PIPELINE_LABEL[st.id]?.title || '自定义去广告正则' }}</span>
              </label>
              <button
                v-if="String(st.id || '').startsWith('custom-')"
                type="button"
                class="text-ink-muted hover:text-red-600 p-1 cursor-pointer"
                aria-label="删除正则"
                @click="removePipelineStep(st.id)"
              >
                <PluginIcon icon="trash" class="w-3.5 h-3.5" />
              </button>
            </div>
            <div v-if="PIPELINE_LABEL[st.id]?.desc" class="text-[11px] text-ink-muted">
              {{ PIPELINE_LABEL[st.id].desc }}
            </div>

            <input
              v-if="st.op === 'strip_regex' || st.op === 'clear_if_regex'"
              v-model="st.pattern"
              placeholder="输入正则表达式，例如 (?i)\[广告.*?\]"
              class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-subtle/20 font-mono text-xs"
            />
            <input
              v-else-if="st.op === 'strip_literals'"
              v-model="st._literalsText"
              placeholder="多个词用逗号隔开，例如：新片推荐, 最新流出, HD增强版"
              class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-subtle/20 text-xs"
            />
          </div>
        </div>
      </div>

      <!-- ============================================================ -->
      <!-- SUB-TAB 3: SAFETY & PROTECTION                               -->
      <!-- ============================================================ -->
      <div v-else class="space-y-3.5">
        <div class="divide-y divide-subtle border border-subtle rounded-xl overflow-hidden">
          <label class="px-3.5 py-3 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">自动清理推广 / 广告垃圾</div>
              <div class="text-[11px] text-ink-muted">网页链接、广告图、推广文本自动移入回收站（保留30天，不硬删）</div>
            </div>
            <input v-model="junkCleanEnabled" type="checkbox" class="h-4 w-4 rounded shrink-0" />
          </label>
          <label class="px-3.5 py-3 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">重复文件与过旧资源归入待核对区</div>
              <div class="text-[11px] text-ink-muted">发现重复文件或早于下方设定年份的文件，先放进待核对区由你确认</div>
            </div>
            <input v-model="quarantineEnabled" type="checkbox" class="h-4 w-4 rounded shrink-0" />
          </label>
          <label class="px-3.5 py-3 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">文件移走后自动删除空文件夹</div>
              <div class="text-[11px] text-ink-muted">整理完自动清理留下的空壳文件夹</div>
            </div>
            <input v-model="formModel.defaults.auto_clean_empty_dirs" type="checkbox" class="h-4 w-4 rounded shrink-0" />
          </label>
          <label class="px-3.5 py-3 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">多文件合集包默认整包移动</div>
              <div class="text-[11px] text-ink-muted">写真图集、多集套包直接整个搬走，不拆散里面的文件</div>
            </div>
            <input
              :checked="formModel.defaults.collection_policy === 'keep_whole'"
              type="checkbox"
              class="h-4 w-4 rounded shrink-0"
              @change="formModel.defaults.collection_policy = $event.target.checked ? 'keep_whole' : 'split'"
            />
          </label>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">遇到同名文件怎么处理</span>
            <select v-model="formModel.defaults.conflict" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface">
              <option value="skip">跳过不动（绝不覆盖）</option>
              <option value="rename_suffix">自动加 (2) 保留两份</option>
            </select>
          </label>
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">早于该年份归入待核对区</span>
            <input v-model.number="formModel.defaults.delete_before_year" type="number" min="1990" max="2035" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
          </label>
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">不想被移动的受保护文件夹（逗号分隔）</span>
            <input v-model="protectedDirsText" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface" />
          </label>
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">优先按年月归档的场景词（逗号分隔）</span>
            <input v-model="strongTagsText" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface" />
          </label>
        </div>
      </div>
    </section>

    <!-- Right Live Tester -->
    <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
      <div>
        <h3 class="text-sm font-semibold text-ink">放个文件名试试</h3>
        <p class="text-[11px] text-ink-muted mt-0.5">改完分类或正则后不用保存就能直接试跑看效果</p>
      </div>
      <input
        v-model="sampleName"
        placeholder="输入任意文件名..."
        class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface"
        @keyup.enter="runLiveTest"
      />
      <button
        type="button"
        class="w-full h-9 rounded-lg bg-accent hover:bg-accent-hover text-white font-semibold cursor-pointer"
        @click="runLiveTest"
      >
        测试归类与改名效果
      </button>

      <div v-if="testResult" class="p-3.5 rounded-xl bg-subtle/35 border border-subtle space-y-2">
        <div class="flex items-center justify-between gap-2">
          <span class="text-ink-muted">整理方式</span>
          <span class="font-semibold text-accent">{{ ACTION_CN[testResult.decision.action] || testResult.decision.action }}</span>
        </div>
        <div class="flex items-start justify-between gap-2">
          <span class="text-ink-muted shrink-0">归类目录</span>
          <span class="text-ink font-medium text-right break-all">{{ testResult.decision.target || '留在原文件夹' }}</span>
        </div>
        <div class="flex items-start justify-between gap-2">
          <span class="text-ink-muted shrink-0">清洗后文件名</span>
          <span class="text-ink text-right break-all">{{ testResult.decision.name_after }}</span>
        </div>
      </div>
    </section>
  </div>
</template>
