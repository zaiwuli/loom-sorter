<script setup>
import { ref, computed, onMounted } from 'vue'
import { api, fmtTime } from '../api'

const emit = defineEmits(['toast'])

const viewMode = ref('visual') // 'visual' | 'yaml' | 'history'
const yamlBody = ref('')
const ruleset = ref(null)
const currentVer = ref(1)
const versions = ref([])
const patches = ref([])
const summary = ref('')
const saving = ref(false)

// Visual inputs for tag lists
const newSceneTag = ref('')
const newProtectedDir = ref('')
const newRuleKeyword = ref({}) // ruleId -> draft keyword

// Add new category form
const showAddCat = ref(false)
const newCatTarget = ref('专题与作者/')
const newCatKeywords = ref('')
const newCatIsArchive = ref(false)

// Add new year override form
const newYearKeyword = ref('')
const newYearRef = ref('')
const newYearValue = ref(new Date().getFullYear())

// Live test
const sampleName = ref('2025-05-01 酒店测试作品.mp4')
const sampleParent = ref('')
const sampleSize = ref(250000000)
const testResult = ref(null)

async function load() {
  try {
    const [cur, vers, ps] = await Promise.all([
      api('/api/v1/rules'),
      api('/api/v1/rules/versions'),
      api('/api/v1/rule-patches')
    ])
    yamlBody.value = cur.record.body_yaml
    ruleset.value = normalizeRuleSet(cur.ruleset)
    currentVer.value = cur.record.version
    versions.value = vers.items || []
    patches.value = ps.items || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function normalizeRuleSet(rs) {
  const clone = JSON.parse(JSON.stringify(rs || {}))
  clone.defaults = clone.defaults || {}
  clone.protected_dirs = clone.protected_dirs || []
  clone.strong_scene_tags = clone.strong_scene_tags || []
  clone.year_overrides = clone.year_overrides || []
  clone.rules = (clone.rules || []).map((r) => ({
    ...r,
    enabled: r.enabled === undefined ? true : r.enabled
  }))
  return clone
}

function ruleKeywords(rule) {
  if (!rule?.match) return null
  const list = rule.match.all || rule.match.any || []
  for (const c of list) {
    if (Array.isArray(c.name_contains_any)) return c.name_contains_any
  }
  if (Array.isArray(rule.match.name_contains_any)) return rule.match.name_contains_any
  return null
}

function addKeywordToRule(rule) {
  const raw = (newRuleKeyword.value[rule.id] || '').trim()
  if (!raw) return
  let arr = ruleKeywords(rule)
  if (!arr) {
    rule.match = rule.match || {}
    rule.match.all = rule.match.all || []
    arr = []
    rule.match.all.push({ name_contains_any: arr })
  }
  for (const part of raw.split(/[,，、\s]+/)) {
    const kw = part.trim()
    if (kw && !arr.includes(kw)) arr.push(kw)
  }
  newRuleKeyword.value[rule.id] = ''
}

function removeKeywordFromRule(rule, kw) {
  const arr = ruleKeywords(rule)
  if (!arr) return
  const idx = arr.indexOf(kw)
  if (idx >= 0) arr.splice(idx, 1)
}

function addSceneTag() {
  const v = newSceneTag.value.trim()
  if (!v || !ruleset.value) return
  if (!ruleset.value.strong_scene_tags.includes(v)) {
    ruleset.value.strong_scene_tags.push(v)
  }
  newSceneTag.value = ''
}

function removeSceneTag(tag) {
  if (!ruleset.value) return
  ruleset.value.strong_scene_tags = ruleset.value.strong_scene_tags.filter((x) => x !== tag)
}

function addProtectedDir() {
  const v = newProtectedDir.value.trim()
  if (!v || !ruleset.value) return
  if (!ruleset.value.protected_dirs.includes(v)) {
    ruleset.value.protected_dirs.push(v)
  }
  newProtectedDir.value = ''
}

function removeProtectedDir(dir) {
  if (!ruleset.value) return
  ruleset.value.protected_dirs = ruleset.value.protected_dirs.filter((x) => x !== dir)
}

function addYearOverride() {
  if (!ruleset.value) return
  const kw = newYearKeyword.value.trim()
  const refVal = newYearRef.value.trim()
  const y = Number(newYearValue.value)
  if ((!kw && !refVal) || !y || y < 1980 || y > 2099) {
    emit('toast', '请填写目录关键词或目录路径，以及有效年份（1980-2099）', 'error')
    return
  }
  ruleset.value.year_overrides.push({
    keyword: kw || undefined,
    ref: refVal || undefined,
    label: kw || refVal,
    year: y
  })
  newYearKeyword.value = ''
  newYearRef.value = ''
}

function removeYearOverride(idx) {
  if (!ruleset.value) return
  ruleset.value.year_overrides.splice(idx, 1)
}

function addNewCategoryRule() {
  if (!ruleset.value) return
  const target = newCatTarget.value.trim().replace(/^\/+|\/+$/g, '')
  const kws = newCatKeywords.value
    .split(/[,，、\n]+/)
    .map((s) => s.trim())
    .filter(Boolean)
  if (!target) {
    emit('toast', '请填写目标文件夹路径（例如：专题与作者/新作者）', 'error')
    return
  }
  if (!kws.length) {
    emit('toast', '请至少填写一个触发关键词', 'error')
    return
  }
  const slug = `custom-${Date.now().toString(36)}`
  const conditions = [{ name_contains_any: kws }]
  if (newCatIsArchive.value) {
    conditions.unshift({ media_type_in: ['archive'] })
  }
  ruleset.value.rules.push({
    id: slug,
    tier: 'explicit',
    priority: newCatIsArchive.value ? 150 : 260,
    enabled: true,
    match: { all: conditions },
    action: { type: 'move', target },
    keep_name: newCatIsArchive.value,
    auto_safe: true
  })
  newCatTarget.value = '专题与作者/'
  newCatKeywords.value = ''
  newCatIsArchive.value = false
  showAddCat.value = false
  emit('toast', '已加入分类列表，别忘了点击右上角「保存配置」生效')
}

function removeCustomRule(ruleId) {
  if (!ruleset.value) return
  ruleset.value.rules = ruleset.value.rules.filter((r) => r.id !== ruleId)
}

function ruleBadge(rule) {
  if (rule.action?.type === 'trash') return { label: '广告回收站', cls: 'bg-red-500/10 text-red-600' }
  if (rule.action?.type === 'quarantine') return { label: '旧档与重复隔离', cls: 'bg-amber-500/10 text-amber-600' }
  if (rule.tier === 'fallback') return { label: '兜底目录', cls: 'bg-subtle text-ink-muted' }
  const tgt = rule.action?.target || ''
  if (tgt.startsWith('压缩包')) return { label: '压缩包分类', cls: 'bg-purple-500/10 text-purple-600' }
  if (tgt.startsWith('专题与作者')) return { label: '专题与作者', cls: 'bg-blue-500/10 text-blue-600' }
  if (tgt.startsWith('日期归档')) return { label: '日期归档', cls: 'bg-emerald-500/10 text-emerald-600' }
  if (tgt.startsWith('图集与套包')) return { label: '纯图集', cls: 'bg-pink-500/10 text-pink-600' }
  if (tgt.startsWith('主题视频')) return { label: '主题视频', cls: 'bg-cyan-500/10 text-cyan-600' }
  return { label: '自定义分类', cls: 'bg-subtle text-ink-secondary' }
}

function ruleFriendlyDesc(rule) {
  if (rule.action?.type === 'trash') return '广告网页、推广文本、推广小文件与短广告视频 → 移入回收站（保留 30 天）'
  if (rule.action?.type === 'quarantine') return '重复文件，或早于上方所设年份的旧文件 → 移入待删除隔离区'
  if (rule.tier === 'fallback') return '上面所有分类都没匹配到时，统一先放到这里'
  const tgt = rule.action?.target || ''
  if (rule.id === 'pure-gallery') return '整个文件夹完全不含视频、全是图片时，整体归入纯图集'
  if (rule.id === 'strong-date-tree') return '命中「强日期场景词」且文件名带年份 → 按 年/年-月 归档'
  if (rule.id === 'date-tree') return '未命中作者与主题，但文件名带年份 → 按 年/年-月 归档'
  if (rule.id === 'date-mmdd-only') return '文件名只有月日（如 05-12）缺少具体年份 → 单独集中存放'
  if (rule.id === 'series-group') return '自动识别同一系列多集内容 → 合并进同一专题文件夹'
  if (rule.id === 'archive-files') return '未命中特定分类关键词的其他压缩包（.zip/.rar/.7z/.001 等）'
  if (tgt.startsWith('压缩包/')) return '未解压压缩包命中下方关键词时归入此子目录'
  return '文件夹或文件名包含下方任意关键词时，整包归入此目录'
}

const sortedRules = computed(() => {
  const order = { guard: 1, junk: 2, quarantine: 3, explicit: 4, pattern: 5, fallback: 6 }
  return [...(ruleset.value?.rules || [])].sort((a, b) => {
    const ta = order[a.tier] || 9
    const tb = order[b.tier] || 9
    if (ta !== tb) return ta - tb
    return (a.priority || 0) - (b.priority || 0)
  })
})

async function saveVisual() {
  if (!ruleset.value) return
  saving.value = true
  try {
    const res = await api('/api/v1/rules', {
      method: 'PUT',
      body: {
        ruleset: ruleset.value,
        summary: summary.value || '更新可视化整理配置'
      }
    })
    currentVer.value = res.record.version
    yamlBody.value = res.record.body_yaml
    ruleset.value = normalizeRuleSet(res.ruleset)
    summary.value = ''
    emit('toast', `配置已保存（v${res.record.version}）`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function saveYaml() {
  saving.value = true
  try {
    const res = await api('/api/v1/rules', {
      method: 'PUT',
      body: { body_yaml: yamlBody.value, summary: summary.value || '更新 YAML 规则集' }
    })
    currentVer.value = res.record.version
    ruleset.value = normalizeRuleSet(res.ruleset)
    summary.value = ''
    emit('toast', `已保存新版本 v${res.record.version}`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function restoreVersion(ver) {
  try {
    const res = await api('/api/v1/rules/restore', { method: 'POST', body: { version: ver } })
    emit('toast', `已从 v${ver} 恢复为 v${res.record.version}`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function runLiveTest() {
  try {
    testResult.value = await api('/api/v1/rules/test', {
      method: 'POST',
      body: {
        body_yaml: yamlBody.value,
        sample_name: sampleName.value,
        parent_name: sampleParent.value,
        size: Number(sampleSize.value) || 0
      }
    })
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function applyPatch(id, reject = false) {
  try {
    const res = await api(`/api/v1/rule-patches/${id}/apply`, { method: 'POST', body: { reject } })
    emit('toast', reject ? '已拒绝该补丁' : `已合并 ${res.applied} 项规则至 v${res.ruleset_version}`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div class="space-y-4">
    <!-- Top Header & Mode Switcher -->
    <div class="loom-panel rounded-xl p-4 flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-ink">整理规则与分类配置（v{{ currentVer }}）</h2>
        <p class="text-xs text-ink-muted mt-0.5">所有整理开关、分类文件夹与关键词都在这里直观管理，改完点右上角保存即可生效。</p>
      </div>
      <div class="flex items-center gap-2 flex-wrap">
        <div class="inline-flex rounded-lg border border-subtle bg-subtle/40 p-0.5 text-xs">
          <button
            type="button"
            class="px-3 py-1.5 rounded-md font-medium transition"
            :class="viewMode === 'visual' ? 'bg-surface text-ink shadow-sm' : 'text-ink-muted hover:text-ink'"
            @click="viewMode = 'visual'"
          >可视化配置</button>
          <button
            type="button"
            class="px-3 py-1.5 rounded-md font-medium transition"
            :class="viewMode === 'history' ? 'bg-surface text-ink shadow-sm' : 'text-ink-muted hover:text-ink'"
            @click="viewMode = 'history'"
          >版本历史 ({{ versions.length }})</button>
          <button
            type="button"
            class="px-3 py-1.5 rounded-md font-medium transition"
            :class="viewMode === 'yaml' ? 'bg-surface text-ink shadow-sm' : 'text-ink-muted hover:text-ink'"
            @click="viewMode = 'yaml'"
          >高级 YAML</button>
        </div>
        <button
          v-if="viewMode === 'visual'"
          type="button"
          :disabled="saving"
          class="h-8 px-4 rounded-lg bg-accent text-white text-xs font-medium"
          @click="saveVisual"
        >
          {{ saving ? '保存中...' : '保存配置' }}
        </button>
        <button
          v-if="viewMode === 'yaml'"
          type="button"
          :disabled="saving"
          class="h-8 px-4 rounded-lg bg-accent text-white text-xs font-medium"
          @click="saveYaml"
        >
          {{ saving ? '保存中...' : '保存 YAML' }}
        </button>
      </div>
    </div>

    <!-- VISUAL MODE -->
    <template v-if="viewMode === 'visual' && ruleset">
      <!-- 1. Global Switches & Options -->
      <section class="loom-panel rounded-xl p-4 space-y-4">
        <h3 class="text-sm font-semibold text-ink">一、全局整理开关</h3>
        <div class="grid grid-cols-1 md:grid-cols-3 gap-4 text-xs">
          <label class="space-y-1.5 block">
            <span class="font-medium text-ink block">旧档隔离年份（填 0 关闭）</span>
            <input
              v-model.number="ruleset.defaults.delete_before_year"
              type="number"
              min="0"
              max="2099"
              class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface text-sm"
            />
            <span class="text-ink-muted block">文件名年份早于此值时移入「待删除_重复与旧档」</span>
          </label>

          <label class="space-y-1.5 block">
            <span class="font-medium text-ink block">文件名前缀日期格式</span>
            <select v-model="ruleset.defaults.date_prefix_format" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface text-sm">
              <option value="auto">自动识别（保留完整日期）</option>
              <option value="ym">仅保留年月（YYYY-MM）</option>
              <option value="year">仅保留年份（YYYY）</option>
              <option value="none">不添加日期前缀</option>
            </select>
            <span class="text-ink-muted block">整理重命名时如何统一日期前缀</span>
          </label>

          <label class="space-y-1.5 block">
            <span class="font-medium text-ink block">遇到同名文件时</span>
            <select v-model="ruleset.defaults.conflict" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface text-sm">
              <option value="skip">跳过不覆盖（最安全）</option>
              <option value="rename_suffix">自动加序号保留两份</option>
            </select>
            <span class="text-ink-muted block">任何情况下都不会直接覆盖已有文件</span>
          </label>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-3 gap-3 pt-1 text-xs">
          <label class="flex items-start gap-2.5 p-3 rounded-lg border border-subtle bg-subtle/30 cursor-pointer">
            <input
              type="checkbox"
              :checked="ruleset.defaults.collection_policy !== 'split'"
              @change="ruleset.defaults.collection_policy = $event.target.checked ? 'keep_whole' : 'split'"
              class="mt-0.5"
            />
            <span>
              <strong class="text-ink block">整包移动不拆散</strong>
              <span class="text-ink-muted">合集与解压包作为一个整体移动，不拆乱内部文件</span>
            </span>
          </label>

          <label class="flex items-start gap-2.5 p-3 rounded-lg border border-subtle bg-subtle/30 cursor-pointer">
            <input
              type="checkbox"
              :checked="!ruleset.defaults.split_photo_set"
              @change="ruleset.defaults.split_photo_set = !$event.target.checked"
              class="mt-0.5"
            />
            <span>
              <strong class="text-ink block">不拆分图文混合文件夹</strong>
              <span class="text-ink-muted">视频和配套图片留在同一包内，仅纯图片包进图集</span>
            </span>
          </label>

          <label class="flex items-start gap-2.5 p-3 rounded-lg border border-subtle bg-subtle/30 cursor-pointer">
            <input v-model="ruleset.defaults.auto_clean_empty_dirs" type="checkbox" class="mt-0.5" />
            <span>
              <strong class="text-ink block">自动清理空文件夹</strong>
              <span class="text-ink-muted">整理移走文件后，自动清理留下的空壳目录</span>
            </span>
          </label>
        </div>

        <!-- Tag lists: Strong Scene Tags & Protected Dirs -->
        <div class="grid grid-cols-1 md:grid-cols-2 gap-4 pt-2 border-t border-subtle text-xs">
          <div class="space-y-2">
            <div class="font-medium text-ink">强日期场景词（命中且带日期 → 优先进「日期归档」）</div>
            <div class="flex flex-wrap gap-1.5">
              <span
                v-for="tag in ruleset.strong_scene_tags"
                :key="tag"
                class="inline-flex items-center gap-1 px-2.5 py-1 rounded-full bg-emerald-500/10 text-emerald-700"
              >
                {{ tag }}
                <button type="button" class="hover:text-red-600" @click="removeSceneTag(tag)">×</button>
              </span>
            </div>
            <div class="flex gap-2">
              <input
                v-model="newSceneTag"
                placeholder="输入新场景词，回车添加..."
                class="flex-1 h-8 px-2.5 rounded-lg border border-subtle bg-surface"
                @keyup.enter="addSceneTag"
              />
              <button type="button" class="h-8 px-3 rounded-lg border border-subtle hover:border-strong" @click="addSceneTag">添加</button>
            </div>
          </div>

          <div class="space-y-2">
            <div class="font-medium text-ink">受保护目录（扫描时跳过不动这些文件夹）</div>
            <div class="flex flex-wrap gap-1.5">
              <span
                v-for="dir in ruleset.protected_dirs"
                :key="dir"
                class="inline-flex items-center gap-1 px-2.5 py-1 rounded-full bg-subtle text-ink"
              >
                {{ dir }}
                <button type="button" class="hover:text-red-600" @click="removeProtectedDir(dir)">×</button>
              </span>
            </div>
            <div class="flex gap-2">
              <input
                v-model="newProtectedDir"
                placeholder="输入目录名，回车添加..."
                class="flex-1 h-8 px-2.5 rounded-lg border border-subtle bg-surface"
                @keyup.enter="addProtectedDir"
              />
              <button type="button" class="h-8 px-3 rounded-lg border border-subtle hover:border-strong" @click="addProtectedDir">添加</button>
            </div>
          </div>
        </div>
      </section>

      <!-- 2. Visual Category Folder Cards -->
      <section class="loom-panel rounded-xl p-4 space-y-3">
        <div class="flex items-center justify-between gap-2 flex-wrap">
          <div>
            <h3 class="text-sm font-semibold text-ink">二、分类文件夹与触发关键词（按从上到下顺序优先匹配）</h3>
            <p class="text-xs text-ink-muted mt-0.5">每张卡片对应一个目标文件夹；开启/关闭、修改目录路径或增删关键词后点「保存配置」即可。</p>
          </div>
          <button
            type="button"
            class="h-8 px-3 rounded-lg border border-accent text-accent text-xs font-medium hover:bg-accent/5"
            @click="showAddCat = !showAddCat"
          >
            {{ showAddCat ? '收起' : '+ 新增分类文件夹' }}
          </button>
        </div>

        <!-- Inline Add Category Panel -->
        <div v-if="showAddCat" class="p-3.5 rounded-xl border border-accent/40 bg-accent/5 grid grid-cols-1 md:grid-cols-3 gap-3 text-xs">
          <label class="space-y-1">
            <span class="font-medium text-ink block">目标文件夹路径</span>
            <input v-model="newCatTarget" placeholder="例如：专题与作者/新作者" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
          </label>
          <label class="space-y-1">
            <span class="font-medium text-ink block">触发关键词（用逗号分隔）</span>
            <input v-model="newCatKeywords" placeholder="例如：关键词1, 关键词2" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
          </label>
          <div class="flex items-end justify-between gap-2">
            <label class="inline-flex items-center gap-1.5 text-ink cursor-pointer">
              <input v-model="newCatIsArchive" type="checkbox" />
              <span>仅限压缩包</span>
            </label>
            <button type="button" class="h-8 px-3.5 rounded-lg bg-accent text-white font-medium" @click="addNewCategoryRule">确认添加</button>
          </div>
        </div>

        <div class="grid grid-cols-1 lg:grid-cols-2 gap-3">
          <div
            v-for="rule in sortedRules"
            :key="rule.id"
            class="p-3.5 rounded-xl border border-subtle bg-subtle/20 space-y-2.5 text-xs transition"
            :class="rule.enabled === false ? 'opacity-50' : ''"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-2 min-w-0">
                <input v-model="rule.enabled" type="checkbox" class="shrink-0" />
                <span class="px-2 py-0.5 rounded-md font-medium shrink-0" :class="ruleBadge(rule).cls">{{ ruleBadge(rule).label }}</span>
                <span class="text-ink-muted shrink-0">优先级 {{ rule.priority }}</span>
              </div>
              <button
                v-if="rule.id.startsWith('custom-')"
                type="button"
                class="text-red-500 hover:underline shrink-0"
                @click="removeCustomRule(rule.id)"
              >删除</button>
            </div>

            <div v-if="rule.action?.type === 'move' || rule.action?.type === 'group_series'" class="flex items-center gap-2">
              <span class="text-ink-muted shrink-0">目标目录：</span>
              <input
                v-model="rule.action.target"
                class="flex-1 h-7 px-2 rounded border border-subtle bg-surface font-medium text-ink"
              />
            </div>

            <p class="text-ink-muted leading-relaxed">{{ ruleFriendlyDesc(rule) }}</p>

            <!-- Keywords editor if rule uses name_contains_any -->
            <div v-if="ruleKeywords(rule) !== null" class="space-y-1.5 pt-1 border-t border-subtle/60">
              <div class="flex flex-wrap gap-1.5">
                <span
                  v-for="kw in ruleKeywords(rule)"
                  :key="kw"
                  class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-surface border border-subtle text-ink"
                >
                  {{ kw }}
                  <button type="button" class="text-ink-muted hover:text-red-600" @click="removeKeywordFromRule(rule, kw)">×</button>
                </span>
              </div>
              <div class="flex gap-1.5">
                <input
                  v-model="newRuleKeyword[rule.id]"
                  placeholder="添加关键词，回车确认..."
                  class="flex-1 h-7 px-2 rounded border border-subtle bg-surface text-xs"
                  @keyup.enter="addKeywordToRule(rule)"
                />
                <button type="button" class="h-7 px-2.5 rounded border border-subtle hover:border-strong" @click="addKeywordToRule(rule)">+ 词</button>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- 3. Year Overrides & Live Test side-by-side -->
      <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
          <div>
            <h3 class="text-sm font-semibold text-ink">三、缺年份目录补充（可选）</h3>
            <p class="text-ink-muted mt-0.5">如果某个文件夹里只有“05-12”没有年份，可在这里指定该目录固定归入哪一年。</p>
          </div>
          <div v-if="!ruleset.year_overrides.length" class="p-3 rounded-lg bg-subtle/30 text-ink-muted">暂未配置年份补充规则</div>
          <div v-else class="space-y-1.5">
            <div
              v-for="(ov, idx) in ruleset.year_overrides"
              :key="idx"
              class="flex items-center justify-between gap-2 p-2 rounded-lg bg-subtle/40 border border-subtle"
            >
              <span class="text-ink truncate">{{ ov.keyword || ov.ref }} → <strong>{{ ov.year }} 年</strong></span>
              <button type="button" class="text-red-500 hover:underline shrink-0" @click="removeYearOverride(idx)">删除</button>
            </div>
          </div>
          <div class="grid grid-cols-3 gap-2">
            <input v-model="newYearKeyword" placeholder="目录关键词" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
            <input v-model.number="newYearValue" type="number" placeholder="年份如 2024" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
            <button type="button" class="h-8 px-3 rounded-lg border border-subtle hover:border-strong font-medium" @click="addYearOverride">+ 添加</button>
          </div>
        </section>

        <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
          <div>
            <h3 class="text-sm font-semibold text-ink">四、快速试跑测试</h3>
            <p class="text-ink-muted mt-0.5">随便填一个文件名，立刻看保存后的规则会把它归到哪个文件夹。</p>
          </div>
          <input v-model="sampleName" placeholder="输入测试文件名..." class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
          <div class="flex gap-2">
            <input v-model="sampleParent" placeholder="上级目录名（可选）" class="flex-1 h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
            <button type="button" class="h-8 px-4 rounded-lg bg-accent text-white font-medium shrink-0" @click="runLiveTest">测试归类</button>
          </div>
          <div v-if="testResult" class="p-3 rounded-lg bg-subtle/50 border border-subtle space-y-1">
            <div><span class="text-ink-muted">最终去向：</span><strong class="text-accent">{{ testResult.decision.target || testResult.decision.action }}</strong></div>
            <div><span class="text-ink-muted">整理后名称：</span><span class="text-emerald-600 font-medium">{{ testResult.decision.name_after }}</span></div>
            <div v-if="testResult.decision.warnings?.length" class="text-amber-600">提示：{{ testResult.decision.warnings.join('；') }}</div>
          </div>
        </section>
      </div>
    </template>

    <!-- VERSION HISTORY & PATCHES MODE -->
    <template v-else-if="viewMode === 'history'">
      <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <section class="loom-panel rounded-xl p-4 space-y-2.5">
          <h3 class="text-sm font-semibold text-ink">配置版本历史（可一键恢复任意旧版本）</h3>
          <div class="space-y-2 max-h-96 overflow-y-auto">
            <div v-for="v in versions" :key="v.id" class="p-2.5 rounded-lg bg-subtle/40 text-xs flex items-center justify-between gap-2">
              <div class="min-w-0">
                <div class="font-medium text-ink">v{{ v.version }} · {{ v.summary }}</div>
                <div class="text-ink-muted truncate">{{ v.author }} · {{ fmtTime(v.created_at) }}</div>
              </div>
              <button v-if="v.version !== currentVer" type="button" class="text-accent hover:underline shrink-0" @click="restoreVersion(v.version)">恢复此版本</button>
            </div>
          </div>
        </section>

        <section class="loom-panel rounded-xl p-4 space-y-2.5">
          <h3 class="text-sm font-semibold text-ink">外部规则补丁提案</h3>
          <div v-if="!patches.length" class="text-xs text-ink-muted">暂无待审阅规则补丁</div>
          <div v-for="item in patches" :key="item.record.id" class="p-2.5 rounded-lg border border-subtle space-y-1.5 text-xs">
            <div class="flex items-center justify-between">
              <span class="font-mono text-ink">{{ item.record.source }}</span>
              <span class="text-ink-muted">{{ item.record.status }}</span>
            </div>
            <div v-for="d in item.diff" :key="d.key" class="text-[11px] text-ink-secondary">
              • {{ d.summary }} <span v-if="d.duplicate" class="text-amber-600">(已存在跳过)</span>
            </div>
            <div v-if="item.record.status === 'pending'" class="flex gap-2 pt-1">
              <button type="button" class="h-7 px-2.5 rounded bg-accent text-white text-xs" @click="applyPatch(item.record.id, false)">接受合并</button>
              <button type="button" class="h-7 px-2.5 rounded border border-subtle text-xs" @click="applyPatch(item.record.id, true)">拒绝</button>
            </div>
          </div>
        </section>
      </div>
    </template>

    <!-- ADVANCED YAML MODE -->
    <template v-else-if="viewMode === 'yaml'">
      <section class="loom-panel rounded-xl p-4 flex flex-col gap-3">
        <div class="flex items-center justify-between gap-2 flex-wrap">
          <div>
            <h3 class="text-sm font-semibold text-ink">高级模式：原始规则文件（sorter.rules/v1）</h3>
            <p class="text-xs text-ink-muted">一般无需手动编辑，日常直接用「可视化配置」即可。</p>
          </div>
          <input v-model="summary" placeholder="本次修改说明（可选）..." class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs w-64" />
        </div>
        <textarea
          v-model="yamlBody"
          rows="28"
          spellcheck="false"
          class="w-full p-3 rounded-lg border border-subtle bg-subtle/40 font-mono text-xs leading-relaxed focus:bg-surface focus:border-accent focus:outline-none"
        />
      </section>
    </template>
  </div>
</template>
