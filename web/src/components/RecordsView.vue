<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import LoomIcon from './LoomIcon.vue'

const emit = defineEmits(['toast', 'refresh-overview'])

const section = ref('runs') // runs | plans | logs
const runs = ref([])
const selectedRun = ref(null)
const journal = ref([])
const selectedSeqs = ref([])
const plans = ref([])
const logs = ref([])

const STATUS_CN = {
  running: '整理中',
  paused: '已暂停',
  completed: '已完成',
  partial: '部分完成',
  aborted: '已停止',
  interrupted: '已中断',
  draft: '待确认',
  approved: '已确认',
  discarded: '已取消'
}

const KIND_CN = {
  apply: '文件整理',
  rollback: '撤销还原',
  purge: '清理回收站'
}

const BACKEND_CN = {
  cd2: 'CD2 云端',
  p115: '115 网盘',
  local: '本地'
}

const OP_CN = {
  mkdir: '建文件夹',
  move: '移动',
  rename: '改名',
  move_rename: '移动并改名',
  merge_into: '合并目录',
  trash: '移入回收站',
  quarantine: '移入待核对区',
  rmdir_empty: '删空目录'
}

const PHASE_CN = {
  applied: '成功',
  failed: '失败',
  skipped: '已跳过'
}

async function loadAll() {
  try {
    const [r, p, l] = await Promise.all([api('/api/v1/runs'), api('/api/v1/plans'), api('/api/v1/logs')])
    runs.value = r.items || []
    plans.value = p.items || []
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
    emit('toast', action === 'pause' ? '已暂停' : action === 'resume' ? '已继续整理' : '已停止整理')
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function buildRollback(runId, selective = false) {
  try {
    const seqs = selective ? selectedSeqs.value : []
    const res = await api(`/api/v1/runs/${runId}/rollback`, { method: 'POST', body: { selected_seqs: seqs } })
    emit('toast', '已生成撤销方案，点下方「确认执行」即可把文件放回原位')
    section.value = 'plans'
    await loadAll()
    return res
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function approveAndRunPlan(plan) {
  try {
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
    emit('toast', '已开始执行')
    section.value = 'runs'
    await loadAll()
    emit('refresh-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function discardPlan(id) {
  try {
    await api(`/api/v1/plans/${id}/discard`, { method: 'POST' })
    emit('toast', '已取消该草稿')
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
    <!-- Clean 3-tab Sub-Navigation -->
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
        <button
          v-for="tabItem in [
            { key: 'runs', label: `整理记录 (${runs.length})` },
            { key: 'plans', label: `待执行草稿 (${plans.filter(p => p.status === 'draft').length})` },
            { key: 'logs', label: '运行日志' }
          ]"
          :key="tabItem.key"
          type="button"
          class="h-7 px-3 rounded-md text-xs font-medium transition-colors cursor-pointer"
          :class="section === tabItem.key ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="section = tabItem.key"
        >
          {{ tabItem.label }}
        </button>
      </div>
      <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink flex items-center gap-1.5 cursor-pointer" @click="loadAll">
        <LoomIcon name="refresh" :size="13" />
        <span>刷新</span>
      </button>
    </div>

    <!-- 1. Runs & One-Click Undo -->
    <div v-if="section === 'runs'" class="grid grid-cols-1 lg:grid-cols-[340px_minmax(0,1fr)] gap-4">
      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/40 text-xs font-semibold text-ink">历史整理批次</div>
        <div v-if="runs.length === 0" class="p-8 text-center text-xs text-ink-muted">还没有整理记录</div>
        <div v-else class="divide-y divide-subtle max-h-[68vh] overflow-y-auto loom-scroll">
          <button
            v-for="r in runs"
            :key="r.id"
            type="button"
            class="w-full px-3.5 py-3 text-left hover:bg-subtle/40 transition-colors cursor-pointer"
            :class="selectedRun?.id === r.id ? 'bg-accent/5' : ''"
            @click="openRun(r)"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="text-xs font-semibold text-ink">{{ KIND_CN[r.kind] || r.kind }} · {{ BACKEND_CN[r.backend] || r.backend }}</span>
              <span class="px-2 py-0.5 rounded-full text-[11px] font-medium bg-subtle text-ink-secondary">{{ STATUS_CN[r.status] || r.status }}</span>
            </div>
            <div class="text-[11px] text-ink-muted mt-1 num-tabular">
              成功 {{ r.counters?.applied || 0 }} / 失败 {{ r.counters?.failed || 0 }} · {{ fmtTime(r.started_at) }}
            </div>
          </button>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-3">
        <div v-if="!selectedRun" class="py-16 text-center text-xs text-ink-muted">
          点击左侧任意一次整理记录，可查看每一步详情或一键撤销还原
        </div>
        <template v-else>
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-subtle pb-3">
            <div>
              <div class="text-sm font-semibold text-ink">
                {{ KIND_CN[selectedRun.kind] || selectedRun.kind }}（{{ STATUS_CN[selectedRun.status] || selectedRun.status }}）
              </div>
              <div class="text-xs text-ink-muted num-tabular mt-0.5">
                {{ BACKEND_CN[selectedRun.backend] || selectedRun.backend }} · {{ fmtTime(selectedRun.started_at) }}
              </div>
            </div>
            <div class="flex items-center gap-1.5">
              <button v-if="selectedRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle text-xs cursor-pointer" @click="controlRun(selectedRun.id, 'pause')">暂停</button>
              <button v-if="selectedRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-white text-xs cursor-pointer" @click="controlRun(selectedRun.id, 'resume')">继续</button>
              <button v-if="selectedRun.status === 'running' || selectedRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md border border-red-500/40 text-red-600 text-xs cursor-pointer" @click="controlRun(selectedRun.id, 'abort')">停止</button>
              <button v-if="selectedSeqs.length > 0" type="button" class="h-7 px-2.5 rounded-md border border-amber-500/40 text-amber-700 text-xs cursor-pointer" @click="buildRollback(selectedRun.id, true)">
                撤销选中的 {{ selectedSeqs.length }} 项
              </button>
              <button type="button" class="h-7 px-3 rounded-md border border-accent text-accent hover:bg-accent/5 text-xs font-medium cursor-pointer" @click="buildRollback(selectedRun.id, false)">
                一键撤销整次整理
              </button>
            </div>
          </div>

          <div class="max-h-[56vh] overflow-y-auto loom-scroll divide-y divide-subtle">
            <div v-for="entry in journal" :key="entry.seq" class="py-2 flex items-center justify-between gap-2 text-xs">
              <label class="flex items-center gap-2 min-w-0 cursor-pointer">
                <input type="checkbox" :checked="selectedSeqs.includes(entry.seq)" :disabled="!entry.reversible" @change="toggleSeq(entry.seq)" />
                <span class="px-1.5 py-0.5 rounded bg-subtle text-[11px] shrink-0">{{ OP_CN[entry.op] || entry.op }}</span>
                <span class="text-ink truncate">{{ entry.actual?.name || entry.src?.name || entry.dst?.name }}</span>
              </label>
              <span class="text-[11px] shrink-0" :class="entry.phase === 'failed' ? 'text-red-600' : 'text-emerald-600'">
                {{ PHASE_CN[entry.phase] || entry.phase }}
              </span>
            </div>
          </div>
        </template>
      </section>
    </div>

    <!-- 2. Draft Plans (including generated Undo/Rollback or Date-fold drafts) -->
    <section v-else-if="section === 'plans'" class="loom-panel rounded-xl overflow-hidden">
      <div v-if="plans.length === 0" class="p-8 text-center text-xs text-ink-muted">暂无草稿方案</div>
      <div v-else class="divide-y divide-subtle">
        <div v-for="p in plans" :key="p.id" class="px-4 py-3 flex flex-wrap items-center justify-between gap-3 text-xs">
          <div class="min-w-0 space-y-0.5">
            <div class="flex items-center gap-2">
              <span class="font-semibold text-ink">{{ KIND_CN[p.kind] || p.kind }}</span>
              <span class="px-2 py-0.5 rounded-full bg-subtle text-ink-secondary">{{ BACKEND_CN[p.backend] || p.backend }}</span>
              <span class="px-2 py-0.5 rounded-full" :class="p.status === 'draft' ? 'bg-amber-500/10 text-amber-600' : 'bg-subtle text-ink-muted'">
                {{ STATUS_CN[p.status] || p.status }}
              </span>
            </div>
            <div class="text-ink-muted num-tabular">
              共 {{ p.stats?.total_ops || 0 }} 个文件操作 · {{ fmtTime(p.created_at) }}
            </div>
          </div>
          <div class="flex items-center gap-2">
            <button v-if="p.status === 'draft'" type="button" class="h-7 px-3 rounded-md bg-accent text-white font-semibold cursor-pointer" @click="approveAndRunPlan(p)">确认执行</button>
            <button v-if="p.status === 'draft'" type="button" class="h-7 px-2.5 rounded-md border border-subtle text-ink-secondary hover:text-red-600 cursor-pointer" @click="discardPlan(p.id)">取消</button>
          </div>
        </div>
      </div>
    </section>

    <!-- 3. Logs -->
    <section v-else class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <div class="text-sm font-semibold text-ink">运行日志</div>
        <button type="button" class="h-7 px-3 rounded-md border border-subtle text-xs text-ink-secondary hover:text-red-600 cursor-pointer" @click="clearLogs">清空日志</button>
      </div>
      <div class="max-h-[60vh] overflow-y-auto loom-scroll text-xs divide-y divide-subtle/60">
        <div v-if="logs.length === 0" class="py-8 text-center text-ink-muted">暂无运行日志</div>
        <div v-for="l in logs" :key="l.id" class="py-1.5 flex items-start gap-2.5">
          <span class="text-ink-muted shrink-0 font-mono num-tabular">{{ fmtTime(l.created_at) }}</span>
          <span class="text-ink break-all">{{ l.message }}</span>
        </div>
      </div>
    </section>
  </div>
</template>
