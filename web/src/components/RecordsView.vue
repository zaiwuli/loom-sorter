<script setup>
import { ref, computed, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import PluginIcon from './PluginIcon.vue'
import ConfirmRunPanel from './ConfirmRunPanel.vue'

const emit = defineEmits(['toast', 'refresh-overview'])

const section = ref('runs') // runs | drafts | trash | logs
const runs = ref([])
const selectedRun = ref(null)
const journal = ref([])
const selectedSeqs = ref([])
const plans = ref([])
const trashData = ref({ library_root: '', retention_days: 30, items: [] })
const logs = ref([])
const confirmingPlan = ref(null)

const STATUS_CN = {
  running: '整理中',
  paused: '已暂停',
  completed: '已完成',
  partial: '部分完成',
  aborted: '已停止',
  interrupted: '已中断',
  draft: '待确认',
  approved: '已确认',
  discarded: '已废弃'
}

const KIND_CN = {
  apply: '文件整理',
  rollback: '撤销整理',
  purge: '永久删除回收站'
}

const BACKEND_CN = {
  cd2: '115（经 CD2）',
  p115: '115（直连）',
  local: '本地'
}

const OP_CN = {
  mkdir: '建文件夹',
  move: '移动',
  rename: '改名',
  move_rename: '移动并改名',
  merge_into: '合并目录',
  trash: '移入回收站',
  quarantine: '待核对区',
  rmdir_empty: '清理空目录',
  purge: '永久删除'
}

const activeDrafts = computed(() => plans.value.filter((p) => p.status === 'draft' || p.status === 'approved'))

async function loadAll() {
  try {
    const [r, p, t, l] = await Promise.allSettled([
      api('/api/v1/runs'),
      api('/api/v1/plans'),
      api('/api/v1/trash'),
      api('/api/v1/logs')
    ])
    if (r.status === 'fulfilled') runs.value = r.value.items || []
    if (p.status === 'fulfilled') plans.value = p.value.items || []
    if (t.status === 'fulfilled') trashData.value = t.value || { items: [], retention_days: 30 }
    if (l.status === 'fulfilled') logs.value = l.value.items || []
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
    emit('toast', action === 'pause' ? '已暂停' : action === 'resume' ? '已继续整理' : '已停止整理')
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function openConfirmForPlan(planId) {
  try {
    const res = await api(`/api/v1/plans/${planId}`)
    confirmingPlan.value = res.plan || res
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function buildRollback(runId, selective = false) {
  try {
    const seqs = selective ? selectedSeqs.value : []
    const res = await api(`/api/v1/runs/${runId}/rollback-plan`, {
      method: 'POST',
      body: { selected_seqs: seqs }
    })
    emit('toast', '已生成撤销草稿，请确认后执行')
    await loadAll()
    if (res.plan?.id) {
      confirmingPlan.value = res.plan
    } else {
      section.value = 'drafts'
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function discardPlan(planId) {
  try {
    await api(`/api/v1/plans/${planId}/discard`, { method: 'POST' })
    emit('toast', '草稿已废弃')
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function buildPurgeDraft(item) {
  try {
    const res = await api('/api/v1/trash/purge-plan', {
      method: 'POST',
      body: { backend: 'local', library_root: trashData.value.library_root, trash_run_id: item.run_id }
    })
    emit('toast', '已生成永久删除草稿，请输入确认短语后执行')
    await loadAll()
    if (res.plan?.id) {
      confirmingPlan.value = res.plan
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function clearLogs() {
  try {
    await api('/api/v1/logs/clear', { method: 'POST' })
    logs.value = []
    emit('toast', '运行日志已清空')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function onConfirmedExecuted() {
  confirmingPlan.value = null
  section.value = 'runs'
  await loadAll()
}

defineExpose({ refresh: loadAll })
onMounted(loadAll)
</script>

<template>
  <div class="max-w-6xl mx-auto space-y-4">
    <!-- 4 Sub-tabs Header -->
    <div class="flex items-center justify-between gap-2 flex-wrap">
      <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle text-xs">
        <button
          v-for="t in [
            { k: 'runs', l: `整理批次 (${runs.length})` },
            { k: 'drafts', l: `草稿 (${activeDrafts.length})` },
            { k: 'trash', l: `回收站 (${trashData.items?.length || 0})` },
            { k: 'logs', l: '运行日志' }
          ]"
          :key="t.k"
          type="button"
          class="h-8 px-3 rounded-md font-medium whitespace-nowrap transition-colors cursor-pointer"
          :class="section === t.k ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="section = t.k"
        >
          {{ t.l }}
        </button>
      </div>
      <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-xs text-ink-secondary inline-flex items-center gap-1.5 cursor-pointer" @click="loadAll">
        <PluginIcon icon="refresh" class="w-3.5 h-3.5" />
        <span>刷新</span>
      </button>
    </div>

    <!-- 1. 整理批次 -->
    <div v-if="section === 'runs'" class="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
      <div class="lg:col-span-5 loom-panel rounded-xl divide-y divide-[var(--border-subtle)] overflow-hidden">
        <div v-if="!runs.length" class="p-10 text-center text-xs text-ink-muted">暂无整理批次记录。</div>
        <div
          v-for="r in runs"
          :key="r.id"
          class="p-3.5 hover:bg-subtle/40 transition cursor-pointer space-y-1.5 text-xs"
          :class="selectedRun?.id === r.id ? 'bg-accent/5 ring-1 ring-inset ring-accent/30' : ''"
          @click="openRun(r)"
        >
          <div class="flex items-center justify-between gap-2">
            <span class="font-semibold text-ink">批次 #{{ r.id.slice(0, 8) }} · {{ BACKEND_CN[r.backend] || r.backend }}</span>
            <span class="px-2 py-0.5 rounded-full text-[11px] font-medium" :class="r.status === 'completed' ? 'bg-emerald-500/10 text-emerald-700' : r.status === 'running' ? 'bg-sky-500/10 text-sky-700' : 'bg-amber-500/10 text-amber-700'">
              {{ STATUS_CN[r.status] || r.status }}
            </span>
          </div>
          <div class="flex items-center justify-between text-ink-muted font-mono">
            <span>成功 {{ r.succeeded_ops || 0 }} / 失败 {{ r.failed_ops || 0 }} / 共 {{ r.total_ops || 0 }}</span>
            <span>{{ fmtTime(r.started_at) }}</span>
          </div>
        </div>
      </div>

      <div class="lg:col-span-7 loom-panel rounded-xl p-4 space-y-3 text-xs">
        <div v-if="!selectedRun" class="py-12 text-center text-ink-muted">点击左侧整理批次查看操作明细或执行撤销。</div>
        <template v-else>
          <div class="flex items-center justify-between gap-2 flex-wrap pb-2.5 border-b border-subtle">
            <div>
              <div class="text-sm font-semibold text-ink">批次 #{{ selectedRun.id.slice(0, 8) }}</div>
              <div class="text-ink-muted mt-0.5">{{ BACKEND_CN[selectedRun.backend] || selectedRun.backend }} · {{ fmtTime(selectedRun.started_at) }}</div>
            </div>
            <div class="flex items-center gap-1.5 flex-wrap">
              <button v-if="selectedRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle bg-surface font-medium cursor-pointer" @click="controlRun(selectedRun.id, 'pause')">暂停</button>
              <button v-if="selectedRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-accent-fg font-semibold cursor-pointer" @click="controlRun(selectedRun.id, 'resume')">继续</button>
              <button v-if="selectedRun.status === 'running' || selectedRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md border border-red-500/30 text-red-600 font-medium cursor-pointer" @click="controlRun(selectedRun.id, 'cancel')">停止</button>
              <button type="button" class="h-7 px-2.5 rounded-md border border-accent/35 bg-accent/10 text-accent font-semibold cursor-pointer" @click="buildRollback(selectedRun.id, false)">撤销整次整理</button>
            </div>
          </div>

          <div class="divide-y divide-[var(--border-subtle)] max-h-[52vh] overflow-y-auto loom-scroll">
            <div v-for="j in journal" :key="j.seq" class="py-2 flex items-center justify-between gap-2">
              <div class="min-w-0">
                <span class="font-medium text-ink">[{{ OP_CN[j.op_type] || j.op_type }}]</span>
                <span class="ml-1.5 font-mono text-ink-secondary break-all">{{ j.after?.name || j.before?.name || j.seq }}</span>
              </div>
              <span class="shrink-0 font-medium" :class="j.phase === 'applied' ? 'text-emerald-600' : j.phase === 'failed' ? 'text-red-600' : 'text-ink-muted'">
                {{ j.phase === 'applied' ? '成功' : j.phase === 'failed' ? '失败' : '跳过' }}
              </span>
            </div>
          </div>
        </template>
      </div>
    </div>

    <!-- 2. 草稿 -->
    <div v-else-if="section === 'drafts'" class="loom-panel rounded-xl divide-y divide-[var(--border-subtle)] overflow-hidden">
      <div v-if="!activeDrafts.length" class="p-10 text-center text-xs text-ink-muted">暂无待执行的整理草稿。在整理台预览、日期归档或撤销时会自动保存草稿。</div>
      <div v-for="p in activeDrafts" :key="p.id" class="p-4 flex items-center justify-between gap-3 flex-wrap text-xs">
        <div class="space-y-1">
          <div class="flex items-center gap-2">
            <span class="font-semibold text-ink">{{ KIND_CN[p.kind] || '文件整理' }} #{{ p.id.slice(0, 8) }}</span>
            <span class="px-2 py-0.5 rounded bg-subtle text-ink-secondary">{{ BACKEND_CN[p.backend] || p.backend }}</span>
            <span class="px-2 py-0.5 rounded bg-accent/10 text-accent font-medium">{{ STATUS_CN[p.status] || p.status }}</span>
          </div>
          <div class="text-ink-muted font-mono">
            共 {{ p.stats?.total_ops || 0 }} 项操作（回收站 {{ p.stats?.trash_count || 0 }} · 冲突 {{ p.stats?.blocking_conflicts || 0 }}） · {{ fmtTime(p.created_at) }}
          </div>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="h-8 px-3.5 rounded-lg bg-accent hover:bg-accent-hover text-accent-fg font-semibold cursor-pointer" @click="openConfirmForPlan(p.id)">
            确认执行
          </button>
          <button v-if="p.status === 'draft'" type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-ink-muted cursor-pointer" @click="discardPlan(p.id)">
            废弃
          </button>
        </div>
      </div>
    </div>

    <!-- 3. 回收站 -->
    <div v-else-if="section === 'trash'" class="loom-panel rounded-xl overflow-hidden">
      <div class="px-4 py-3 border-b border-subtle bg-subtle/40 text-xs text-ink-secondary flex items-center justify-between gap-2 flex-wrap">
        <span>回收站目录：<span class="font-mono text-ink">{{ trashData.library_root || '--' }}/.sorter-trash</span></span>
        <span>当前保留期：<strong>{{ trashData.retention_days || 30 }}</strong> 天</span>
      </div>
      <div v-if="!(trashData.items || []).length" class="p-10 text-center text-xs text-ink-muted">回收站为空。</div>
      <div v-else class="divide-y divide-[var(--border-subtle)] text-xs">
        <div v-for="it in trashData.items" :key="it.run_id" class="p-4 flex items-center justify-between gap-3 flex-wrap">
          <div class="space-y-0.5">
            <div class="font-semibold text-ink font-mono">批次 {{ it.run_id }}</div>
            <div class="text-ink-muted">文件数：{{ it.file_count ?? '--' }} · 移入时间：{{ fmtTime(it.mod_time || it.created_at) }}</div>
          </div>
          <div class="flex items-center gap-2">
            <button type="button" class="h-8 px-3 rounded-lg border border-accent/35 bg-accent/10 text-accent font-semibold cursor-pointer" @click="buildRollback(it.run_id, false)">
              恢复
            </button>
            <button type="button" class="h-8 px-3 rounded-lg border border-red-500/30 bg-red-500/10 text-red-600 dark:text-red-400 font-semibold cursor-pointer" @click="buildPurgeDraft(it)">
              永久删除
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- 4. 运行日志 -->
    <div v-else-if="section === 'logs'" class="loom-panel rounded-xl overflow-hidden">
      <div class="px-4 py-2.5 border-b border-subtle bg-subtle/40 flex items-center justify-between text-xs">
        <span class="text-ink-muted">最近 {{ logs.length }} 条运行日志</span>
        <button type="button" class="text-ink-secondary hover:text-red-600 font-medium cursor-pointer" @click="clearLogs">清空日志</button>
      </div>
      <div v-if="!logs.length" class="p-10 text-center text-xs text-ink-muted">暂无运行日志。</div>
      <div v-else class="divide-y divide-[var(--border-subtle)] max-h-[60vh] overflow-y-auto loom-scroll font-mono text-xs">
        <div v-for="l in logs" :key="l.id" class="px-4 py-2 flex items-start gap-3">
          <span class="shrink-0 text-ink-muted">{{ fmtTime(l.created_at) }}</span>
          <span class="shrink-0 uppercase font-semibold" :class="l.level === 'error' ? 'text-red-600' : l.level === 'warn' ? 'text-amber-600' : 'text-accent'">{{ l.topic || l.level }}</span>
          <span class="text-ink break-all">{{ l.message }}</span>
        </div>
      </div>
    </div>

    <!-- Unified ConfirmRunPanel Modal for Drafts / Rollback / Purge -->
    <div v-if="confirmingPlan" class="fixed inset-0 z-50 bg-slate-950/50 backdrop-blur-[2px] flex items-center justify-center p-4" @click.self="confirmingPlan = null">
      <div class="w-full max-w-2xl">
        <ConfirmRunPanel
          :plan="confirmingPlan"
          @toast="(m, t) => emit('toast', m, t)"
          @back="confirmingPlan = null"
          @executed="onConfirmedExecuted"
        />
      </div>
    </div>
  </div>
</template>
