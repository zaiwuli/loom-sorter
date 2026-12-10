<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import LoomIcon from './LoomIcon.vue'

const emit = defineEmits(['toast'])

const mode = ref('visual') // visual | yaml
const yamlBody = ref('')
const formModel = ref(null)
const currentVer = ref(1)
const versions = ref([])
const patches = ref([])
const summary = ref('')
const saving = ref(false)
const syncingMode = ref(false)

const sampleName = ref('[email protected]@ [https://promo.vip/](https://promo.vip/) 新片推荐 2024-05-01 酒店测试作品.mp4')
const sampleParent = ref('')
const sampleSize = ref(250000000)
const testResult = ref(null)
const impactResult = ref(null)

const TIERS = ['guard', 'junk', 'quarantine', 'explicit', 'pattern', 'fallback']
const ACTIONS = ['move', 'rename', 'group_series', 'flatten_shell', 'skip', 'quarantine', 'trash']

const protectedDirsText = ref('')
const strongTagsText = ref('')

function hydrateVisualFromRuleset(rs) {
  if (!rs) return
  const clone = JSON.parse(JSON.stringify(rs))
  clone.defaults = clone.defaults || {}
  clone.rules = (clone.rules || []).map((r) => ({
    ...r,
    enabled: r.enabled !== false,
    action: r.action || { type: 'move', target: '' },
    _nameContainsText: (r.match?.name_contains_any || []).join(', '),
    _extInText: (r.match?.ext_in || []).join(', '),
    _mediaTypeText: (r.match?.media_type_in || []).join(', '),
    _nameRegex: r.match?.name_regex || '',
    _fact: r.match?.fact || ''
  }))
  formModel.value = clone
  protectedDirsText.value = (clone.protected_dirs || []).join(', ')
  strongTagsText.value = (clone.strong_scene_tags || []).join(', ')
}

function buildRulesetPayloadFromVisual() {
  const rs = JSON.parse(JSON.stringify(formModel.value))
  rs.protected_dirs = protectedDirsText.value.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean)
  rs.strong_scene_tags = strongTagsText.value.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean)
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

    // Preserve complex nested match (all/any/none) unless user edited simple match fields
    const hasComplex = r.match && ((r.match.all && r.match.all.length) || (r.match.any && r.match.any.length) || (r.match.none && r.match.none.length))
    if (hasComplex) {
      out.match = r.match
    } else {
      const m = { ...(r.match || {}) }
      const contains = (r._nameContainsText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
      const exts = (r._extInText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
      const mts = (r._mediaTypeText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
      if (contains.length) m.name_contains_any = contains; else delete m.name_contains_any
      if (exts.length) m.ext_in = exts; else delete m.ext_in
      if (mts.length) m.media_type_in = mts; else delete m.media_type_in
      if ((r._nameRegex || '').trim()) m.name_regex = r._nameRegex.trim(); else delete m.name_regex
      if ((r._fact || '').trim()) m.fact = r._fact.trim(); else delete m.fact
      if (Object.keys(m).length > 0) out.match = m
    }
    return out
  })
  return rs
}

async function switchMode(nextMode) {
  if (nextMode === mode.value) return
  syncingMode.value = true
  try {
    if (nextMode === 'yaml' && formModel.value) {
      const res = await api('/api/v1/rules/render', { method: 'POST', body: { ruleset: buildRulesetPayloadFromVisual() } })
      yamlBody.value = res.body_yaml
      hydrateVisualFromRuleset(res.ruleset)
    } else if (nextMode === 'visual') {
      const res = await api('/api/v1/rules/render', { method: 'POST', body: { body_yaml: yamlBody.value } })
      yamlBody.value = res.body_yaml
      hydrateVisualFromRuleset(res.ruleset)
    }
    mode.value = nextMode
  } catch (e) {
    emit('toast', `模式切换校验失败: ${e.message}`, 'error')
  } finally {
    syncingMode.value = false
  }
}

async function ensureYAML() {
  if (mode.value === 'visual' && formModel.value) {
    const res = await api('/api/v1/rules/render', { method: 'POST', body: { ruleset: buildRulesetPayloadFromVisual() } })
    yamlBody.value = res.body_yaml
    return res.body_yaml
  }
  return yamlBody.value
}

function addRule() {
  if (!formModel.value) return
  const n = (formModel.value.rules || []).length + 1
  formModel.value.rules.push({
    id: `custom-rule-${n}`,
    tier: 'explicit',
    priority: 250,
    enabled: true,
    action: { type: 'move', target: '自定义分类' },
    keep_name: false,
    auto_safe: false,
    _nameContainsText: '',
    _extInText: '',
    _mediaTypeText: '',
    _nameRegex: '',
    _fact: ''
  })
}

function removeRule(idx) {
  formModel.value.rules.splice(idx, 1)
}

async function load() {
  try {
    const [cur, vers, ps] = await Promise.all([
      api('/api/v1/rules'),
      api('/api/v1/rules/versions'),
      api('/api/v1/rule-patches')
    ])
    yamlBody.value = cur.record.body_yaml
    hydrateVisualFromRuleset(cur.ruleset)
    currentVer.value = cur.record.version
    versions.value = vers.items || []
    patches.value = ps.items || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function previewImpact() {
  try {
    const bodyYaml = await ensureYAML()
    impactResult.value = await api('/api/v1/rules/impact', { method: 'POST', body: { body_yaml: bodyYaml } })
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function saveRules() {
  saving.value = true
  try {
    const payload = mode.value === 'visual'
      ? { ruleset: buildRulesetPayloadFromVisual(), summary: summary.value || '通过可视化表单更新规则集' }
      : { body_yaml: yamlBody.value, summary: summary.value || '更新规则集' }
    const res = await api('/api/v1/rules', { method: 'PUT', body: payload })
    currentVer.value = res.record.version
    yamlBody.value = res.record.body_yaml
    hydrateVisualFromRuleset(res.ruleset)
    summary.value = ''
    impactResult.value = null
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
    emit('toast', `已从 v${ver} 恢复为新版本 v${res.record.version}`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function runLiveTest() {
  try {
    const bodyYaml = await ensureYAML()
    testResult.value = await api('/api/v1/rules/test', {
      method: 'POST',
      body: {
        body_yaml: bodyYaml,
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
    emit('toast', reject ? '已拒绝该 RulePatch' : `已合并 ${res.applied} 项规则至 v${res.ruleset_version}`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div class="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_360px] gap-4 items-start">
    <!-- Left / Main Editor Column -->
    <section class="loom-panel rounded-xl p-4 space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-3 border-b border-subtle pb-3">
        <div class="flex items-center gap-3">
          <div>
            <h3 class="text-sm font-semibold text-ink">规则集管理 (v{{ currentVer }})</h3>
            <p class="text-xs text-ink-muted">可视化表单与 sorter.rules/v1 YAML 双向同步校验</p>
          </div>
          <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
            <button
              type="button"
              :disabled="syncingMode"
              class="h-7 px-3 rounded-md text-xs font-medium transition-colors"
              :class="mode === 'visual' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
              @click="switchMode('visual')"
            >
              可视化表单
            </button>
            <button
              type="button"
              :disabled="syncingMode"
              class="h-7 px-3 rounded-md text-xs font-medium transition-colors"
              :class="mode === 'yaml' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
              @click="switchMode('yaml')"
            >
              YAML 源码
            </button>
          </div>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs font-medium hover:border-strong" @click="previewImpact">
            影响预估
          </button>
          <button type="button" :disabled="saving" class="h-8 px-3.5 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold" @click="saveRules">
            {{ saving ? '保存中...' : '保存新版本' }}
          </button>
        </div>
      </div>

      <div v-if="impactResult" class="p-3 rounded-lg border border-accent/30 bg-accent/5 text-xs space-y-1">
        <div class="font-semibold text-ink">
          影响预估: {{ impactResult.has_snapshot ? `本次改动将改变最新快照中 ${impactResult.changed_count} / ${impactResult.total_units} 个项目的决策` : '暂无可用快照' }}
        </div>
        <div v-for="(sp, i) in (impactResult.samples || []).slice(0, 5)" :key="i" class="font-mono text-ink-secondary truncate">
          {{ sp.name }}: {{ sp.before.target || sp.before.action }} -> {{ sp.after.target || sp.after.action }}
        </div>
      </div>

      <input
        v-model="summary"
        placeholder="本次版本变更摘要（可选）"
        class="w-full h-8 px-3 rounded-lg border border-subtle bg-surface text-xs"
      />

      <!-- VISUAL FORM MODE -->
      <div v-if="mode === 'visual' && formModel" class="space-y-4">
        <!-- Defaults Grid -->
        <div class="p-3.5 rounded-lg border border-subtle bg-subtle/30 space-y-3">
          <div class="text-xs font-semibold text-ink">全局默认策略</div>
          <div class="grid grid-cols-2 md:grid-cols-4 gap-3 text-xs">
            <label class="space-y-1">
              <span class="text-ink-muted">文件冲突策略</span>
              <select v-model="formModel.defaults.conflict" class="w-full h-8 px-2 rounded-lg border border-subtle bg-surface">
                <option value="skip">跳过 (skip)</option>
                <option value="rename_suffix">后缀重命名</option>
              </select>
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">目录冲突策略</span>
              <select v-model="formModel.defaults.dir_conflict" class="w-full h-8 px-2 rounded-lg border border-subtle bg-surface">
                <option value="merge_into">合并入目标</option>
                <option value="skip">跳过</option>
              </select>
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">合集目录默认策略</span>
              <select v-model="formModel.defaults.collection_policy" class="w-full h-8 px-2 rounded-lg border border-subtle bg-surface">
                <option value="keep_whole">整包保留</option>
                <option value="split">拆包整理</option>
              </select>
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">日期前缀格式</span>
              <select v-model="formModel.defaults.date_prefix_format" class="w-full h-8 px-2 rounded-lg border border-subtle bg-surface">
                <option value="auto">自动 (auto)</option>
                <option value="ym">年月 (ym)</option>
                <option value="year">年份 (year)</option>
                <option value="none">不添加</option>
              </select>
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">最大扫描深度</span>
              <input v-model.number="formModel.defaults.max_depth" type="number" min="1" max="16" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono num-tabular" />
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">早于年份隔离阈值</span>
              <input v-model.number="formModel.defaults.delete_before_year" type="number" min="1990" max="2035" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono num-tabular" />
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">自动安全上限</span>
              <input v-model.number="formModel.defaults.max_auto_items" type="number" min="1" max="500" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono num-tabular" />
            </label>
            <div class="flex flex-col justify-end gap-1.5 pb-1">
              <label class="inline-flex items-center gap-1.5 cursor-pointer">
                <input v-model="formModel.defaults.auto_clean_empty_dirs" type="checkbox" />
                <span>自动清理空目录</span>
              </label>
              <label class="inline-flex items-center gap-1.5 cursor-pointer">
                <input v-model="formModel.defaults.split_photo_set" type="checkbox" />
                <span>拆分图集套包</span>
              </label>
            </div>
          </div>
          <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs pt-1">
            <label class="space-y-1">
              <span class="text-ink-muted">受保护目录名（逗号分隔，永不移动）</span>
              <input v-model="protectedDirsText" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
            </label>
            <label class="space-y-1">
              <span class="text-ink-muted">强场景标签（逗号分隔，优先日期归档）</span>
              <input v-model="strongTagsText" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
            </label>
          </div>
        </div>

        <!-- Structured Rules List -->
        <div class="space-y-2.5">
          <div class="flex items-center justify-between">
            <div class="text-xs font-semibold text-ink">分类与动作规则 ({{ formModel.rules.length }} 条)</div>
            <button type="button" class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs text-accent hover:border-accent flex items-center gap-1" @click="addRule">
              <LoomIcon name="plus" :size="13" />
              <span>新增规则</span>
            </button>
          </div>

          <div class="space-y-2 max-h-[54vh] overflow-y-auto loom-scroll pr-1">
            <div
              v-for="(r, idx) in formModel.rules"
              :key="idx"
              class="p-3 rounded-lg border border-subtle bg-surface space-y-2.5 text-xs"
            >
              <div class="flex flex-wrap items-center gap-2">
                <input v-model="r.enabled" type="checkbox" title="启用/停用" />
                <input v-model="r.id" placeholder="规则 ID (slug)" class="h-7 w-40 px-2 rounded-md border border-subtle bg-subtle/40 font-mono text-ink" />
                <select v-model="r.tier" class="h-7 px-2 rounded-md border border-subtle bg-surface">
                  <option v-for="t in TIERS" :key="t" :value="t">{{ t }}</option>
                </select>
                <label class="inline-flex items-center gap-1 text-ink-muted">
                  <span>P</span>
                  <input v-model.number="r.priority" type="number" class="h-7 w-16 px-2 rounded-md border border-subtle bg-surface font-mono num-tabular text-ink" />
                </label>
                <select v-model="r.action.type" class="h-7 px-2 rounded-md border border-subtle bg-surface font-medium">
                  <option v-for="a in ACTIONS" :key="a" :value="a">{{ a }}</option>
                </select>
                <input
                  v-if="r.action.type === 'move' || r.action.type === 'group_series' || r.action.type === 'flatten_shell'"
                  v-model="r.action.target"
                  placeholder="目标相对路径模板，例如 按日期/{date.y}年"
                  class="h-7 flex-1 min-w-[180px] px-2 rounded-md border border-subtle bg-surface font-mono"
                />
                <input
                  v-else-if="r.action.type === 'quarantine'"
                  v-model="r.action.subdir"
                  placeholder="隔离区子目录"
                  class="h-7 flex-1 min-w-[140px] px-2 rounded-md border border-subtle bg-surface font-mono"
                />
                <button type="button" class="ml-auto text-ink-muted hover:text-red-600 p-1" aria-label="删除规则" @click="removeRule(idx)">
                  <LoomIcon name="trash" :size="14" />
                </button>
              </div>

              <!-- Simple Match Fields (or note if complex all/any/none) -->
              <div v-if="r.match && ((r.match.all && r.match.all.length) || (r.match.any && r.match.any.length) || (r.match.none && r.match.none.length))" class="text-[11px] text-ink-muted font-mono bg-subtle/40 px-2.5 py-1.5 rounded-md">
                复合条件 (all/any/none) 已保留，如需精细编辑请切换至「YAML 源码」模式
              </div>
              <div v-else class="grid grid-cols-1 md:grid-cols-3 gap-2">
                <input v-model="r._nameContainsText" placeholder="名称包含关键词（逗号分隔）" class="h-7 px-2 rounded-md border border-subtle bg-subtle/30" />
                <input v-model="r._extInText" placeholder="扩展名（如 .mp4, .mkv）" class="h-7 px-2 rounded-md border border-subtle bg-subtle/30 font-mono" />
                <input v-model="r._fact" placeholder="Fact 条件（如 date.has_year）" class="h-7 px-2 rounded-md border border-subtle bg-subtle/30 font-mono" />
              </div>

              <div class="flex items-center gap-4 text-[11px] text-ink-secondary">
                <label class="inline-flex items-center gap-1 cursor-pointer"><input v-model="r.keep_name" type="checkbox" /> 保留原文件名</label>
                <label class="inline-flex items-center gap-1 cursor-pointer"><input v-model="r.auto_safe" type="checkbox" /> 允许自动安全执行</label>
                <label class="inline-flex items-center gap-1 cursor-pointer"><input v-model="r.action.review_required" type="checkbox" /> 标记需人工复核</label>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- YAML SOURCE MODE -->
      <textarea
        v-else
        v-model="yamlBody"
        spellcheck="false"
        class="w-full min-h-[540px] p-3 rounded-lg border border-subtle bg-subtle/40 font-mono text-xs leading-relaxed text-ink resize-y"
      />
    </section>

    <!-- Right Column: Live Test, Version History & RulePatches -->
    <div class="space-y-4">
      <section class="loom-panel rounded-xl p-4 space-y-3">
        <h3 class="text-sm font-semibold text-ink">实时试跑验证 (Trace)</h3>
        <div class="space-y-2 text-xs">
          <input v-model="sampleName" placeholder="测试文件名" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
          <div class="grid grid-cols-2 gap-2">
            <input v-model="sampleParent" placeholder="父目录名（可选）" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
            <input v-model.number="sampleSize" type="number" placeholder="大小 (Bytes)" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono num-tabular" />
          </div>
          <button type="button" class="w-full h-8 rounded-lg bg-accent hover:bg-accent-hover text-white font-medium" @click="runLiveTest">
            立即试跑
          </button>
        </div>
        <div v-if="testResult" class="p-3 rounded-lg bg-subtle/50 border border-subtle text-xs space-y-1.5 font-mono">
          <div>命中: <strong class="text-accent">{{ testResult.decision.rule_id }}</strong> ({{ testResult.decision.tier }})</div>
          <div>动作: {{ testResult.decision.action }} -> {{ testResult.decision.target || '(原位)' }}</div>
          <div>改名: {{ testResult.decision.name_after }}</div>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-2.5">
        <h3 class="text-sm font-semibold text-ink">版本历史</h3>
        <div class="space-y-1.5 max-h-56 overflow-y-auto loom-scroll">
          <div v-for="v in versions" :key="v.id" class="p-2 rounded-lg bg-subtle/40 text-xs flex items-center justify-between gap-2">
            <div class="min-w-0">
              <div class="font-medium text-ink font-mono">v{{ v.version }} · {{ v.author }}</div>
              <div class="text-ink-muted truncate">{{ v.summary }} · {{ fmtTime(v.created_at) }}</div>
            </div>
            <button v-if="v.version !== currentVer" type="button" class="text-accent hover:underline shrink-0" @click="restoreVersion(v.version)">恢复</button>
          </div>
        </div>
      </section>

      <section v-if="patches.length > 0" class="loom-panel rounded-xl p-4 space-y-2.5">
        <h3 class="text-sm font-semibold text-ink">待审 RulePatch ({{ patches.filter(p => p.status === 'pending').length }})</h3>
        <div class="space-y-2 max-h-48 overflow-y-auto loom-scroll">
          <div v-for="p in patches" :key="p.id" class="p-2.5 rounded-lg border border-subtle text-xs space-y-1.5">
            <div class="flex items-center justify-between">
              <span class="font-mono text-ink">{{ p.id.slice(0, 10) }}</span>
              <span class="px-1.5 py-0.5 rounded bg-subtle text-[11px]">{{ p.status }}</span>
            </div>
            <div v-if="p.status === 'pending'" class="flex gap-2">
              <button type="button" class="h-7 px-2.5 rounded bg-accent text-white" @click="applyPatch(p.id, false)">审阅并合并</button>
              <button type="button" class="h-7 px-2.5 rounded border border-subtle" @click="applyPatch(p.id, true)">拒绝</button>
            </div>
          </div>
        </div>
      </section>
    </div>
  </div>
</template>
