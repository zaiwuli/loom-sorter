<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'

const emit = defineEmits(['toast'])

const yamlBody = ref('')
const ruleset = ref(null)
const currentVer = ref(1)
const versions = ref([])
const patches = ref([])
const summary = ref('')
const saving = ref(false)

const sampleName = ref('[email protected]@ https://promo.vip/ 🔥新片推荐 2024-05-01 酒店测试作品.mp4')
const sampleParent = ref('')
const sampleSize = ref(250000000)
const testResult = ref(null)
const impactResult = ref(null)

async function load() {
  try {
    const [cur, vers, ps] = await Promise.all([
      api('/api/v1/rules'),
      api('/api/v1/rules/versions'),
      api('/api/v1/rule-patches')
    ])
    yamlBody.value = cur.record.body_yaml
    ruleset.value = cur.ruleset
    currentVer.value = cur.record.version
    versions.value = vers.items || []
    patches.value = ps.items || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function previewImpact() {
  try {
    impactResult.value = await api('/api/v1/rules/impact', { method: 'POST', body: { body_yaml: yamlBody.value } })
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function saveRules() {
  saving.value = true
  try {
    const res = await api('/api/v1/rules', { method: 'PUT', body: { body_yaml: yamlBody.value, summary: summary.value || '更新规则集' } })
    currentVer.value = res.record.version
    ruleset.value = res.ruleset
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
    emit('toast', reject ? '已拒绝该 RulePatch' : `已合并 ${res.applied} 项规则至 v${res.ruleset_version}`)
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div class="grid grid-cols-1 xl:grid-cols-[260px_minmax(0,1fr)_360px] gap-4">
    <!-- Left Column: Tier-grouped Rules & Version History -->
    <div class="space-y-4">
      <section class="loom-panel rounded-xl p-3.5 space-y-2.5">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-ink">规则层级（v{{ currentVer }}）</h3>
          <span class="text-xs text-ink-muted">不可跨层</span>
        </div>
        <div v-for="tier in ['guard', 'junk', 'quarantine', 'explicit', 'pattern', 'fallback']" :key="tier" class="space-y-1">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-ink-muted">{{ tier }}</div>
          <div
            v-for="r in (ruleset?.rules || []).filter(x => x.tier === tier)"
            :key="r.id"
            class="px-2.5 py-1.5 rounded-lg bg-subtle/60 border border-subtle text-xs flex items-center justify-between"
          >
            <span class="font-mono text-ink truncate">{{ r.id }}</span>
            <span class="text-ink-muted num-tabular">P{{ r.priority }}</span>
          </div>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-3.5 space-y-2">
        <h3 class="text-sm font-semibold text-ink">版本历史（只追加不可覆写）</h3>
        <div class="space-y-1.5 max-h-60 overflow-y-auto">
          <div v-for="v in versions" :key="v.id" class="p-2 rounded-lg bg-subtle/40 text-xs flex items-center justify-between gap-2">
            <div class="min-w-0">
              <div class="font-medium text-ink">v{{ v.version }} · {{ v.author }}</div>
              <div class="text-ink-muted truncate">{{ v.summary }} · {{ fmtTime(v.created_at) }}</div>
            </div>
            <button v-if="v.version !== currentVer" type="button" class="text-accent hover:underline shrink-0" @click="restoreVersion(v.version)">恢复</button>
          </div>
        </div>
      </section>
    </div>

    <!-- Center Column: Declarative YAML Editor + Impact Preview -->
    <section class="loom-panel rounded-xl p-4 flex flex-col gap-3">
      <div class="flex items-center justify-between gap-2 flex-wrap">
        <div>
          <h3 class="text-sm font-semibold text-ink">声明式规则集编辑器（sorter.rules/v1）</h3>
          <p class="text-xs text-ink-muted">保存前自动校验 RE2 正则、相对路径与防劫持 unless 语法</p>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs font-medium hover:border-strong" @click="previewImpact">
            影响预估（零请求）
          </button>
          <button type="button" :disabled="saving" class="h-8 px-3.5 rounded-lg bg-accent text-white text-xs font-medium" @click="saveRules">
            {{ saving ? '保存中...' : '保存新版本' }}
          </button>
        </div>
      </div>

      <div v-if="impactResult" class="p-3 rounded-lg border border-blue-500/30 bg-blue-500/5 text-xs space-y-1">
        <div class="font-semibold text-ink">
          影响预估：{{ impactResult.has_snapshot ? `本次改动将改变最新快照中 ${impactResult.changed_count} / ${impactResult.total_units} 个项目的决策` : '暂无可用快照' }}
        </div>
        <div v-for="(sp, i) in (impactResult.samples || []).slice(0, 5)" :key="i" class="font-mono text-ink-secondary">
          {{ sp.name }}: {{ sp.before.target || sp.before.action }} → {{ sp.after.target || sp.after.action }}
        </div>
      </div>

      <input v-model="summary" placeholder="本次规则变更说明（可选）..." class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs" />
      <textarea
        v-model="yamlBody"
        rows="26"
        spellcheck="false"
        class="w-full flex-1 p-3 rounded-lg border border-subtle bg-subtle/40 font-mono text-xs leading-relaxed focus:bg-surface focus:border-accent focus:outline-none"
      />
    </section>

    <!-- Right Column: Live Dry-run Tester & RulePatch Inbox -->
    <div class="space-y-4">
      <section class="loom-panel rounded-xl p-4 space-y-3">
        <h3 class="text-sm font-semibold text-ink">实时试跑面板（含管线步骤与 Trace）</h3>
        <input v-model="sampleName" placeholder="测试文件名..." class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
        <div class="grid grid-cols-2 gap-2">
          <input v-model="sampleParent" placeholder="父目录名（可选）" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
          <input v-model="sampleSize" type="number" placeholder="体积 (字节)" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
        </div>
        <button type="button" class="w-full h-8 rounded-lg bg-accent text-white text-xs font-medium" @click="runLiveTest">运行试跑</button>

        <div v-if="testResult" class="space-y-2.5 border-t border-subtle pt-2.5 text-xs">
          <div class="p-2.5 rounded-lg bg-subtle/60 space-y-1">
            <div><span class="text-ink-muted">命中规则：</span><span class="font-mono font-semibold text-accent">{{ testResult.decision.rule_id }}</span> ({{ testResult.decision.tier }})</div>
            <div><span class="text-ink-muted">动作与目标：</span><span class="font-mono text-ink">{{ testResult.decision.action }} → {{ testResult.decision.target || '(原位)' }}</span></div>
            <div><span class="text-ink-muted">清洗后名称：</span><span class="font-mono text-emerald-600">{{ testResult.decision.name_after }}</span></div>
            <div v-if="testResult.decision.warnings?.length" class="text-amber-600">警告：{{ testResult.decision.warnings.join(', ') }}</div>
            <div v-if="testResult.decision.blocking_error" class="text-red-600">阻塞：{{ testResult.decision.blocking_error }}</div>
          </div>
          <div v-if="testResult.decision.pipeline_steps?.length" class="space-y-1">
            <div class="font-semibold text-ink">名称管线逐步骤对比</div>
            <div v-for="st in testResult.decision.pipeline_steps" :key="st.op_id" class="p-1.5 rounded bg-subtle/40 font-mono text-[11px]">
              <div class="text-ink-muted">{{ st.op_id }} ({{ st.op }})</div>
              <div class="text-ink truncate">→ {{ st.after }}</div>
            </div>
          </div>
          <div class="space-y-1 max-h-48 overflow-y-auto">
            <div class="font-semibold text-ink">规则求值 Trace</div>
            <div v-for="tr in testResult.decision.trace" :key="tr.rule_id" class="p-1.5 rounded border border-subtle text-[11px]">
              <span :class="tr.matched ? 'text-emerald-600 font-semibold' : 'text-ink-muted'">{{ tr.matched ? '✓' : '·' }} {{ tr.rule_id }}</span>
              <span v-if="tr.excluded_by" class="text-amber-600 ml-1">[{{ tr.excluded_by }}]</span>
              <div class="text-ink-muted truncate">{{ (tr.details || []).join('; ') }}</div>
            </div>
          </div>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-2.5">
        <h3 class="text-sm font-semibold text-ink">RulePatch 收件箱（增量非破坏性合并）</h3>
        <div v-if="!patches.length" class="text-xs text-ink-muted">暂无待审阅规则补丁提案</div>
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
  </div>
</template>
