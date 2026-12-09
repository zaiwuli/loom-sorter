<script setup>
import { ref, computed, watch, onMounted } from 'vue'
import { api, fmtTime } from '../api'

const props = defineProps({
  selectedPlanId: { type: String, default: '' }
})
const emit = defineEmits(['toast', 'run-started'])

const plans = ref([])
const plan = ref(null)
const decisions = ref([])
const snapshotStale = ref(false)
const viewMode = ref('simple') // simple | dual
const filterText = ref('')
const showDestructive = ref(false)
const explainItem = ref(null)

// Approval gate controls
const confirmDestructive = ref({ trash: false, quarantine: false, merge_into: false, rmdir_empty: false })
const confirmLargeBatch = ref(false)
const confirmStaleSnap = ref(false)
const confirmPurgePhrase = ref('')
const addTrashToJunk = ref(false)
const approving = ref(false)
const executing = ref(false)

async function loadPlans() {
  try {
    const res = await api('/api/v1/plans')
    plans.value = res.items || []
    const target = props.selectedPlanId || plans.value[0]?.id
    if (target) await openPlan(target)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function openPlan(id) {
  try {
    const res = await api(`/api/v1/plans/${id}`)
    plan.value = res.plan
    decisions.value = res.decisions || []
    snapshotStale.value = !!res.snapshot_stale
    confirmDestructive.value = { trash: false, quarantine: false, merge_into: false, rmdir_empty: false }
    confirmLargeBatch.value = false
    confirmStaleSnap.value = false
    confirmPurgePhrase.value = ''
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

watch(() => props.selectedPlanId, (id) => {
  if (id) openPlan(id)
})

const safeOps = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  return (plan.value?.operations || []).filter((op) => {
    if (op.destructive) return false
    if (!q) return true
    return (op.dst_name || '').toLowerCase().includes(q) || (op.reason || '').toLowerCase().includes(q) || (op.rule_id || '').toLowerCase().includes(q)
  })
})

const destructiveOps = computed(() => (plan.value?.operations || []).filter((op) => op.destructive))

const stepIndex = computed(() => {
  const st = plan.value?.status
  if (!st) return 0
  if (st === 'draft') return 1
  if (st === 'approved') return 2
  if (st === 'running') return 3
  return 4
})

async function recomputeZeroReq() {
  if (!plan.value?.snapshot_id) return
  try {
    const res = await api('/api/v1/plans/preview', {
      method: 'POST',
      body: {
        snapshot_id: plan.value.snapshot_id,
        library_root: plan.value.library_root,
        lineage_id: plan.value.lineage_id,
        revision: (plan.value.revision || 1) + 1
      }
    })
    emit('toast', `已在现有快照上零请求重算 rev.${res.plan.revision}`)
    await loadPlans()
    await openPlan(res.plan.id)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function applyOverride(stableKey, field, value) {
  if (!plan.value) return
  try {
    const res = await api(`/api/v1/plans/${plan.value.id}/override`, {
      method: 'POST',
      body: { stable_key: stableKey, field, value }
    })
    emit('toast', `覆盖已生效，生成新修订 rev.${res.plan.revision}`)
    await openPlan(res.plan.id)
    await loadPlans()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function approvePlan() {
  if (!plan.value) return
  approving.value = true
  try {
    const confirmed = Object.entries(confirmDestructive.value).filter(([, v]) => v).map(([k]) => k)
    const res = await api(`/api/v1/plans/${plan.value.id}/approve`, {
      method: 'POST',
      body: {
        content_hash: plan.value.content_hash,
        confirm_destructive: confirmed,
        confirm_large_batch: confirmLargeBatch.value,
        confirm_stale_snapshot: confirmStaleSnap.value,
        confirm_purge_phrase: confirmPurgePhrase.value,
        add_trash_to_junk_blacklist: addTrashToJunk.value
      }
    })
    plan.value = { ...plan.value, ...res.plan }
    emit('toast', `审批通过（hash ${plan.value.content_hash.slice(0, 8)}）`)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    approving.value = false
  }
}

async function executePlan() {
  if (!plan.value) return
  executing.value = true
  try {
    await api(`/api/v1/plans/${plan.value.id}/execute`, { method: 'POST' })
    emit('toast', '执行任务已启动（Canary ≤ 50 项首波护航）')
    emit('run-started')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    executing.value = false
  }
}

onMounted(loadPlans)
</script>

<template>
  <div class="space-y-4">
    <!-- Stepper (S-UI-01) -->
    <div class="loom-panel rounded-xl px-4 py-3 flex items-center justify-between gap-2 flex-wrap">
      <div class="flex items-center gap-2 text-xs">
        <span
          v-for="(lbl, idx) in ['1. 扫描', '2. 预览', '3. 审批', '4. 执行', '5. 完成']"
          :key="lbl"
          class="px-2.5 py-1 rounded-full font-medium"
          :class="idx === stepIndex ? 'bg-accent text-white' : idx < stepIndex ? 'bg-emerald-500/10 text-emerald-600' : 'bg-subtle text-ink-muted'"
        >
          {{ lbl }}
        </span>
      </div>
      <div class="flex items-center gap-2">
        <select
          :value="plan?.id || ''"
          class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs font-mono"
          @change="openPlan($event.target.value)"
        >
          <option v-for="p in plans" :key="p.id" :value="p.id">
            {{ p.id.slice(0, 8) }} · {{ p.kind }} rev.{{ p.revision }} ({{ p.status }})
          </option>
        </select>
        <button v-if="plan?.snapshot_id" type="button" class="h-8 px-3 rounded-lg border border-subtle text-xs hover:border-strong" @click="recomputeZeroReq">
          零请求重算
        </button>
      </div>
    </div>

    <div v-if="!plan" class="loom-panel rounded-xl p-12 text-center text-sm text-ink-muted">
      暂无计划。请先前往「来源」扫描目录或拉取交接清单。
    </div>

    <template v-else>
      <!-- Summary Cards -->
      <div class="grid grid-cols-2 md:grid-cols-6 gap-2.5 text-xs">
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">总操作数</div><div class="text-lg font-semibold num-tabular">{{ plan.stats?.total_ops ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">安全移动/改名</div><div class="text-lg font-semibold text-emerald-600 num-tabular">{{ plan.stats?.safe_move_ops ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">需复核</div><div class="text-lg font-semibold text-amber-600 num-tabular">{{ plan.stats?.review_required ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">阻塞冲突</div><div class="text-lg font-semibold num-tabular" :class="(plan.stats?.blocking_conflicts ?? 0) > 0 ? 'text-red-600' : 'text-ink'">{{ plan.stats?.blocking_conflicts ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">破坏性操作</div><div class="text-lg font-semibold text-red-600 num-tabular">{{ plan.stats?.destructive_count ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">内容哈希</div><div class="text-sm font-mono font-semibold text-accent">{{ plan.content_hash?.slice(0, 8) }}</div></div>
      </div>

      <div v-if="snapshotStale" class="p-3 rounded-xl border border-amber-500/40 bg-amber-500/10 text-xs text-amber-700 dark:text-amber-300">
        快照年龄已超过时效阈值（S-DF-03），建议先重新扫描或在审批区勾选显式继续。
      </div>

      <!-- Conflicts Banner -->
      <div v-if="(plan.conflicts || []).length" class="loom-panel rounded-xl p-3.5 border-red-500/40 space-y-1.5 text-xs">
        <div class="font-semibold text-red-600">冲突与警告（{{ plan.conflicts.length }}）</div>
        <div v-for="(c, i) in plan.conflicts" :key="i" class="flex items-center gap-2">
          <span class="px-1.5 py-0.5 rounded font-mono text-[11px]" :class="c.blocking ? 'bg-red-500 text-white' : 'bg-amber-500/15 text-amber-700'">{{ c.code }}</span>
          <span class="text-ink">{{ c.message }}</span>
        </div>
      </div>

      <!-- Toolbar: Simple vs Dual-Tree Switcher -->
      <div class="loom-panel rounded-xl overflow-hidden">
        <div class="px-4 py-2.5 border-b border-subtle flex items-center justify-between gap-2 flex-wrap">
          <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle text-xs">
            <button type="button" class="h-7 px-3 rounded-md" :class="viewMode === 'simple' ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary'" @click="viewMode = 'simple'">简洁列表视图</button>
            <button type="button" class="hidden md:inline-block h-7 px-3 rounded-md" :class="viewMode === 'dual' ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary'" @click="viewMode = 'dual'">双树对照视图</button>
          </div>
          <input v-model="filterText" placeholder="筛选文件名 / 规则 / 目标路径..." class="h-8 w-64 px-3 rounded-lg border border-subtle bg-surface text-xs" />
        </div>

        <!-- Simple List View -->
        <div v-if="viewMode === 'simple'" class="divide-y divide-[var(--border-subtle)] max-h-[420px] overflow-y-auto">
          <div v-for="op in safeOps" :key="op.seq" class="px-4 py-2.5 flex items-center justify-between gap-3 text-xs hover:bg-subtle/40">
            <div class="min-w-0">
              <div class="flex items-center gap-2">
                <span class="font-mono text-ink-muted">#{{ op.seq }}</span>
                <span class="px-1.5 py-0.5 rounded bg-subtle font-mono text-[11px]">{{ op.op_type }}</span>
                <span class="font-medium text-ink truncate">{{ op.dst_name }}</span>
              </div>
              <div class="text-ink-muted font-mono truncate mt-0.5">
                {{ op.src_ref?.path || op.src_ref?.fid }} → {{ op.reason || op.dst_parent_ref?.path }}
              </div>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <span class="text-ink-muted font-mono">{{ op.rule_id }}</span>
              <button
                v-if="decisions.find(d => d.facts.unit_id === op.unit_id)"
                type="button"
                class="text-accent hover:underline"
                @click="explainItem = decisions.find(d => d.facts.unit_id === op.unit_id)"
              >
                为什么?
              </button>
            </div>
          </div>
          <div v-if="!safeOps.length" class="p-6 text-center text-xs text-ink-muted">当前无非破坏性操作项</div>
        </div>

        <!-- Dual Tree Comparison View -->
        <div v-else class="grid grid-cols-2 divide-x divide-[var(--border-subtle)] max-h-[420px] overflow-y-auto text-xs font-mono">
          <div class="p-3 space-y-1">
            <div class="font-sans font-semibold text-ink-muted pb-1 border-b border-subtle">变更前（Snapshot）</div>
            <div v-for="d in decisions" :key="d.facts.unit_id" class="py-1 flex items-center justify-between gap-2 hover:bg-subtle/50 px-1.5 rounded">
              <span class="truncate text-ink">{{ d.facts.rel_path }}</span>
              <button type="button" class="text-accent font-sans shrink-0" @click="explainItem = d">解释</button>
            </div>
          </div>
          <div class="p-3 space-y-1">
            <div class="font-sans font-semibold text-ink-muted pb-1 border-b border-subtle">变更后（目标路径 / 名称）</div>
            <div v-for="d in decisions" :key="d.facts.unit_id" class="py-1 flex items-center justify-between gap-2 px-1.5">
              <span class="truncate" :class="d.decision.action === 'trash' || d.decision.action === 'quarantine' ? 'text-red-600' : 'text-emerald-600'">
                [{{ d.decision.action }}] {{ d.decision.target ? d.decision.target + '/' : '' }}{{ d.decision.name_after }}
              </span>
              <button v-if="plan.status === 'draft'" type="button" class="text-ink-muted hover:text-ink font-sans shrink-0" @click="applyOverride(d.facts.stable_key, 'exclude', 'true')">排除</button>
            </div>
          </div>
        </div>
      </div>

      <!-- Destructive Group (default collapsed, red header per S-UI-PV-02) -->
      <section v-if="destructiveOps.length" class="loom-panel rounded-xl border-red-500/40 overflow-hidden">
        <button
          type="button"
          class="w-full px-4 py-3 bg-red-500/5 text-left flex items-center justify-between text-xs font-semibold text-red-600"
          @click="showDestructive = !showDestructive"
        >
          <span>高危 / 破坏性操作分组（{{ destructiveOps.length }} 项 · 默认折叠）</span>
          <span>{{ showDestructive ? '收起 ▲' : '展开查看 ▼' }}</span>
        </button>
        <div v-if="showDestructive" class="divide-y divide-[var(--border-subtle)] max-h-60 overflow-y-auto text-xs">
          <div v-for="op in destructiveOps" :key="op.seq" class="px-4 py-2 flex items-center justify-between">
            <span class="font-mono text-red-600">[{{ op.op_type }}] {{ op.dst_name }}</span>
            <span class="text-ink-muted font-mono truncate max-w-md">{{ op.src_ref?.path || op.src_ref?.fid }}</span>
          </div>
        </div>
      </section>

      <!-- Approval & Execution Gate -->
      <section class="loom-panel rounded-xl p-4 space-y-3">
        <div class="flex items-center justify-between">
          <h3 class="text-sm font-semibold text-ink">安全审批与执行闸门</h3>
          <span class="text-xs font-mono text-ink-muted">Plan Hash: {{ plan.content_hash?.slice(0, 12) }} · 状态: {{ plan.status }}</span>
        </div>

        <div v-if="plan.status === 'draft'" class="space-y-2.5 text-xs">
          <div v-if="plan.stats?.trash_count > 0" class="space-y-1">
            <label class="flex items-center gap-2 text-red-600 font-medium">
              <input v-model="confirmDestructive.trash" type="checkbox" />
              确认将 {{ plan.stats.trash_count }} 项移入回收站（.sorter-trash，保留 30 天可回滚）
            </label>
            <label class="flex items-center gap-2 pl-5 text-ink-secondary">
              <input v-model="addTrashToJunk" type="checkbox" />
              同时将上述文件的 SHA1 追加至广告黑名单（junk_blacklist）
            </label>
          </div>
          <label v-if="plan.stats?.quarantine_count > 0" class="flex items-center gap-2 text-red-600 font-medium">
            <input v-model="confirmDestructive.quarantine" type="checkbox" />
            确认将 {{ plan.stats.quarantine_count }} 项移入隔离区（.sorter-quarantine）
          </label>
          <label v-if="plan.stats?.merge_count > 0" class="flex items-center gap-2 text-amber-600 font-medium">
            <input v-model="confirmDestructive.merge_into" type="checkbox" />
            确认合并 {{ plan.stats.merge_count }} 个同名目标目录
          </label>
          <label v-if="plan.stats?.rmdir_empty_count > 0" class="flex items-center gap-2 text-amber-600 font-medium">
            <input v-model="confirmDestructive.rmdir_empty" type="checkbox" />
            确认清理 {{ plan.stats.rmdir_empty_count }} 个空目录
          </label>
          <label v-if="(plan.stats?.total_ops ?? 0) > 1000 || (plan.stats?.trash_count ?? 0) > 50" class="flex items-center gap-2 text-red-600 font-semibold">
            <input v-model="confirmLargeBatch" type="checkbox" />
            大批量二次确认：已核对总操作数 {{ plan.stats.total_ops }} 项与回收站 {{ plan.stats.trash_count }} 项
          </label>
          <label v-if="snapshotStale" class="flex items-center gap-2 text-amber-600">
            <input v-model="confirmStaleSnap" type="checkbox" />
            已知晓快照较旧，仍使用前置条件校验继续审批
          </label>
          <div v-if="plan.kind === 'purge'" class="flex items-center gap-2">
            <span class="text-red-600 font-semibold">永久删除不可逆，请输入「永久删除」确认：</span>
            <input v-model="confirmPurgePhrase" placeholder="永久删除" class="h-8 w-36 px-2.5 rounded border border-red-400 bg-surface text-xs" />
          </div>

          <button
            type="button"
            :disabled="approving || (plan.stats?.blocking_conflicts ?? 0) > 0"
            class="h-9 px-4 rounded-lg bg-accent text-white text-xs font-semibold disabled:opacity-40"
            @click="approvePlan"
          >
            {{ approving ? '校验哈希中...' : `审批通过（hash ${plan.content_hash?.slice(0, 8)}）` }}
          </button>
        </div>

        <div v-else-if="plan.status === 'approved'" class="flex items-center gap-3">
          <button type="button" :disabled="executing" class="h-9 px-5 rounded-lg bg-emerald-600 text-white text-xs font-semibold" @click="executePlan">
            {{ executing ? '启动中...' : '开始分波执行（WAL + Canary 护航）' }}
          </button>
          <span class="text-xs text-ink-muted">已于 {{ fmtTime(plan.approved_at) }} 审批锁定</span>
        </div>
      </section>
    </template>

    <!-- Explain Drawer ("为什么这样处理") -->
    <div v-if="explainItem" class="fixed inset-0 z-50 bg-black/40 flex justify-end" @click.self="explainItem = null">
      <div class="w-full max-w-md bg-surface h-full p-5 overflow-y-auto shadow-2xl space-y-4 text-xs">
        <div class="flex items-center justify-between border-b border-subtle pb-3">
          <h3 class="text-sm font-semibold text-ink">为什么这样处理</h3>
          <button type="button" class="text-ink-muted hover:text-ink" @click="explainItem = null">关闭 ✕</button>
        </div>
        <div class="space-y-1.5">
          <div><span class="text-ink-muted">原路径：</span><span class="font-mono text-ink">{{ explainItem.facts.rel_path }}</span></div>
          <div><span class="text-ink-muted">命中规则：</span><span class="font-mono text-accent font-semibold">{{ explainItem.decision.rule_id }}</span> ({{ explainItem.decision.tier }})</div>
          <div><span class="text-ink-muted">日期事实：</span>{{ explainItem.facts.date?.present ? `${explainItem.facts.date.y || '无年'}-${explainItem.facts.date.m || '--'}-${explainItem.facts.date.d || '--'} (${explainItem.facts.date.source})` : '无日期' }}</div>
          <div v-if="explainItem.facts.series_key"><span class="text-ink-muted">SeriesKey：</span>{{ explainItem.facts.series_key }}</div>
          <div v-if="explainItem.facts.bundle_kind"><span class="text-ink-muted">原子包类型：</span>{{ explainItem.facts.bundle_kind }}</div>
          <div v-if="explainItem.facts.duplicate"><span class="text-ink-muted">重复匹配：</span>{{ explainItem.facts.duplicate.scope }} → {{ explainItem.facts.duplicate.matched_ref }}</div>
        </div>
        <div class="space-y-1.5 border-t border-subtle pt-3">
          <div class="font-semibold text-ink">规则判定 Trace</div>
          <div v-for="tr in explainItem.decision.trace" :key="tr.rule_id" class="p-2 rounded bg-subtle/50">
            <div :class="tr.matched ? 'text-emerald-600 font-semibold' : 'text-ink-muted'">{{ tr.matched ? '✓' : '·' }} {{ tr.rule_id }}</div>
            <div class="text-ink-muted">{{ (tr.details || []).join('; ') }}</div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
