<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import LoomIcon from './LoomIcon.vue'

const emit = defineEmits(['toast', 'refresh-overview'])

const section = ref('runs') // runs | plans | trash | handoff | logs
const runs = ref([])
const selectedRun = ref(null)
const journal = ref([])
const selectedSeqs = ref([])
const plans = ref([])
const trash = ref({ library_root: '', retention_days: 30, items: [] })
const handoff = ref([])
const logs = ref([])
const purgeModal = ref(null)
const purgePhrase = ref('')

async function loadAll() {
  try {
    const [r, p, t, h, l] = await Promise.all([
      api('/api/v1/runs'),
      api('/api/v1/plans'),
      api('/api/v1/trash'),
      api('/api/v1/handoff/inbox'),
      api('/api/v1/logs')
    ])
    runs.value = r.items || []
    plans.value = p.items || []
    trash.value = t
    handoff.value = h.items || []
    logs.value = l.items || []
    if (selectedRun.value) {
      const cur = runs.value.find((x) => x.id === selectedRun.value.id)
      if (cur) selectedRun.value = cur
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function openRun(r) {
  selectedRun.value = r
  selectedSeqs.value = []
  try {
    const res = await api(`/api/v1/runs/${r.id}/journal`)
    journal.value = res.latest_by_seq || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function controlRun(runId, action) {
  try {
    await api(`/api/v1/runs/${runId}/${action}`, { method: 'POST' })
    emit('toast', `已发送 ${action} 指令`)
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function buildRollback(runId, selective = false) {
  try {
    const seqs = selective ? selectedSeqs.value : []
    const res = await api(`/api/v1/runs/${runId}/rollback`, { method: 'POST', body: { selected_seqs: seqs } })
    emit('toast', `已生成回滚计划 ${res.plan.id.slice(0, 8)}，请在「历史计划」中审批执行`)
    section.value = 'plans'
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function approveAndRunPlan(plan) {
  try {
    if (plan.kind === 'purge') {
      purgeModal.value = plan
      purgePhrase.value = ''
      return
    }
    await api(`/api/v1/plans/${plan.id}/approve`, {
      method: 'POST',
      body: {
        content_hash: plan.content_hash,
        confirm_destructive: ['trash', 'quarantine', 'merge_into', 'rmdir_empty'],
        confirm_large_batch: true,
        confirm_stale_snapshot: true
      }
    })
    await api(`/api/v1/plans/${plan.id}/execute`, { method: 'POST' })
    emit('toast', `已审批并执行计划 ${plan.id.slice(0, 8)}`)
    section.value = 'runs'
    await loadAll()
    emit('refresh-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function confirmPurgeExecute() {
  const plan = purgeModal.value
  if (!plan) return
  try {
    await api(`/api/v1/plans/${plan.id}/approve`, {
      method: 'POST',
      body: {
        content_hash: plan.content_hash,
        confirm_purge_phrase: purgePhrase.value.trim()
      }
    })
    await api(`/api/v1/plans/${plan.id}/execute`, { method: 'POST' })
    purgeModal.value = null
    emit('toast', '永久清除计划已启动')
    section.value = 'runs'
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function discardPlan(id) {
  try {
    await api(`/api/v1/plans/${id}/discard`, { method: 'POST' })
    emit('toast', '已废弃该计划')
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function buildPurgePlan(trashRunId) {
  try {
    const res = await api('/api/v1/trash/purge-plan', {
      method: 'POST',
      body: { backend: 'local', library_root: trash.value.library_root, trash_run_id: trashRunId }
    })
    purgeModal.value = res.plan
    purgePhrase.value = ''
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function pollHandoff() {
  try {
    const res = await api('/api/v1/handoff/poll', { method: 'POST' })
    emit('toast', `对账完成，新处理 ${res.count} 条 Manifest`)
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function clearLogs() {
  await api('/api/v1/logs', { method: 'DELETE' })
  logs.value = []
  emit('toast', '日志已清空')
}

function toggleSeq(seq) {
  if (selectedSeqs.value.includes(seq)) {
    selectedSeqs.value = selectedSeqs.value.filter((s) => s !== seq)
  } else {
    selectedSeqs.value = [...selectedSeqs.value, seq]
  }
}

defineExpose({ refresh: loadAll })
onMounted(loadAll)
</script>

<template>
  <div class="space-y-4">
    <!-- Sub-Navigation Segmented Bar -->
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
        <button
          v-for="tabItem in [
            { key: 'runs', label: `执行记录 (${runs.length})` },
            { key: 'plans', label: `历史计划 (${plans.length})` },
            { key: 'trash', label: `回收站 (${(trash.items || []).length})` },
            { key: 'handoff', label: `交接记录 (${handoff.length})` },
            { key: 'logs', label: '系统日志' }
          ]"
          :key="tabItem.key"
          type="button"
          class="h-7 px-3 rounded-md text-xs font-medium transition-colors"
          :class="section === tabItem.key ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="section = tabItem.key"
        >
          {{ tabItem.label }}
        </button>
      </div>
      <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink flex items-center gap-1.5" @click="loadAll">
        <LoomIcon name="refresh" :size="13" />
        <span>刷新</span>
      </button>
    </div>

    <!-- 1. Runs & Rollback -->
    <div v-if="section === 'runs'" class="grid grid-cols-1 lg:grid-cols-[340px_minmax(0,1fr)] gap-4">
      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 text-xs font-semibold text-ink">运行批次</div>
        <div v-if="runs.length === 0" class="p-6 text-center text-xs text-ink-muted">暂无执行记录</div>
        <div v-else class="divide-y divide-subtle max-h-[68vh] overflow-y-auto loom-scroll">
          <button
            v-for="r in runs"
            :key="r.id"
            type="button"
            class="w-full px-3.5 py-2.5 text-left hover:bg-subtle/40 transition-colors"
            :class="selectedRun?.id === r.id ? 'bg-accent/5' : ''"
            @click="openRun(r)"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="font-mono text-xs font-semibold text-ink">{{ r.id.slice(0, 10) }}</span>
              <span class="px-2 py-0.5 rounded-full text-[11px] font-medium bg-subtle text-ink-secondary">{{ r.status }}</span>
            </div>
            <div class="text-[11px] text-ink-muted mt-1 font-mono num-tabular">
              {{ r.kind }} · {{ r.backend }} · 成功 {{ r.counters?.applied || 0 }} / 失败 {{ r.counters?.failed || 0 }} · {{ fmtTime(r.started_at) }}
            </div>
          </button>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-3">
        <div v-if="!selectedRun" class="py-12 text-center text-xs text-ink-muted">选择左侧运行批次查看 WAL 操作日志或发起回滚</div>
        <template v-else>
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-subtle pb-3">
            <div>
              <div class="text-sm font-semibold text-ink font-mono">{{ selectedRun.id }}</div>
              <div class="text-xs text-ink-muted num-tabular">状态 {{ selectedRun.status }} · {{ selectedRun.backend }} · {{ fmtTime(selectedRun.started_at) }}</div>
            </div>
            <div class="flex items-center gap-1.5">
              <button v-if="selectedRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle text-xs" @click="controlRun(selectedRun.id, 'pause')">暂停</button>
              <button v-if="selectedRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-white text-xs" @click="controlRun(selectedRun.id, 'resume')">继续</button>
              <button v-if="selectedRun.status === 'running' || selectedRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md border border-red-500/40 text-red-600 text-xs" @click="controlRun(selectedRun.id, 'abort')">中止</button>
              <button v-if="selectedSeqs.length > 0" type="button" class="h-7 px-2.5 rounded-md border border-amber-500/40 text-amber-700 text-xs" @click="buildRollback(selectedRun.id, true)">
                回滚选中 ({{ selectedSeqs.length }})
              </button>
              <button type="button" class="h-7 px-2.5 rounded-md border border-subtle hover:border-strong text-xs" @click="buildRollback(selectedRun.id, false)">整批回滚</button>
            </div>
          </div>
          <div class="max-h-[56vh] overflow-y-auto loom-scroll divide-y divide-subtle">
            <div v-for="entry in journal" :key="entry.seq" class="py-2 flex items-center justify-between gap-2 text-xs">
              <label class="flex items-center gap-2 min-w-0 cursor-pointer">
                <input type="checkbox" :checked="selectedSeqs.includes(entry.seq)" :disabled="!entry.reversible" @change="toggleSeq(entry.seq)" />
                <span class="font-mono text-ink-muted num-tabular">#{{ entry.seq }}</span>
                <span class="px-1.5 py-0.5 rounded bg-subtle text-[11px]">{{ entry.op }}</span>
                <span class="font-mono text-ink truncate">{{ entry.actual?.name || entry.before?.name }}</span>
              </label>
              <span class="text-[11px] font-mono" :class="entry.phase === 'failed' ? 'text-red-600' : 'text-emerald-600'">{{ entry.phase }}</span>
            </div>
          </div>
        </template>
      </section>
    </div>

    <!-- 2. Plans History -->
    <section v-else-if="section === 'plans'" class="loom-panel rounded-xl overflow-hidden">
      <div v-if="plans.length === 0" class="p-6 text-center text-xs text-ink-muted">暂无历史计划</div>
      <div v-else class="divide-y divide-subtle">
        <div v-for="p in plans" :key="p.id" class="px-4 py-3 flex flex-wrap items-center justify-between gap-3 text-xs">
          <div class="min-w-0">
            <div class="flex items-center gap-2">
              <span class="font-mono font-semibold text-ink">{{ p.id.slice(0, 12) }}</span>
              <span class="px-2 py-0.5 rounded-full bg-subtle text-ink-secondary">{{ p.kind }}</span>
              <span class="px-2 py-0.5 rounded-full" :class="p.status === 'draft' ? 'bg-amber-500/10 text-amber-600' : 'bg-subtle text-ink-muted'">{{ p.status }}</span>
            </div>
            <div class="text-ink-muted font-mono num-tabular mt-1">
              {{ p.backend }} · 操作 {{ p.stats?.total_ops || 0 }} · 冲突 {{ p.stats?.blocking_conflicts || 0 }} · {{ fmtTime(p.created_at) }}
            </div>
          </div>
          <div class="flex items-center gap-2">
            <button v-if="p.status === 'draft'" type="button" class="h-7 px-3 rounded-md bg-accent text-white font-medium" @click="approveAndRunPlan(p)">审批并执行</button>
            <button v-if="p.status === 'draft'" type="button" class="h-7 px-2.5 rounded-md border border-subtle text-ink-secondary hover:text-red-600" @click="discardPlan(p.id)">废弃</button>
          </div>
        </div>
      </div>
    </section>

    <!-- 3. Trash -->
    <section v-else-if="section === 'trash'" class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <div>
          <div class="text-sm font-semibold text-ink">回收站 (.sorter-trash)</div>
          <div class="text-xs text-ink-muted font-mono">根路径: {{ trash.library_root || '--' }} · 默认保留 {{ trash.retention_days }} 天</div>
        </div>
      </div>
      <div v-if="!(trash.items || []).length" class="py-8 text-center text-xs text-ink-muted">回收站为空</div>
      <div v-else class="divide-y divide-subtle">
        <div v-for="item in trash.items" :key="item.run_id" class="py-2.5 flex items-center justify-between gap-3 text-xs">
          <div class="min-w-0">
            <div class="font-mono font-semibold text-ink">{{ item.run_id }}</div>
            <div class="text-ink-muted font-mono truncate">{{ item.path }} · {{ fmtTime(item.updated_at) }}</div>
          </div>
          <button type="button" class="h-7 px-3 rounded-md border border-red-500/40 text-red-600 hover:bg-red-500/10 flex items-center gap-1" @click="buildPurgePlan(item.run_id)">
            <LoomIcon name="trash" :size="13" />
            <span>永久清除</span>
          </button>
        </div>
      </div>
    </section>

    <!-- 4. Handoff -->
    <section v-else-if="section === 'handoff'" class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <div class="text-sm font-semibold text-ink">Loom Handoff v1 交接收件箱</div>
        <button type="button" class="h-7 px-3 rounded-md border border-subtle text-xs hover:border-strong" @click="pollHandoff">立即对账</button>
      </div>
      <div v-if="handoff.length === 0" class="py-8 text-center text-xs text-ink-muted">暂无交接记录</div>
      <div v-else class="divide-y divide-subtle">
        <div v-for="h in handoff" :key="h.manifest_id" class="py-2.5 flex items-center justify-between gap-2 text-xs">
          <div class="min-w-0">
            <div class="font-mono text-ink truncate">{{ h.output_ref }}</div>
            <div class="text-ink-muted font-mono">{{ h.manifest_id }} · {{ h.backend }} · {{ fmtTime(h.consumed_at) }}</div>
          </div>
          <span class="px-2 py-0.5 rounded-full bg-subtle text-ink-secondary">{{ h.status }}</span>
        </div>
      </div>
    </section>

    <!-- 5. System Logs -->
    <section v-else class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <div class="text-sm font-semibold text-ink">系统运行日志</div>
        <button type="button" class="h-7 px-3 rounded-md border border-subtle text-xs text-ink-secondary hover:text-red-600" @click="clearLogs">清空日志</button>
      </div>
      <div class="max-h-[60vh] overflow-y-auto loom-scroll font-mono text-xs divide-y divide-subtle/60">
        <div v-for="l in logs" :key="l.id" class="py-1.5 flex items-start gap-2.5">
          <span class="text-ink-muted shrink-0 num-tabular">{{ fmtTime(l.created_at) }}</span>
          <span class="px-1.5 rounded text-[11px] shrink-0" :class="l.level === 'error' ? 'bg-red-500/10 text-red-600' : l.level === 'warn' ? 'bg-amber-500/10 text-amber-600' : 'bg-subtle text-ink-secondary'">{{ l.topic }}</span>
          <span class="text-ink break-all">{{ l.message }}</span>
        </div>
      </div>
    </section>

    <!-- Purge Confirmation Modal -->
    <div v-if="purgeModal" class="fixed inset-0 z-50 bg-black/45 flex items-center justify-center p-4">
      <div class="loom-panel loom-overlay rounded-xl p-5 max-w-md w-full space-y-3">
        <div class="text-sm font-semibold text-red-600">确认永久清除回收站批次</div>
        <p class="text-xs text-ink-secondary">此操作不可逆，将永久删除该回收站目录。请输入确认短语 <code class="font-mono text-ink">PURGE {{ purgeModal.id.slice(0, 8) }}</code> 继续。</p>
        <input v-model="purgePhrase" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono text-xs" :placeholder="`PURGE ${purgeModal.id.slice(0, 8)}`" />
        <div class="flex justify-end gap-2 pt-1">
          <button type="button" class="h-8 px-3 rounded-lg border border-subtle text-xs" @click="purgeModal = null">取消</button>
          <button type="button" class="h-8 px-4 rounded-lg bg-red-600 text-white text-xs font-semibold" @click="confirmPurgeExecute">确认永久清除</button>
        </div>
      </div>
    </div>
  </div>
</template>
