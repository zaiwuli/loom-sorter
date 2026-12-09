<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'

const emit = defineEmits(['toast', 'open-plan'])

const runs = ref([])
const trash = ref({ items: [], retention_days: 30 })
const selectedRun = ref(null)
const journalEntries = ref([])
const selectedSeqs = ref([])

async function load() {
  try {
    const [r, tr] = await Promise.all([api('/api/v1/runs'), api('/api/v1/trash')])
    runs.value = r.items || []
    trash.value = tr
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function inspectRun(r) {
  selectedRun.value = r
  selectedSeqs.value = []
  try {
    const j = await api(`/api/v1/runs/${r.id}/journal`)
    journalEntries.value = j.latest_by_seq || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function toggleSeq(seq) {
  const idx = selectedSeqs.value.indexOf(seq)
  if (idx >= 0) selectedSeqs.value.splice(idx, 1)
  else selectedSeqs.value.push(seq)
}

async function buildRollback(partial = false) {
  if (!selectedRun.value) return
  try {
    const body = partial && selectedSeqs.value.length ? { selected_seqs: selectedSeqs.value } : {}
    const res = await api(`/api/v1/runs/${selectedRun.value.id}/rollback`, { method: 'POST', body })
    emit('toast', `回滚计划草稿已生成（${res.plan.stats?.total_ops ?? 0} 项操作，含依赖闭合与 DRIFTED 检测）`)
    emit('open-plan', res.plan.id)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function createPurgePlan(trashRunId) {
  try {
    const res = await api('/api/v1/trash/purge-plan', {
      method: 'POST',
      body: { backend: 'local', library_root: trash.value.library_root, trash_run_id: trashRunId }
    })
    emit('toast', '已生成永久删除计划（purge），请前往计划页输入确认短语审批')
    emit('open-plan', res.plan.id)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div class="space-y-5">
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <!-- Run History -->
      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-4 py-3 border-b border-subtle flex items-center justify-between">
          <h3 class="text-sm font-semibold text-ink">运行历史（至少保留 30 次或 90 天）</h3>
          <button type="button" class="text-xs text-accent hover:underline" @click="load">刷新</button>
        </div>
        <div v-if="!runs.length" class="p-8 text-center text-xs text-ink-muted">暂无历史执行记录</div>
        <div v-else class="divide-y divide-[var(--border-subtle)] max-h-[420px] overflow-y-auto">
          <div
            v-for="r in runs"
            :key="r.id"
            class="px-4 py-3 flex items-center justify-between gap-2 text-xs cursor-pointer hover:bg-subtle/40"
            :class="selectedRun?.id === r.id ? 'bg-accent/5' : ''"
            @click="inspectRun(r)"
          >
            <div>
              <div class="font-medium text-ink">
                <span class="font-mono text-ink-muted mr-1.5">{{ r.id.slice(0, 8) }}</span>
                {{ r.kind }} · 成功 {{ r.counters?.applied ?? 0 }} / 失败 {{ r.counters?.failed ?? 0 }}
              </div>
              <div class="text-ink-muted mt-0.5">{{ r.backend }} · {{ fmtTime(r.started_at) }}</div>
            </div>
            <span class="px-2 py-0.5 rounded-full" :class="r.kind === 'purge' ? 'bg-red-500/10 text-red-600' : 'bg-emerald-500/10 text-emerald-600'">
              {{ r.kind === 'purge' ? '不可逆' : '可回滚' }}
            </span>
          </div>
        </div>
      </section>

      <!-- Journal Details + Selective Rollback -->
      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-4 py-3 border-b border-subtle flex items-center justify-between gap-2">
          <h3 class="text-sm font-semibold text-ink">操作明细与选择性回滚</h3>
          <div v-if="selectedRun" class="flex gap-2 text-xs">
            <button v-if="selectedSeqs.length" type="button" class="h-7 px-2.5 rounded bg-accent text-white" @click="buildRollback(true)">
              回滚选中 ({{ selectedSeqs.length }})
            </button>
            <button type="button" class="h-7 px-2.5 rounded border border-subtle" @click="buildRollback(false)">整批回滚</button>
          </div>
        </div>
        <div v-if="!selectedRun" class="p-8 text-center text-xs text-ink-muted">点击左侧任意 Run 查看 JSONL 明细并构造回滚计划</div>
        <div v-else class="divide-y divide-[var(--border-subtle)] max-h-[420px] overflow-y-auto text-xs font-mono">
          <label v-for="e in journalEntries" :key="e.seq" class="px-4 py-2 flex items-center gap-2.5 hover:bg-subtle/40 cursor-pointer">
            <input type="checkbox" :disabled="e.phase !== 'applied' || !e.reversible" :checked="selectedSeqs.includes(e.seq)" @change="toggleSeq(e.seq)" />
            <span class="text-ink-muted">#{{ e.seq }}</span>
            <span class="px-1.5 py-0.5 rounded bg-subtle">{{ e.op }}</span>
            <span class="truncate flex-1 text-ink">{{ e.actual?.name || e.dst?.name || e.src?.name }}</span>
            <span :class="e.phase === 'applied' ? 'text-emerald-600' : 'text-amber-600'">{{ e.phase }}</span>
          </label>
        </div>
      </section>
    </div>

    <!-- Trash & Purge Management -->
    <section class="loom-panel rounded-xl overflow-hidden">
      <div class="px-4 py-3 border-b border-subtle flex items-center justify-between">
        <div>
          <h3 class="text-sm font-semibold text-ink">回收站管理（.sorter-trash）</h3>
          <p class="text-xs text-ink-muted">默认保留 {{ trash.retention_days }} 天；永久删除必须通过独立的 purge Plan 并输入确认短语</p>
        </div>
      </div>
      <div v-if="!(trash.items || []).length" class="p-6 text-center text-xs text-ink-muted">回收站为空</div>
      <div v-else class="divide-y divide-[var(--border-subtle)]">
        <div v-for="t in trash.items" :key="t.run_id" class="px-4 py-2.5 flex items-center justify-between text-xs">
          <div>
            <div class="font-mono text-ink">{{ t.run_id }}</div>
            <div class="text-ink-muted font-mono">{{ t.path }} · {{ fmtTime(t.updated_at) }}</div>
          </div>
          <button type="button" class="h-7 px-3 rounded-lg bg-red-600 text-white font-medium" @click="createPurgePlan(t.run_id)">
            生成永久清空计划
          </button>
        </div>
      </div>
    </section>
  </div>
</template>
