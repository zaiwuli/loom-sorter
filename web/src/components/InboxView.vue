<script setup>
import { ref, computed, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import PluginIcon from './PluginIcon.vue'

const props = defineProps({
  overview: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['toast', 'organize-task', 'open-workbench', 'open-records', 'open-settings', 'reload-overview'])

const loading = ref(false)
const data = ref({ available: false, items: [], stats: {} })
const sortFilter = ref('pending') // pending | sorted | ignored | all
const kindFilter = ref('') // '' | extract | offline
const onlyDone = ref(true)
const query = ref('')
const busyId = ref(null)
const detailItem = ref(null)

async function loadTasks() {
  loading.value = true
  try {
    data.value = await api('/api/v1/loom-tasks')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    loading.value = false
  }
}

const syncingHandoff = ref(false)
async function syncHandoff() {
  syncingHandoff.value = true
  try {
    const res = await api('/api/v1/handoff/poll', { method: 'POST' })
    const accepted = (res.consumed || []).filter((c) => c.status === 'accepted').length
    const total = res.count ?? (res.consumed ? res.consumed.length : 0)
    emit('toast', accepted > 0 ? `已同步 ${total} 条交接清单，其中 ${accepted} 条已生成计划` : total > 0 ? `已处理 ${total} 条交接清单` : '交接清单已是最新')
    emit('reload-overview')
    await loadTasks()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    syncingHandoff.value = false
  }
}

const mergedItems = computed(() => {
  const tasks = (data.value.items || []).map((t) => ({ ...t, _source: 'task', _handoff: null }))
  const byTaskId = new Map()
  for (const t of tasks) byTaskId.set(String(t.id), t)

  const extraHandoffs = []
  for (const h of props.overview?.recent_handoff || []) {
    const linked = h.loom_task_id ? byTaskId.get(String(h.loom_task_id)) : null
    if (linked) {
      linked._handoff = h
    } else {
      extraHandoffs.push({
        id: `handoff-${h.manifest_id}`,
        _source: 'handoff',
        _handoff: h,
        title: h.title || h.manifest_id,
        kind: 'handoff',
        status: h.status === 'error' || h.status === 'stale' ? 'failed' : 'done',
        detail: h.error_message || (h.status === 'stale' ? '输出目录文件数与清单不一致' : '交接清单'),
        resolved_backend: h.backend || 'local',
        resolved_ref: h.output_ref || '',
        sort_status: h.plan_id ? 'sorted' : 'pending',
        last_plan_id: h.plan_id || '',
        updated_at: h.consumed_at ? Math.floor(new Date(h.consumed_at).getTime() / 1000) : 0,
        can_sort: !!h.output_ref
      })
    }
  }
  return [...tasks, ...extraHandoffs]
})

const filteredItems = computed(() => {
  const q = query.value.trim().toLowerCase()
  return mergedItems.value.filter((t) => {
    if (onlyDone.value && t.status !== 'done') return false
    if (kindFilter.value && t.kind !== kindFilter.value) return false
    const st = t.sort_status || 'pending'
    if (sortFilter.value !== 'all' && st !== sortFilter.value) return false
    if (q) {
      const hit = (t.title || '').toLowerCase().includes(q) || (t.detail || '').toLowerCase().includes(q)
      if (!hit) return false
    }
    return true
  })
})

const counts = computed(() => {
  let pending = 0
  let sorted = 0
  let ignored = 0
  for (const t of mergedItems.value) {
    if (onlyDone.value && t.status !== 'done') continue
    const st = t.sort_status || 'pending'
    if (st === 'sorted') sorted++
    else if (st === 'ignored') ignored++
    else pending++
  }
  return { pending, sorted, ignored, all: pending + sorted + ignored }
})

async function setSortStatus(t, nextStatus) {
  if (t._source !== 'task') return
  busyId.value = t.id
  try {
    await api(`/api/v1/loom-tasks/${t.id}/status`, { method: 'POST', body: { sort_status: nextStatus } })
    t.sort_status = nextStatus
    emit('toast', nextStatus === 'ignored' ? '已移至「不整理」' : '已恢复到「待整理」')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    busyId.value = null
  }
}

function fmtUnix(ts) {
  if (!ts) return '--'
  return new Date(ts * 1000).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

function storageLabel(t) {
  if (t.resolved_backend === 'local') return '本地'
  return '115'
}

function statusLabel(s) {
  return { queued: '排队中', running: '进行中', paused: '暂缓', done: '已完成', failed: '失败', canceled: '已取消' }[s] || s
}

function onSSEEvent(evName) {
  if (evName === 'loom.bridge' || evName === 'handoff.consumed' || evName === 'run.finished') {
    loadTasks()
  }
}

// --- Single-task deep link (?sort_task=<loom task id>) ---
// Landing with sort_task focuses exactly that one task (focused card above
// the list, list hidden) and auto-opens it in the workbench. If the task is
// not in the local snapshot yet, actively sync from Loom before giving up;
// only then show an explicit missing state — never silently dump the full
// list. The URL param is stripped only after resolution so a refresh during
// sync does not lose the target.
const initialSortTaskId = (() => {
  try {
    return new URLSearchParams(window.location.search).get('sort_task') || ''
  } catch {
    return ''
  }
})()
const focusedTaskId = ref(initialSortTaskId)
const focusedResolving = ref(!!initialSortTaskId)
const focusedMissing = ref(false)
const focusedSyncError = ref('')
const focusedOpenedFor = ref('')

const focusedTask = computed(() =>
  focusedTaskId.value ? mergedItems.value.find((x) => String(x.id) === focusedTaskId.value) || null : null
)

function findFocusedTask() {
  return mergedItems.value.find((x) => String(x.id) === focusedTaskId.value) || null
}

function stripSortTaskParam() {
  try {
    const params = new URLSearchParams(window.location.search)
    params.delete('sort_task')
    const clean = params.toString()
    history.replaceState(null, '', window.location.pathname + (clean ? '?' + clean : '') + window.location.hash)
  } catch {}
}

function clearFocused() {
  focusedTaskId.value = ''
  focusedMissing.value = false
  focusedSyncError.value = ''
  focusedOpenedFor.value = ''
  stripSortTaskParam()
}

async function resolveFocusedTask(forceSync) {
  if (!focusedTaskId.value) return
  focusedResolving.value = true
  focusedMissing.value = false
  focusedSyncError.value = ''
  try {
    let found = findFocusedTask()
    let syncErrMsg = ''
    if (!found || forceSync) {
      try {
        await api('/api/v1/loom-bridge/sync', { method: 'POST' })
        emit('reload-overview')
        await loadTasks()
        found = findFocusedTask()
      } catch (e) {
        syncErrMsg = e?.message || String(e)
      }
    }
    if (found) {
      // Only auto-open tasks that can actually be organized right now;
      // others stay on the focused card with the reason shown.
      if (found.can_sort && found.status === 'done') {
        const key = String(found.id)
        if (focusedOpenedFor.value !== key) {
          focusedOpenedFor.value = key
          emit('organize-task', found)
        }
        stripSortTaskParam()
      }
    } else if (syncErrMsg) {
      focusedSyncError.value = syncErrMsg
    } else {
      focusedMissing.value = true
    }
  } finally {
    focusedResolving.value = false
  }
}

defineExpose({ refresh: loadTasks, onSSEEvent })

onMounted(async () => {
  try {
    const tid = new URLSearchParams(window.location.search).get('sort_task')
    if (tid) focusedTaskId.value = String(tid)
  } catch {}
  await loadTasks()
  if (focusedTaskId.value) {
    await resolveFocusedTask(false)
  }
})
</script>

<template>
  <div class="space-y-4">
    <!-- Single-task focus (deep link ?sort_task=<id> from Loom) -->
    <section v-if="focusedTaskId" class="loom-panel rounded-xl overflow-hidden">
      <div class="px-4 py-3 border-b border-subtle flex items-center justify-between gap-2.5 flex-wrap">
        <div class="text-sm font-semibold text-ink">
          当前任务<span v-if="focusedTask" class="font-normal text-ink-secondary"> · {{ focusedTask.title }}</span>
        </div>
        <button type="button" class="h-7 px-2.5 rounded-md border border-subtle bg-surface hover:border-strong text-xs font-medium text-ink-secondary cursor-pointer" @click="clearFocused">查看全部任务</button>
      </div>
      <div class="p-4 space-y-3">
        <div v-if="focusedResolving" class="text-sm text-ink-muted flex items-center gap-2">
          <PluginIcon icon="refresh" class="w-4 h-4 animate-spin" />
          <span>正在从云锦同步任务 #{{ focusedTaskId }}…</span>
        </div>
        <template v-else-if="focusedSyncError">
          <div class="text-sm text-ink">同步任务 #{{ focusedTaskId }} 失败</div>
          <p class="text-xs text-ink-muted">与云锦同步时出错（网络不可达或联动鉴权失败）：{{ focusedSyncError }}。请检查联动状态后重试。</p>
          <div class="flex items-center gap-2 flex-wrap">
            <button type="button" class="h-8 px-3 rounded-lg bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="resolveFocusedTask(true)">重新同步</button>
            <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-xs font-medium text-ink-secondary cursor-pointer" @click="clearFocused">查看全部任务</button>
          </div>
        </template>
        <template v-else-if="focusedMissing">
          <div class="text-sm text-ink">未找到任务 #{{ focusedTaskId }}</div>
          <p class="text-xs text-ink-muted">该任务尚未同步到整理工具，或在云锦中已失效/被清理。请确认云锦中该任务仍存在后重试同步。</p>
          <div class="flex items-center gap-2 flex-wrap">
            <button type="button" class="h-8 px-3 rounded-lg bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="resolveFocusedTask(true)">重新同步</button>
            <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-xs font-medium text-ink-secondary cursor-pointer" @click="clearFocused">查看全部任务</button>
          </div>
        </template>
        <template v-else-if="focusedTask">
          <div v-if="!(focusedTask.can_sort && focusedTask.status === 'done')" class="text-xs text-amber-700 dark:text-amber-300">
            该任务当前不可直接整理（状态：{{ statusLabel(focusedTask.status) }}<span v-if="!focusedTask.can_sort"> · 未就绪</span>），可查看详情或等待任务完成后再试。
          </div>
          <div class="text-base font-semibold text-ink break-all">{{ focusedTask.title }}</div>
          <div class="text-xs text-ink-muted space-y-1">
            <div>类型：{{ focusedTask.kind === 'extract' ? '解压' : focusedTask.kind === 'handoff' ? '交接清单' : '离线' }} · 存储：{{ storageLabel(focusedTask) }} · 状态：{{ statusLabel(focusedTask.status) }}</div>
            <div v-if="focusedTask.resolved_label || focusedTask.detail" class="break-all">{{ focusedTask.resolved_label || focusedTask.detail }}</div>
          </div>
          <div class="flex items-center gap-2 flex-wrap">
            <button v-if="focusedTask.can_sort && focusedTask.status === 'done'" type="button" class="h-8 px-3 rounded-lg bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="emit('organize-task', focusedTask)">开始整理</button>
            <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-xs font-medium text-ink-secondary cursor-pointer" @click="clearFocused">查看全部任务</button>
          </div>
        </template>
      </div>
    </section>

    <!-- 4-Item Unified Clickable Summary Strip (matching Loom TaskCenterView) -->
    <div v-if="!focusedTaskId" class="grid grid-cols-2 lg:grid-cols-4 gap-3">
      <button
        v-for="c in [
          { k: 'pending', label: '待整理', val: counts.pending, icon: 'clock', tone: 'text-amber-600 dark:text-amber-400 bg-amber-500/10' },
          { k: 'sorted', label: '已整理', val: counts.sorted, icon: 'check', tone: 'text-emerald-600 dark:text-emerald-400 bg-emerald-500/10' },
          { k: 'ignored', label: '不整理', val: counts.ignored, icon: 'x', tone: 'text-slate-600 dark:text-slate-400 bg-slate-500/10' },
          { k: 'all', label: '全部任务', val: counts.all, icon: 'layers', tone: 'text-sky-600 dark:text-sky-400 bg-sky-500/10' }
        ]"
        :key="c.k"
        type="button"
        :aria-pressed="sortFilter === c.k"
        class="loom-panel rounded-xl px-4 py-3 text-left flex items-center justify-between gap-3 transition-colors duration-150 hover:border-strong cursor-pointer"
        :class="sortFilter === c.k ? 'border-accent ring-1 ring-inset ring-accent bg-accent/[0.03]' : ''"
        @click="sortFilter = c.k"
      >
        <div class="min-w-0">
          <div class="text-xs font-medium text-ink-muted truncate">{{ c.label }}</div>
          <div class="text-2xl font-semibold font-mono num-tabular text-ink mt-0.5">{{ c.val }}</div>
        </div>
        <div class="w-8 h-8 rounded-lg flex items-center justify-center shrink-0" :class="c.tone">
          <PluginIcon :icon="c.icon" class="w-4 h-4" />
        </div>
      </button>
    </div>

    <!-- Filter & Search Bar -->
    <section v-if="!focusedTaskId" class="loom-panel rounded-xl overflow-hidden">
      <div class="px-4 py-3 border-b border-subtle flex items-center justify-between gap-2.5 flex-wrap">
        <div class="flex items-center gap-2 flex-1 min-w-[240px] flex-wrap">
          <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle text-xs shrink-0">
            <button
              v-for="k in [
                { v: '', l: '全部任务' },
                { v: 'extract', l: '解压任务' },
                { v: 'offline', l: '离线任务' }
              ]"
              :key="k.v"
              type="button"
              class="h-7 px-2.5 rounded-md font-medium whitespace-nowrap transition-colors cursor-pointer"
              :class="kindFilter === k.v ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary hover:text-ink'"
              @click="kindFilter = k.v"
            >
              {{ k.l }}
            </button>
          </div>
          <div class="relative flex-1 min-w-[180px] max-w-xs">
            <PluginIcon icon="search" class="w-3.5 h-3.5 text-ink-muted absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
            <input v-model="query" placeholder="搜索任务名称..." class="w-full h-8 pl-8 pr-7 rounded-lg text-sm border border-subtle bg-subtle/60 focus:bg-surface focus:border-accent focus:outline-none transition-colors" />
            <button
              v-if="query"
              type="button"
              aria-label="清空搜索词"
              class="absolute right-1.5 top-1/2 -translate-y-1/2 w-5 h-5 rounded text-ink-muted hover:text-ink flex items-center justify-center cursor-pointer"
              @click="query = ''"
            >
              <PluginIcon icon="x" class="w-3 h-3" />
            </button>
          </div>
          <label class="inline-flex items-center gap-1.5 text-xs text-ink-secondary cursor-pointer select-none px-1">
            <input v-model="onlyDone" type="checkbox" class="w-3.5 h-3.5 accent-[rgb(var(--accent))]" />
            <span>只看已完成</span>
          </label>
        </div>

        <div class="flex items-center gap-2 shrink-0">
          <button type="button" title="同步云锦解压清单（立即拉取；按当前处理策略排队或生成待确认计划）" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface hover:border-strong text-ink-secondary flex items-center justify-center gap-1 text-xs cursor-pointer disabled:opacity-50" :disabled="syncingHandoff" @click="syncHandoff">
            <PluginIcon icon="inbox" class="w-3.5 h-3.5" :class="syncingHandoff ? 'animate-spin' : ''" />
            <span class="hidden sm:inline">同步清单</span>
          </button>
          <button type="button" title="刷新列表" class="w-8 h-8 rounded-lg border border-subtle bg-surface hover:border-strong text-ink-secondary flex items-center justify-center cursor-pointer" @click="loadTasks">
            <PluginIcon icon="refresh" class="w-3.5 h-3.5" :class="loading ? 'animate-spin' : ''" />
          </button>
        </div>
      </div>

      <!-- Empty States -->
      <div v-if="!loading && !data.available && !mergedItems.length" class="py-16 px-4 text-center space-y-3">
        <div class="w-11 h-11 mx-auto rounded-xl bg-accent/10 text-accent flex items-center justify-center">
          <PluginIcon icon="link" class="w-5 h-5" />
        </div>
        <div class="space-y-1">
          <div class="text-sm font-semibold text-ink">尚未联动云锦</div>
          <p class="text-xs text-ink-muted max-w-sm mx-auto">联动后，云锦完成的解压和离线任务（包括 115 与本地）会自动出现在这里。</p>
        </div>
        <div class="flex items-center justify-center gap-2 pt-1">
          <button type="button" class="h-8 px-3.5 rounded-lg bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="emit('open-settings', 'loom_link')">去联动</button>
          <button type="button" class="h-8 px-3.5 rounded-lg border border-subtle bg-surface text-xs font-semibold cursor-pointer" @click="emit('open-workbench')">直接整理目录</button>
        </div>
      </div>

      <div v-else-if="!loading && !filteredItems.length" class="py-16 px-4 text-center space-y-3">
        <div class="w-10 h-10 mx-auto rounded-lg bg-subtle border border-subtle flex items-center justify-center text-ink-muted">
          <PluginIcon icon="inbox" class="w-5 h-5" />
        </div>
        <div class="space-y-1">
          <div class="text-sm font-semibold text-ink">暂无待整理任务</div>
          <p class="text-xs text-ink-muted">也可以直接前往整理台选择 115 或本地目录进行整理。</p>
        </div>
        <button type="button" class="h-8 px-3.5 rounded-lg bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="emit('open-workbench')">整理目录</button>
      </div>

      <!-- Table Header -->
      <div v-else>
        <div class="hidden md:grid md:grid-cols-[minmax(0,1fr)_88px_72px_88px_112px_168px] md:items-center md:gap-3 px-4 h-9 border-b border-subtle bg-subtle/50 text-xs font-medium text-ink-muted">
          <span>任务名称</span>
          <span>类型</span>
          <span>存储</span>
          <span class="text-center">云锦状态</span>
          <span class="text-right">完成时间</span>
          <span class="text-right">操作</span>
        </div>

        <div class="divide-y divide-[var(--border-subtle)]">
          <div
            v-for="t in filteredItems"
            :key="t.id"
            class="px-4 py-3 flex flex-col gap-2 md:grid md:grid-cols-[minmax(0,1fr)_88px_72px_88px_112px_168px] md:items-center md:gap-3 hover:bg-subtle/40 transition-colors cursor-pointer"
            @click="detailItem = t"
          >
            <div class="min-w-0">
              <div class="flex items-center gap-1.5">
                <span class="text-sm font-medium text-ink truncate">{{ t.title }}</span>
                <span v-if="t._source === 'handoff'" class="shrink-0 px-1.5 py-0.5 rounded text-[10px] font-medium bg-accent/10 text-accent">交接清单</span>
                <span v-if="t._handoff && (t._handoff.status === 'stale' || t._handoff.status === 'error')" class="shrink-0 px-1.5 py-0.5 rounded text-[10px] font-medium bg-amber-500/15 text-amber-700 dark:text-amber-300">清单异常</span>
              </div>
              <div class="text-xs text-ink-muted truncate mt-0.5">
                {{ (t._handoff && (t._handoff.status === 'stale' || t._handoff.status === 'error')) ? (t._handoff.error_message || '输出目录文件数与清单不一致') : (t.detail || t.resolved_label || '--') }}
              </div>
            </div>

            <div class="hidden md:block text-xs text-ink-secondary">
              {{ t.kind === 'extract' ? '解压' : t.kind === 'handoff' ? '交接清单' : '离线' }}
            </div>

            <div class="hidden md:block">
              <span class="px-2 py-0.5 rounded-md text-[11px] font-medium" :class="t.resolved_backend === 'local' ? 'bg-violet-500/10 text-violet-700 dark:text-violet-300' : 'bg-accent/10 text-accent'">
                {{ storageLabel(t) }}
              </span>
            </div>

            <div class="hidden md:flex justify-center">
              <span class="px-2 py-0.5 rounded-full text-[11px] font-medium" :class="t.status === 'done' ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300' : t.status === 'failed' ? 'bg-red-500/10 text-red-600' : 'bg-sky-500/10 text-sky-700'">
                {{ statusLabel(t.status) }}
              </span>
            </div>

            <span class="hidden md:block text-xs font-mono text-ink-muted text-right">{{ fmtUnix(t.updated_at || t.created_at) }}</span>

            <div class="flex items-center justify-end gap-1.5" @click.stop>
              <button
                v-if="t.last_plan_id"
                type="button"
                class="h-7 px-2.5 rounded-md border border-subtle bg-surface hover:border-strong text-xs font-medium text-ink-secondary cursor-pointer"
                @click="emit('open-records')"
              >
                查看草稿
              </button>
              <button
                type="button"
                class="h-7 px-2.5 rounded-md bg-accent hover:bg-accent-hover text-accent-fg text-xs font-semibold cursor-pointer"
                @click="emit('organize-task', t)"
              >
                整理
              </button>
              <button
                v-if="t._source === 'task' && t.sort_status !== 'ignored'"
                type="button"
                :disabled="busyId === t.id"
                class="h-7 px-2 rounded-md border border-subtle bg-surface hover:border-strong text-xs text-ink-muted hover:text-ink cursor-pointer"
                @click="setSortStatus(t, 'ignored')"
              >
                不整理
              </button>
              <button
                v-else-if="t._source === 'task' && t.sort_status === 'ignored'"
                type="button"
                :disabled="busyId === t.id"
                class="h-7 px-2 rounded-md border border-subtle bg-surface hover:border-strong text-xs text-accent cursor-pointer"
                @click="setSortStatus(t, 'pending')"
              >
                恢复
              </button>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Task Detail Right Drawer (matching Loom TaskDetailDrawer) -->
    <div v-if="detailItem" class="fixed inset-0 z-40 flex justify-end bg-slate-950/45 backdrop-blur-[1px]" @click.self="detailItem = null">
      <aside class="w-full max-w-md h-full bg-surface border-l border-subtle flex flex-col">
        <div class="px-5 py-4 border-b border-subtle flex items-center justify-between gap-2">
          <h3 class="text-sm font-semibold text-ink truncate">任务详情</h3>
          <button type="button" class="w-7 h-7 rounded-md border border-subtle text-ink-secondary hover:text-ink flex items-center justify-center cursor-pointer" @click="detailItem = null">
            <PluginIcon icon="x" class="w-4 h-4" />
          </button>
        </div>
        <div class="flex-1 overflow-y-auto p-5 space-y-4 text-xs">
          <div>
            <div class="text-ink-muted">任务名称</div>
            <div class="text-sm font-semibold text-ink mt-1 break-all">{{ detailItem.title }}</div>
          </div>
          <div class="grid grid-cols-2 gap-3">
            <div class="rounded-xl bg-subtle/50 border border-subtle p-3">
              <div class="text-ink-muted">存储位置</div>
              <div class="font-semibold text-ink mt-0.5">{{ storageLabel(detailItem) }}</div>
            </div>
            <div class="rounded-xl bg-subtle/50 border border-subtle p-3">
              <div class="text-ink-muted">云锦状态</div>
              <div class="font-semibold text-ink mt-0.5">{{ statusLabel(detailItem.status) }}</div>
            </div>
          </div>
          <div>
            <div class="text-ink-muted">目标目录 / 标识</div>
            <div class="font-mono text-ink mt-1 break-all bg-subtle/50 p-2.5 rounded-lg border border-subtle">{{ detailItem.cd2_path || detailItem.resolved_ref || detailItem.target_cid || '--' }}</div>
          </div>
          <div>
            <div class="text-ink-muted">详情说明</div>
            <div class="text-ink-secondary mt-1 leading-relaxed">{{ detailItem.detail || '暂无详细说明' }}</div>
          </div>
          <div v-if="detailItem._handoff" class="rounded-xl border border-subtle p-3 space-y-1">
            <div class="font-semibold text-ink">关联交接清单</div>
            <div class="font-mono text-ink-muted">{{ detailItem._handoff.manifest_id }}</div>
            <div class="text-ink-secondary">状态：{{ detailItem._handoff.status }} · {{ fmtTime(detailItem._handoff.consumed_at) }}</div>
          </div>
        </div>
        <div class="px-5 py-3 border-t border-subtle flex justify-end gap-2">
          <button type="button" class="h-9 px-4 rounded-xl bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="emit('organize-task', detailItem); detailItem = null">
            前往整理台整理
          </button>
        </div>
      </aside>
    </div>
  </div>
</template>
