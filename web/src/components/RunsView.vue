<script setup>
import { ref, onMounted, watch } from 'vue'
import { api, fmtTime } from '../api'

const props = defineProps({
  selectedRunId: { type: String, default: '' }
})
const emit = defineEmits(['toast', 'open-plan'])

const runs = ref([])
const activeRun = ref(null)
const journal = ref([])

async function refresh() {
  try {
    const res = await api('/api/v1/runs')
    runs.value = res.items || []
    const target = props.selectedRunId || activeRun.value?.id || runs.value[0]?.id
    if (target) await loadRun(target)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function loadRun(id) {
  try {
    const [r, j] = await Promise.all([api(`/api/v1/runs/${id}`), api(`/api/v1/runs/${id}/journal`)])
    activeRun.value = r
    journal.value = (j.latest_by_seq || []).slice().reverse()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

watch(() => props.selectedRunId, (id) => { if (id) loadRun(id) })

async function control(action) {
  if (!activeRun.value) return
  if (action === 'abort' && !confirm('确定中止当前执行？在途操作完成后将停机，已写日志仍可完整回滚。')) return
  try {
    await api(`/api/v1/runs/${activeRun.value.id}/${action}`, { method: 'POST' })
    emit('toast', `已发送 ${action} 指令`)
    await refresh()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function triggerRollback() {
  if (!activeRun.value) return
  try {
    const res = await api(`/api/v1/runs/${activeRun.value.id}/rollback`, { method: 'POST', body: {} })
    emit('toast', '已生成回滚计划草稿，请审阅审批')
    emit('open-plan', res.plan.id)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

defineExpose({ refresh })
onMounted(refresh)
</script>

<template>
  <div class="space-y-4">
    <div class="loom-panel rounded-xl px-4 py-3 flex items-center justify-between gap-2 flex-wrap">
      <div class="flex items-center gap-2">
        <span class="text-sm font-semibold text-ink">执行实时监控</span>
        <select :value="activeRun?.id || ''" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs font-mono" @change="loadRun($event.target.value)">
          <option v-for="r in runs" :key="r.id" :value="r.id">{{ r.id.slice(0, 8) }} · {{ r.kind }} ({{ r.status }})</option>
        </select>
      </div>
      <div v-if="activeRun" class="flex items-center gap-2 text-xs">
        <button v-if="activeRun.status === 'running'" type="button" class="h-8 px-3 rounded-lg border border-subtle" @click="control('pause')">暂停</button>
        <button v-if="activeRun.status === 'paused'" type="button" class="h-8 px-3 rounded-lg bg-accent text-white" @click="control('resume')">继续执行</button>
        <button v-if="activeRun.status === 'running' || activeRun.status === 'paused'" type="button" class="h-8 px-3 rounded-lg bg-red-600 text-white" @click="control('abort')">中止</button>
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle" @click="refresh">刷新</button>
      </div>
    </div>

    <div v-if="!activeRun" class="loom-panel rounded-xl p-12 text-center text-sm text-ink-muted">暂无执行任务</div>

    <template v-else>
      <!-- Safety Gate Alert (Canary / Stale / Loom Circuit) -->
      <div v-if="activeRun.status === 'paused'" class="p-4 rounded-xl border border-amber-500/50 bg-amber-500/10 flex items-center justify-between gap-3 flex-wrap text-xs">
        <div>
          <div class="font-semibold text-amber-700 dark:text-amber-300">安全闸门触发自动暂停：{{ activeRun.pause_reason || '人工暂停' }}</div>
          <div class="text-ink-secondary mt-0.5">请检查下方失败或跳过明细，决定继续运行还是中止并生成回滚计划。</div>
        </div>
        <div class="flex gap-2">
          <button type="button" class="h-8 px-3 rounded-lg bg-accent text-white" @click="control('resume')">继续</button>
          <button type="button" class="h-8 px-3 rounded-lg bg-red-600 text-white" @click="triggerRollback">中止并生成回滚计划</button>
        </div>
      </div>

      <!-- Counters -->
      <div class="grid grid-cols-2 md:grid-cols-6 gap-2.5 text-xs">
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">状态</div><div class="text-base font-semibold">{{ activeRun.status }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">波次 / Canary</div><div class="text-base font-semibold num-tabular">W{{ activeRun.counters?.current_wave ?? 0 }}/{{ activeRun.counters?.total_waves ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">已成功</div><div class="text-base font-semibold text-emerald-600 num-tabular">{{ activeRun.counters?.applied ?? 0 }} / {{ activeRun.counters?.total ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">已跳过 (过期)</div><div class="text-base font-semibold text-amber-600 num-tabular">{{ activeRun.counters?.skipped ?? 0 }} ({{ activeRun.counters?.stale ?? 0 }})</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">失败</div><div class="text-base font-semibold text-red-600 num-tabular">{{ activeRun.counters?.failed ?? 0 }}</div></div>
        <div class="loom-panel rounded-lg p-3"><div class="text-ink-muted">核验 / 空目录清理</div><div class="text-base font-semibold num-tabular">{{ activeRun.counters?.verified ?? 0 }} / {{ activeRun.counters?.empty_cleaned ?? 0 }}</div></div>
      </div>

      <!-- Live Journal Stream -->
      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-4 py-2.5 border-b border-subtle flex items-center justify-between text-xs">
          <span class="font-semibold text-ink">WAL 操作日志实时流（Append-Only JSONL）</span>
          <button type="button" class="text-accent hover:underline" @click="triggerRollback">整批生成回滚计划 →</button>
        </div>
        <div class="divide-y divide-[var(--border-subtle)] max-h-[420px] overflow-y-auto text-xs font-mono">
          <div v-for="e in journal" :key="`${e.seq}-${e.phase}`" class="px-4 py-2 flex items-center justify-between gap-3">
            <div class="min-w-0">
              <span class="text-ink-muted mr-2">#{{ e.seq }}</span>
              <span class="px-1.5 py-0.5 rounded mr-2" :class="e.phase === 'applied' ? 'bg-emerald-500/10 text-emerald-600' : e.phase === 'failed' ? 'bg-red-500/10 text-red-600' : 'bg-amber-500/10 text-amber-600'">{{ e.phase }}</span>
              <span class="text-ink">{{ e.op }} · {{ e.actual?.name || e.dst?.name || e.src?.name }}</span>
              <div v-if="e.err" class="text-red-600 mt-0.5">{{ e.err.code }}: {{ e.err.message }}</div>
            </div>
            <span class="text-ink-muted shrink-0">{{ fmtTime(e.ts) }}</span>
          </div>
        </div>
      </section>
    </template>
  </div>
</template>
