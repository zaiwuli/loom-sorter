<script setup>
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { api, fmtBytes } from '../api'
import LoomIcon from './LoomIcon.vue'

const props = defineProps({ overview: { type: Object, default: () => ({}) } })
const emit = defineEmits(['toast', 'refresh-overview', 'open-records', 'open-settings'])

// Top-level workspace mode: 'tasks' (Loom Task Center) | 'browse' (Manual Directory Browser)
const mode = ref('tasks')

// Loom Task List state
const tasksLoading = ref(false)
const tasksData = ref({ available: false, db_path: '', error: '', p115_connected: false, stats: {}, items: [] })
const taskStatFilter = ref('') // '' | pending_sort | active | sorted | ignored
const taskKindFilter = ref('') // '' | extract | offline
const taskQuery = ref('')
const busyTaskId = ref(null)

// Right Slide-Over Sort Drawer (when clicking 整理 on a Loom task)
const drawerOpen = ref(false)
const activeTask = ref(null)

// Shared Preview & Execution state (used by both Task Sort Drawer and Manual Browser)
const backend = ref('local')
const currentRef = ref('')
const currentName = ref('')
const parentRef = ref('')
const breadcrumbs = ref([])
const quickRoots = ref([])
const entries = ref([])
const browsing = ref(false)
const browseError = ref('')
const filterText = ref('')
const browseInitialized = ref(false)

const previewing = ref(false)
const previewData = ref(null)
const previewError = ref('')
const expandedTargets = ref({})
const excludedKeys = ref({})

const confirmDestructive = ref({ trash: false, quarantine: false, merge_into: false, rmdir_empty: false })
const confirmLargeBatch = ref(false)
const executing = ref(false)
const activeRun = ref(null)

const LOOM_STATUS_META = {
  queued: { label: '排队中', cls: 'bg-subtle text-ink-secondary' },
  running: { label: '进行中', cls: 'bg-sky-500/10 text-sky-600 dark:text-sky-400' },
  paused: { label: '已暂停', cls: 'bg-amber-500/10 text-amber-600 dark:text-amber-400' },
  done: { label: '已完成', cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' },
  failed: { label: '失败', cls: 'bg-red-500/10 text-red-600' },
  canceled: { label: '已取消', cls: 'bg-subtle text-ink-muted' }
}

const SORT_STATUS_META = {
  pending: { label: '待整理', cls: 'bg-accent/10 text-accent border border-accent/25' },
  sorted: { label: '已整理', cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' },
  ignored: { label: '已忽略', cls: 'bg-subtle text-ink-muted' }
}

const POLICY_OPTIONS = [
  { value: '', label: '自动判断' },
  { value: 'KEEP_WHOLE', label: '整包移动' },
  { value: 'UNPACK', label: '拆开整理' },
  { value: 'STAGING', label: '先不动' }
]

const POLICY_SELECT_CLS = {
  '': 'bg-surface text-ink-secondary border-subtle',
  KEEP_WHOLE: 'bg-amber-500/10 text-amber-700 dark:text-amber-300 border-amber-500/40',
  UNPACK: 'bg-sky-500/10 text-sky-700 dark:text-sky-300 border-sky-500/40',
  STAGING: 'bg-subtle text-ink-muted border-strong'
}

const ACTION_META = {
  move: { label: '移动', cls: 'bg-accent/10 text-accent' },
  rename: { label: '改名', cls: 'bg-sky-500/10 text-sky-600' },
  move_rename: { label: '移动并改名', cls: 'bg-accent/10 text-accent' },
  group_series: { label: '归入系列', cls: 'bg-emerald-500/10 text-emerald-600' },
  trash: { label: '移入回收站', cls: 'bg-red-500/10 text-red-600' },
  quarantine: { label: '移入隔离区', cls: 'bg-amber-500/10 text-amber-600' },
  rmdir_empty: { label: '清理空目录', cls: 'bg-slate-500/10 text-ink-muted' },
  skip: { label: '保持原位', cls: 'bg-subtle text-ink-muted' }
}

const bridge = computed(() => props.overview?.loom_bridge || {})
const taskStats = computed(() => tasksData.value?.stats || { total: 0, pending_sort: 0, active: 0, sorted: 0, ignored: 0, failed: 0 })

const filteredTasks = computed(() => {
  const q = taskQuery.value.trim().toLowerCase()
  return (tasksData.value?.items || []).filter((t) => {
    if (taskKindFilter.value === 'extract' && t.kind !== 'extract') return false
    if (taskKindFilter.value === 'offline' && t.kind === 'extract') return false
    if (taskStatFilter.value === 'pending_sort' && !(t.status === 'done' && t.sort_status === 'pending')) return false
    if (taskStatFilter.value === 'active' && !['running', 'queued', 'paused'].includes(t.status)) return false
    if (taskStatFilter.value === 'sorted' && t.sort_status !== 'sorted') return false
    if (taskStatFilter.value === 'ignored' && t.sort_status !== 'ignored') return false
    if (q) {
      const hay = `${t.title || ''} ${t.detail || ''} ${t.resolved_label || ''}`.toLowerCase()
      if (!hay.includes(q)) return false
    }
    return true
  })
})

const filteredEntries = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  if (!q) return entries.value
  return entries.value.filter((e) => e.name.toLowerCase().includes(q))
})

const dirEntries = computed(() => entries.value.filter((e) => e.kind === 'dir'))
const planStats = computed(() => previewData.value?.plan?.stats || {})
const planOpsCount = computed(() => (previewData.value?.plan?.operations || []).length)
const targetTree = computed(() => previewData.value?.target_tree || [])

const libraryTargetLabel = computed(() => {
  const root = previewData.value?.library_root || ''
  if (!root) return '未设置'
  if (backend.value === 'p115') {
    if (root === '0') return '115 网盘根目录 (0)'
    if (bridge.value?.cloud_root_cid === root && bridge.value?.cloud_root_name) {
      return `${bridge.value.cloud_root_name} (CID ${root})`
    }
    return `115 目录 (CID ${root})`
  }
  return root
})

const neededDestructive = computed(() => {
  const st = planStats.value
  const list = []
  if (st.trash_count > 0) list.push({ key: 'trash', label: `移入回收站 (${st.trash_count})` })
  if (st.quarantine_count > 0) list.push({ key: 'quarantine', label: `移入隔离区 (${st.quarantine_count})` })
  if (st.merge_count > 0) list.push({ key: 'merge_into', label: `合并同名目录 (${st.merge_count})` })
  if (st.rmdir_empty_count > 0) list.push({ key: 'rmdir_empty', label: `清理空目录 (${st.rmdir_empty_count})` })
  return list
})

const executeBlockReason = computed(() => {
  if (executing.value) return '正在启动...'
  if (previewing.value) return '正在分析...'
  if (!previewData.value) return '尚未生成预览'
  if (planOpsCount.value === 0) return '当前没有需要移动的文件'
  if ((planStats.value.blocking_conflicts || 0) > 0) return `有 ${planStats.value.blocking_conflicts} 项冲突需要先跳过`
  for (const item of neededDestructive.value) {
    if (!confirmDestructive.value[item.key]) return '请先勾选左侧确认项'
  }
  if (planOpsCount.value > 500 && !confirmLargeBatch.value) return '请先勾选批量确认'
  return ''
})

const canExecute = computed(() => executeBlockReason.value === '')

function formatTimeShort(ts) {
  if (!ts) return '--'
  const d = new Date(ts * 1000)
  return d.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

function taskKindLabel(t) {
  return t?.kind === 'extract' ? '解压任务' : '离线任务'
}

function toggleStatFilter(val) {
  taskStatFilter.value = taskStatFilter.value === val ? '' : val
}

async function loadLoomTasks(syncFirst = false) {
  tasksLoading.value = true
  try {
    if (syncFirst) {
      await api('/api/v1/loom-bridge/sync', { method: 'POST' })
    }
    tasksData.value = await api('/api/v1/loom-tasks')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    tasksLoading.value = false
  }
}

async function setTaskSortStatus(task, nextStatus) {
  busyTaskId.value = task.id
  try {
    await api(`/api/v1/loom-tasks/${task.id}/status`, {
      method: 'POST',
      body: { sort_status: nextStatus }
    })
    await loadLoomTasks(false)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    busyTaskId.value = null
  }
}

async function openTaskSortDrawer(task) {
  if (!task.resolved_ref) {
    emit('toast', '该任务未解析到可整理的输出路径，请检查 Loom 配置或切到「浏览任意目录」手动选择', 'error')
    return
  }
  if (task.resolved_backend === 'p115' && !tasksData.value.p115_connected) {
    emit('toast', '115 网盘未连接，请先去「设置」检查 Loom 共享目录或 115 Cookie', 'error')
    return
  }
  activeTask.value = task
  drawerOpen.value = true
  await browse(task.resolved_ref, task.resolved_backend || 'local', true)
}

function closeDrawer() {
  drawerOpen.value = false
  activeTask.value = null
}

function openTaskInBrowser(task) {
  closeDrawer()
  mode.value = 'browse'
  browseInitialized.value = true
  browse(task.resolved_ref || '', task.resolved_backend || 'local', true)
}

function switchToBrowse() {
  mode.value = 'browse'
  if (!browseInitialized.value) {
    browseInitialized.value = true
    const br = bridge.value
    if (props.overview?.p115_connected) {
      browse(br?.extract_output_cid || br?.cloud_root_cid || '0', 'p115', true)
    } else {
      browse(br?.local_extract_output || br?.local_work_dir || '', 'local', true)
    }
  }
}

function buildOverridesPayload() {
  return Object.entries(excludedKeys.value)
    .filter(([, v]) => v)
    .map(([k]) => ({ stable_key: k, field: 'exclude', value: 'true' }))
}

function resetConfirmations() {
  confirmDestructive.value = { trash: false, quarantine: false, merge_into: false, rmdir_empty: false }
  confirmLargeBatch.value = false
}

async function browse(targetRef = '', targetBackend = backend.value, autoPreview = true) {
  backend.value = targetBackend
  browsing.value = true
  browseError.value = ''
  previewError.value = ''
  try {
    const qs = new URLSearchParams({ backend: targetBackend })
    if (targetRef) qs.set('ref', targetRef)
    const res = await api(`/api/v1/browse?${qs.toString()}`)
    currentRef.value = res.current_ref || ''
    currentName.value = res.current_name || ''
    parentRef.value = res.parent_ref || ''
    breadcrumbs.value = res.breadcrumbs || []
    quickRoots.value = res.quick_roots || []
    entries.value = res.entries || []
    excludedKeys.value = {}
    resetConfirmations()
    if (autoPreview && currentRef.value) {
      await runLivePreview(false)
    } else {
      previewData.value = null
    }
  } catch (e) {
    browseError.value = e.message
    entries.value = []
    previewData.value = null
  } finally {
    browsing.value = false
  }
}

async function runLivePreview(rescan = false) {
  if (!currentRef.value) return
  previewing.value = true
  previewError.value = ''
  try {
    const res = await api('/api/v1/workbench/preview', {
      method: 'POST',
      body: {
        backend: backend.value,
        root_ref: currentRef.value,
        rescan,
        overrides: buildOverridesPayload()
      }
    })
    previewData.value = res
    const nextExp = {}
    for (const [idx, node] of (res.target_tree || []).entries()) {
      nextExp[node.target_dir] = idx < 4
    }
    expandedTargets.value = nextExp
  } catch (e) {
    previewError.value = e.message
  } finally {
    previewing.value = false
  }
}

async function setFolderPolicy(entry, nextPolicy) {
  try {
    await api('/api/v1/folder-policies', {
      method: 'PUT',
      body: {
        backend: backend.value,
        folder_key: entry.stable_key,
        name: entry.name,
        rel_path: entry.rel_path,
        policy: nextPolicy || 'AUTO'
      }
    })
    entry.folder_policy = nextPolicy
    await runLivePreview(false)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function toggleExclude(stableKey) {
  excludedKeys.value = { ...excludedKeys.value, [stableKey]: !excludedKeys.value[stableKey] }
  runLivePreview(false)
}

function toggleTargetNode(dir) {
  expandedTargets.value = { ...expandedTargets.value, [dir]: !expandedTargets.value[dir] }
}

async function executeInPlace() {
  if (!previewData.value?.plan) return
  executing.value = true
  try {
    const confirmed = neededDestructive.value.filter((d) => confirmDestructive.value[d.key]).map((d) => d.key)
    const res = await api('/api/v1/workbench/execute', {
      method: 'POST',
      body: {
        backend: backend.value,
        root_ref: currentRef.value,
        library_root: previewData.value.library_root,
        content_hash: previewData.value.plan.content_hash,
        confirm_destructive: confirmed,
        confirm_large_batch: confirmLargeBatch.value,
        overrides: buildOverridesPayload(),
        loom_task_id: activeTask.value?.id || 0
      }
    })
    emit('toast', `已开始整理 (${res.plan.operations?.length || planOpsCount.value} 项)`)
    resetConfirmations()
    if (drawerOpen.value) {
      closeDrawer()
    }
    await Promise.all([refreshActiveRun(), loadLoomTasks(false)])
    emit('refresh-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    executing.value = false
  }
}

async function refreshActiveRun() {
  try {
    const res = await api('/api/v1/runs')
    const list = res.items || []
    const running = list.find((r) => r.status === 'running' || r.status === 'paused')
    if (running) {
      activeRun.value = running
    } else if (activeRun.value) {
      const updated = list.find((r) => r.id === activeRun.value.id)
      if (updated) activeRun.value = updated
    }
  } catch {}
}

async function controlRun(action) {
  if (!activeRun.value) return
  try {
    await api(`/api/v1/runs/${activeRun.value.id}/${action}`, { method: 'POST' })
    await refreshActiveRun()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function onSSEEvent(evName) {
  if (evName.startsWith('run.')) {
    refreshActiveRun().then(() => {
      if (evName === 'run.finished') {
        loadLoomTasks(false)
        if (mode.value === 'browse' && currentRef.value) {
          browse(currentRef.value, backend.value, true)
        }
      }
    })
  } else if (evName === 'loom.bridge') {
    loadLoomTasks(false)
  }
}

function onKeydown(e) {
  if (e.key === 'Escape' && drawerOpen.value) {
    closeDrawer()
  }
}

defineExpose({ onSSEEvent })

onMounted(() => {
  loadLoomTasks(false)
  refreshActiveRun()
  window.addEventListener('keydown', onKeydown)
})

onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <div class="flex flex-col gap-3 pb-24">
    <!-- Active Run Progress Bar (visible across both modes when sorting is running) -->
    <section
      v-if="activeRun && (activeRun.status === 'running' || activeRun.status === 'paused')"
      class="loom-panel rounded-xl px-4 py-3 flex flex-wrap items-center justify-between gap-3 border-accent/30 bg-accent/5"
    >
      <div class="flex items-center gap-3 flex-1 min-w-[240px]">
        <span class="px-2 py-0.5 rounded-full text-xs font-semibold" :class="activeRun.status === 'running' ? 'bg-accent text-white' : 'bg-amber-500/15 text-amber-600'">
          {{ activeRun.status === 'running' ? '正在整理' : '已暂停' }}
        </span>
        <div class="flex-1 max-w-md">
          <div class="h-2 rounded-full bg-subtle overflow-hidden">
            <div
              class="h-full bg-accent transition-all"
              :style="{ width: `${activeRun.counters?.total ? Math.round(((activeRun.counters.applied + activeRun.counters.failed + activeRun.counters.skipped) / activeRun.counters.total) * 100) : 0}%` }"
            />
          </div>
          <div class="text-[11px] text-ink-muted font-mono num-tabular mt-1">
            成功 {{ activeRun.counters?.applied || 0 }} / 失败 {{ activeRun.counters?.failed || 0 }} / 共 {{ activeRun.counters?.total || 0 }}
          </div>
        </div>
      </div>
      <div class="flex items-center gap-1.5">
        <button v-if="activeRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs" @click="controlRun('pause')">暂停</button>
        <button v-if="activeRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-white text-xs" @click="controlRun('resume')">继续</button>
        <button type="button" class="h-7 px-2.5 rounded-md border border-red-500/40 bg-surface text-red-600 text-xs" @click="controlRun('abort')">停止</button>
      </div>
    </section>

    <!-- Top Mode Switcher -->
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
        <button
          type="button"
          class="h-8 px-3.5 rounded-md text-xs font-semibold flex items-center gap-1.5 transition-colors"
          :class="mode === 'tasks' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="mode = 'tasks'"
        >
          <LoomIcon name="link" :size="14" />
          <span>Loom 任务列表</span>
          <span
            v-if="taskStats.pending_sort > 0"
            class="px-1.5 py-0.2 rounded-full bg-accent text-white text-[10px] font-mono num-tabular"
          >
            {{ taskStats.pending_sort }}
          </span>
        </button>
        <button
          type="button"
          class="h-8 px-3.5 rounded-md text-xs font-semibold flex items-center gap-1.5 transition-colors"
          :class="mode === 'browse' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="switchToBrowse"
        >
          <LoomIcon name="folder" :size="14" />
          <span>浏览任意目录</span>
        </button>
      </div>

      <div class="flex items-center gap-2">
        <button
          type="button"
          class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1.5"
          @click="emit('open-records')"
        >
          <LoomIcon name="history" :size="13" />
          <span>整理记录与撤销</span>
        </button>
      </div>
    </div>

    <!-- ================================================================ -->
    <!-- MODE 1: LOOM TASK CENTER (Mirrors Loom's TaskCenterView.vue)      -->
    <!-- ================================================================ -->
    <template v-if="mode === 'tasks'">
      <!-- Bridge Not Connected Warning -->
      <section v-if="!tasksLoading && !tasksData.available" class="loom-panel rounded-xl p-5 space-y-2.5">
        <div class="text-sm font-semibold text-ink">暂未读取到 Loom 任务列表</div>
        <div class="text-xs text-ink-secondary">
          {{ tasksData.error || '未检测到共享目录中的 loom.db' }}
          <span v-if="tasksData.db_path" class="font-mono text-ink-muted">({{ tasksData.db_path }})</span>
        </div>
        <div class="flex items-center gap-2 pt-1">
          <button type="button" class="h-8 px-3 rounded-lg bg-accent text-white text-xs font-semibold" @click="loadLoomTasks(true)">重新检测</button>
          <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink" @click="emit('open-settings')">去设置检查</button>
          <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink" @click="switchToBrowse">直接浏览目录</button>
        </div>
      </section>

      <!-- Connected: Loom-style Stat Pills + Filter Bar + Task List -->
      <template v-else>
        <!-- Stat Cards (clickable filters, matching Loom) -->
        <div class="grid grid-cols-2 sm:grid-cols-5 gap-2">
          <button
            type="button"
            class="loom-panel rounded-xl px-3.5 py-2.5 text-left transition-colors"
            :class="taskStatFilter === '' ? 'border-accent bg-accent/5' : 'hover:border-strong'"
            @click="taskStatFilter = ''"
          >
            <div class="text-[11px] text-ink-muted">全部任务</div>
            <div class="text-lg font-semibold font-mono num-tabular text-ink mt-0.5">{{ taskStats.total || 0 }}</div>
          </button>
          <button
            type="button"
            class="loom-panel rounded-xl px-3.5 py-2.5 text-left transition-colors"
            :class="taskStatFilter === 'pending_sort' ? 'border-accent bg-accent/5' : 'hover:border-strong'"
            @click="toggleStatFilter('pending_sort')"
          >
            <div class="text-[11px] text-accent font-medium">待整理</div>
            <div class="text-lg font-semibold font-mono num-tabular text-accent mt-0.5">{{ taskStats.pending_sort || 0 }}</div>
          </button>
          <button
            type="button"
            class="loom-panel rounded-xl px-3.5 py-2.5 text-left transition-colors"
            :class="taskStatFilter === 'active' ? 'border-accent bg-accent/5' : 'hover:border-strong'"
            @click="toggleStatFilter('active')"
          >
            <div class="text-[11px] text-ink-muted">Loom 进行中</div>
            <div class="text-lg font-semibold font-mono num-tabular text-sky-600 dark:text-sky-400 mt-0.5">{{ taskStats.active || 0 }}</div>
          </button>
          <button
            type="button"
            class="loom-panel rounded-xl px-3.5 py-2.5 text-left transition-colors"
            :class="taskStatFilter === 'sorted' ? 'border-accent bg-accent/5' : 'hover:border-strong'"
            @click="toggleStatFilter('sorted')"
          >
            <div class="text-[11px] text-ink-muted">已整理</div>
            <div class="text-lg font-semibold font-mono num-tabular text-emerald-600 dark:text-emerald-400 mt-0.5">{{ taskStats.sorted || 0 }}</div>
          </button>
          <button
            type="button"
            class="loom-panel rounded-xl px-3.5 py-2.5 text-left transition-colors col-span-2 sm:col-span-1"
            :class="taskStatFilter === 'ignored' ? 'border-accent bg-accent/5' : 'hover:border-strong'"
            @click="toggleStatFilter('ignored')"
          >
            <div class="text-[11px] text-ink-muted">已忽略</div>
            <div class="text-lg font-semibold font-mono num-tabular text-ink-secondary mt-0.5">{{ taskStats.ignored || 0 }}</div>
          </button>
        </div>

        <!-- Task List Card -->
        <section class="loom-panel rounded-xl overflow-hidden">
          <!-- Toolbar -->
          <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/40 flex flex-wrap items-center justify-between gap-2">
            <div class="inline-flex p-0.5 rounded-lg bg-surface border border-subtle text-xs">
              <button
                type="button"
                class="h-6 px-2.5 rounded-md font-medium transition-colors"
                :class="taskKindFilter === '' ? 'bg-accent text-white' : 'text-ink-secondary hover:text-ink'"
                @click="taskKindFilter = ''"
              >
                全部
              </button>
              <button
                type="button"
                class="h-6 px-2.5 rounded-md font-medium transition-colors"
                :class="taskKindFilter === 'extract' ? 'bg-accent text-white' : 'text-ink-secondary hover:text-ink'"
                @click="taskKindFilter = 'extract'"
              >
                解压任务
              </button>
              <button
                type="button"
                class="h-6 px-2.5 rounded-md font-medium transition-colors"
                :class="taskKindFilter === 'offline' ? 'bg-accent text-white' : 'text-ink-secondary hover:text-ink'"
                @click="taskKindFilter = 'offline'"
              >
                离线任务
              </button>
            </div>

            <div class="flex items-center gap-2">
              <input
                v-model="taskQuery"
                type="text"
                placeholder="搜索任务名称或路径..."
                class="h-7 w-48 sm:w-60 px-2.5 rounded-md border border-subtle bg-surface text-xs"
              />
              <button
                type="button"
                :disabled="tasksLoading"
                class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1 disabled:opacity-50"
                @click="loadLoomTasks(true)"
              >
                <LoomIcon name="refresh" :size="13" :class="tasksLoading ? 'animate-spin' : ''" />
                <span>同步</span>
              </button>
            </div>
          </div>

          <!-- List Rows -->
          <div v-if="tasksLoading && filteredTasks.length === 0" class="p-8 text-center text-xs text-ink-muted">
            正在同步 Loom 任务列表...
          </div>
          <div v-else-if="filteredTasks.length === 0" class="p-8 text-center text-xs text-ink-muted">
            当前筛选条件下暂无任务
          </div>
          <div v-else class="divide-y divide-subtle">
            <div
              v-for="t in filteredTasks"
              :key="t.id"
              class="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3 hover:bg-subtle/35 transition-colors"
            >
              <div class="min-w-0 flex-1 space-y-1">
                <div class="flex items-center gap-2 flex-wrap">
                  <LoomIcon :name="t.kind === 'extract' ? 'folder' : 'cloud'" :size="15" class="text-accent shrink-0" />
                  <span class="text-[13px] font-semibold text-ink truncate max-w-full sm:max-w-[460px]">
                    {{ t.title || `任务 #${t.id}` }}
                  </span>
                  <span class="px-1.5 py-0.5 rounded-md bg-subtle text-ink-secondary text-[11px] font-medium">
                    {{ taskKindLabel(t) }}
                  </span>
                  <span
                    class="px-1.5 py-0.5 rounded-md text-[11px] font-medium"
                    :class="LOOM_STATUS_META[t.status]?.cls || 'bg-subtle text-ink-muted'"
                  >
                    {{ LOOM_STATUS_META[t.status]?.label || t.status }}
                  </span>
                  <span
                    v-if="t.status === 'done'"
                    class="px-1.5 py-0.5 rounded-md text-[11px] font-medium"
                    :class="SORT_STATUS_META[t.sort_status]?.cls || ''"
                  >
                    {{ SORT_STATUS_META[t.sort_status]?.label || '待整理' }}
                  </span>
                </div>
                <div class="text-[11px] text-ink-muted flex flex-wrap items-center gap-x-3 gap-y-0.5">
                  <span v-if="t.resolved_label" class="font-mono text-ink-secondary truncate max-w-[420px]" :title="t.resolved_ref">
                    输出: {{ t.resolved_label }}
                  </span>
                  <span v-if="t.detail" class="truncate max-w-[460px]">{{ t.detail }}</span>
                  <span class="font-mono num-tabular shrink-0">{{ formatTimeShort(t.updated_at || t.created_at) }}</span>
                </div>
              </div>

              <!-- Direct Row Actions -->
              <div class="flex items-center gap-1.5 shrink-0">
                <template v-if="t.status === 'done'">
                  <button
                    type="button"
                    class="h-7 px-3 rounded-lg text-xs font-semibold flex items-center gap-1 transition-colors"
                    :class="t.sort_status === 'pending' ? 'bg-accent hover:bg-accent-hover text-white' : 'border border-subtle bg-surface text-ink-secondary hover:text-ink hover:border-strong'"
                    @click="openTaskSortDrawer(t)"
                  >
                    <LoomIcon name="play" :size="12" />
                    <span>{{ t.sort_status === 'sorted' ? '再次整理' : '整理' }}</span>
                  </button>
                  <button
                    v-if="t.sort_status === 'pending'"
                    type="button"
                    :disabled="busyTaskId === t.id"
                    class="h-7 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-muted hover:text-ink hover:border-strong"
                    @click="setTaskSortStatus(t, 'ignored')"
                  >
                    忽略
                  </button>
                  <button
                    v-else
                    type="button"
                    :disabled="busyTaskId === t.id"
                    class="h-7 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-muted hover:text-ink hover:border-strong"
                    @click="setTaskSortStatus(t, 'pending')"
                  >
                    恢复待整理
                  </button>
                </template>
                <span v-else-if="t.status === 'running' || t.status === 'queued'" class="text-[11px] text-ink-muted">
                  等待 Loom 完成
                </span>
              </div>
            </div>
          </div>
        </section>
      </template>
    </template>

    <!-- ================================================================ -->
    <!-- MODE 2: MANUAL DIRECTORY BROWSER (For arbitrary 115/local dirs)   -->
    <!-- ================================================================ -->
    <template v-else>
      <section class="loom-panel rounded-xl p-3 space-y-2.5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
            <button
              type="button"
              class="h-7 px-3 rounded-md text-xs font-medium flex items-center gap-1.5 transition-colors"
              :class="backend === 'p115' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
              @click="browse('', 'p115', true)"
            >
              <LoomIcon name="cloud" :size="14" />
              <span>115 网盘</span>
            </button>
            <button
              type="button"
              class="h-7 px-3 rounded-md text-xs font-medium flex items-center gap-1.5 transition-colors"
              :class="backend === 'local' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary hover:text-ink'"
              @click="browse('', 'local', true)"
            >
              <LoomIcon name="drive" :size="14" />
              <span>本地目录</span>
            </button>
          </div>

          <div class="flex flex-wrap items-center gap-1.5 flex-1 min-w-0">
            <button
              v-for="qr in quickRoots"
              :key="qr.key"
              type="button"
              class="h-7 px-2.5 rounded-md border text-xs font-medium transition-colors truncate max-w-[200px]"
              :class="currentRef === qr.ref ? 'bg-accent/10 border-accent/40 text-accent' : 'bg-surface border-subtle text-ink-secondary hover:border-strong hover:text-ink'"
              :title="qr.ref"
              @click="browse(qr.ref, qr.backend, true)"
            >
              {{ qr.label }}
            </button>
          </div>

          <div class="flex items-center gap-1.5 shrink-0">
            <input
              v-model="filterText"
              type="text"
              placeholder="搜索当前目录..."
              class="h-7 w-36 px-2.5 rounded-md border border-subtle bg-surface text-xs"
            />
            <button
              type="button"
              :disabled="previewing || !currentRef"
              class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1 disabled:opacity-50"
              @click="runLivePreview(true)"
            >
              <LoomIcon name="refresh" :size="13" :class="previewing ? 'animate-spin' : ''" />
              <span>重新扫描</span>
            </button>
          </div>
        </div>

        <div class="flex items-center gap-1.5 text-xs overflow-x-auto loom-scroll pt-0.5">
          <button
            type="button"
            :disabled="!parentRef"
            class="h-6 px-2 rounded-md border border-subtle bg-surface text-ink-secondary hover:text-ink disabled:opacity-40 flex items-center gap-1 shrink-0"
            @click="browse(parentRef, backend, true)"
          >
            <LoomIcon name="arrow-up" :size="12" />
            <span>上一级</span>
          </button>
          <template v-for="(bc, idx) in breadcrumbs" :key="bc.ref + idx">
            <LoomIcon v-if="idx > 0" name="chevron-right" :size="13" class="text-ink-muted" />
            <button
              type="button"
              class="px-1.5 py-0.5 rounded-md truncate max-w-[200px] transition-colors"
              :class="idx === breadcrumbs.length - 1 ? 'font-semibold text-ink bg-subtle' : 'text-ink-secondary hover:text-accent hover:bg-subtle/60'"
              @click="browse(bc.ref, backend, true)"
            >
              {{ bc.name }}
            </button>
          </template>
        </div>
      </section>

      <div class="grid grid-cols-1 lg:grid-cols-[minmax(320px,43%)_minmax(0,1fr)] gap-3 items-start">
        <section class="loom-panel rounded-xl overflow-hidden flex flex-col">
          <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 flex items-center justify-between gap-2">
            <div class="text-xs font-semibold text-ink">当前目录 ({{ filteredEntries.length }})</div>
            <div class="text-[11px] text-ink-muted">点名称进入，右侧可改处理方式</div>
          </div>
          <div v-if="browseError" class="p-4 text-xs text-red-600 bg-red-500/5">{{ browseError }}</div>
          <div v-else-if="browsing" class="p-6 text-center text-xs text-ink-muted">正在读取目录...</div>
          <div v-else-if="filteredEntries.length === 0" class="p-6 text-center text-xs text-ink-muted">这个目录是空的</div>
          <div v-else class="divide-y divide-subtle max-h-[56vh] overflow-y-auto loom-scroll">
            <div v-for="entry in filteredEntries" :key="entry.stable_key" class="px-3 py-2 flex items-center justify-between gap-2 hover:bg-subtle/40">
              <button v-if="entry.kind === 'dir'" type="button" class="flex items-center gap-2 min-w-0 flex-1 text-left group" @click="browse(entry.ref, backend, true)">
                <LoomIcon name="folder" :size="16" class="text-accent" />
                <span class="text-[13px] font-medium text-ink group-hover:text-accent truncate">{{ entry.name }}</span>
              </button>
              <div v-else class="flex items-center gap-2 min-w-0 flex-1">
                <LoomIcon name="file" :size="15" class="text-ink-muted" />
                <span class="text-[13px] text-ink-secondary truncate">{{ entry.name }}</span>
              </div>
              <div class="flex items-center gap-2 shrink-0">
                <span v-if="entry.kind === 'file'" class="text-[11px] font-mono text-ink-muted num-tabular">{{ fmtBytes(entry.size) }}</span>
                <select
                  v-if="entry.kind === 'dir'"
                  :value="entry.folder_policy || ''"
                  class="h-6 px-1.5 rounded-md border text-[11px] font-medium cursor-pointer"
                  :class="POLICY_SELECT_CLS[entry.folder_policy || '']"
                  @change="setFolderPolicy(entry, $event.target.value)"
                >
                  <option v-for="opt in POLICY_OPTIONS" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
                </select>
              </div>
            </div>
          </div>
        </section>

        <section class="loom-panel rounded-xl overflow-hidden flex flex-col">
          <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 flex flex-wrap items-center justify-between gap-2">
            <div class="text-xs font-semibold text-ink">整理后预览 ({{ planOpsCount }} 项待移动)</div>
            <div v-if="previewData" class="text-[11px] text-ink-secondary truncate max-w-[260px]">
              归类目标: <span class="font-mono text-ink">{{ libraryTargetLabel }}</span>
            </div>
          </div>
          <div v-if="previewError" class="p-4 text-xs text-red-600 bg-red-500/5">{{ previewError }}</div>
          <div v-else-if="previewing && !previewData" class="p-6 text-center text-xs text-ink-muted">正在生成整理预览...</div>
          <div v-else-if="targetTree.length === 0" class="p-6 text-center text-xs text-ink-muted">当前目录暂无可整理项目</div>
          <div v-else class="divide-y divide-subtle max-h-[56vh] overflow-y-auto loom-scroll">
            <div v-for="node in targetTree" :key="node.target_dir">
              <button type="button" class="w-full px-3.5 py-2 flex items-center justify-between gap-2 hover:bg-subtle/40 text-left" @click="toggleTargetNode(node.target_dir)">
                <div class="flex items-center gap-2 min-w-0">
                  <LoomIcon :name="expandedTargets[node.target_dir] ? 'chevron-down' : 'chevron-right'" :size="14" class="text-ink-muted" />
                  <LoomIcon name="folder" :size="15" class="text-accent" />
                  <span class="text-[13px] font-semibold font-mono text-ink truncate">{{ node.target_dir }}</span>
                </div>
                <span class="px-1.5 py-0.5 rounded-full bg-subtle text-ink-secondary font-mono text-[11px] num-tabular">{{ node.count }} 项</span>
              </button>
              <div v-if="expandedTargets[node.target_dir]" class="bg-subtle/20 divide-y divide-subtle/60 border-t border-subtle/60">
                <div v-for="it in node.items" :key="it.unit_id" class="pl-9 pr-3.5 py-2 flex items-start justify-between gap-2 text-xs">
                  <div class="min-w-0 flex-1 space-y-0.5">
                    <div class="flex items-center gap-1.5 flex-wrap">
                      <span class="px-1.5 py-0.5 rounded-md text-[11px] font-medium" :class="ACTION_META[it.action]?.cls || 'bg-subtle text-ink-muted'">{{ ACTION_META[it.action]?.label || it.action }}</span>
                      <span class="font-medium text-ink truncate">{{ it.name_after || it.name_before }}</span>
                    </div>
                    <div class="text-[11px] text-ink-muted font-mono truncate">{{ it.rel_path }}</div>
                  </div>
                  <button
                    type="button"
                    class="h-6 px-2 rounded-md border text-[11px] shrink-0"
                    :class="excludedKeys[it.stable_key] ? 'border-accent text-accent bg-accent/10' : 'border-subtle text-ink-muted hover:text-ink'"
                    @click="toggleExclude(it.stable_key)"
                  >
                    {{ excludedKeys[it.stable_key] ? '已跳过' : '不整理' }}
                  </button>
                </div>
              </div>
            </div>
          </div>
        </section>
      </div>

      <!-- Sticky Bottom Execution Bar for Browse Mode -->
      <div class="fixed bottom-14 md:bottom-0 left-0 md:left-60 right-0 z-20 border-t border-subtle bg-surface/95 backdrop-blur px-4 py-2.5">
        <div class="max-w-[1600px] mx-auto flex flex-wrap items-center justify-between gap-3">
          <div class="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs flex-1 min-w-0">
            <span class="text-ink font-semibold font-mono num-tabular">待整理 {{ planOpsCount }} 项</span>
            <span v-if="executeBlockReason && planOpsCount > 0" class="text-amber-600 dark:text-amber-400">({{ executeBlockReason }})</span>
            <label v-for="d in neededDestructive" :key="d.key" class="inline-flex items-center gap-1.5 cursor-pointer text-amber-700 dark:text-amber-300">
              <input v-model="confirmDestructive[d.key]" type="checkbox" class="rounded border-strong" />
              <span>允许{{ d.label }}</span>
            </label>
            <label v-if="planOpsCount > 500" class="inline-flex items-center gap-1.5 cursor-pointer text-red-600">
              <input v-model="confirmLargeBatch" type="checkbox" class="rounded border-strong" />
              <span>确认批量 ({{ planOpsCount }} 项)</span>
            </label>
          </div>
          <button
            type="button"
            :disabled="!canExecute"
            :title="executeBlockReason"
            class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 disabled:opacity-45"
            @click="executeInPlace"
          >
            <LoomIcon name="play" :size="13" />
            <span>{{ executing ? '启动中...' : `开始整理 (${planOpsCount})` }}</span>
          </button>
        </div>
      </div>
    </template>

    <!-- ================================================================ -->
    <!-- RIGHT SLIDE-OVER SORT DRAWER (Opened from Loom Task List)         -->
    <!-- ================================================================ -->
    <div v-if="drawerOpen" class="fixed inset-0 z-40 flex justify-end bg-black/40 backdrop-blur-[1px]" @click.self="closeDrawer">
      <aside class="w-full max-w-2xl h-full bg-surface border-l border-subtle flex flex-col shadow-2xl">
        <!-- Drawer Header -->
        <div class="px-5 py-3.5 border-b border-subtle flex items-start justify-between gap-3">
          <div class="min-w-0">
            <div class="text-sm font-semibold text-ink truncate">{{ activeTask?.title || '整理预览' }}</div>
            <div class="text-[11px] text-ink-muted font-mono truncate mt-0.5">
              源目录: {{ currentRef || activeTask?.resolved_ref }}
            </div>
            <div v-if="previewData" class="text-[11px] text-ink-secondary font-mono truncate mt-0.5">
              归类到: {{ libraryTargetLabel }}
            </div>
          </div>
          <div class="flex items-center gap-1.5 shrink-0">
            <button
              v-if="activeTask"
              type="button"
              class="h-7 px-2.5 rounded-md border border-subtle text-xs text-ink-secondary hover:text-ink"
              @click="openTaskInBrowser(activeTask)"
            >
              进目录查看
            </button>
            <button
              type="button"
              :disabled="previewing"
              class="h-7 px-2.5 rounded-md border border-subtle text-xs text-ink-secondary hover:text-ink"
              @click="runLivePreview(true)"
            >
              重新扫描
            </button>
            <button type="button" class="h-7 w-7 rounded-md border border-subtle flex items-center justify-center text-ink-muted hover:text-ink" @click="closeDrawer">
              <LoomIcon name="x" :size="14" />
            </button>
          </div>
        </div>

        <!-- Drawer Body -->
        <div class="flex-1 overflow-y-auto loom-scroll p-4 space-y-3">
          <div v-if="browseError || previewError" class="p-3.5 rounded-lg bg-red-500/10 border border-red-500/25 text-xs text-red-600 space-y-1.5">
            <div class="font-semibold">读取该任务目录失败</div>
            <div>{{ browseError || previewError }}</div>
          </div>

          <div v-else-if="browsing || (previewing && !previewData)" class="py-12 text-center text-xs text-ink-muted">
            正在扫描解压目录并计算归类方案...
          </div>

          <template v-else>
            <!-- Subfolder policy overrides if subfolders exist -->
            <div v-if="dirEntries.length > 0" class="rounded-lg border border-subtle p-3 space-y-2">
              <div class="text-xs font-semibold text-ink">子文件夹处理方式（按需调整）</div>
              <div class="space-y-1.5 max-h-36 overflow-y-auto loom-scroll">
                <div v-for="d in dirEntries" :key="d.stable_key" class="flex items-center justify-between gap-2 text-xs">
                  <span class="truncate text-ink-secondary font-medium">{{ d.name }}</span>
                  <select
                    :value="d.folder_policy || ''"
                    class="h-6 px-1.5 rounded-md border text-[11px] shrink-0"
                    :class="POLICY_SELECT_CLS[d.folder_policy || '']"
                    @change="setFolderPolicy(d, $event.target.value)"
                  >
                    <option v-for="opt in POLICY_OPTIONS" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
                  </select>
                </div>
              </div>
            </div>

            <!-- Preview List -->
            <div v-if="targetTree.length === 0" class="py-10 text-center text-xs text-ink-muted">
              该目录下暂无文件
            </div>
            <div v-else class="rounded-lg border border-subtle overflow-hidden divide-y divide-subtle">
              <div v-if="planOpsCount === 0" class="p-3 bg-amber-500/5 text-xs text-amber-700 dark:text-amber-300">
                当前没有需要移动的文件。如果文件都在子文件夹里，可在上方把子文件夹改为「拆开整理」，或点右上角「进目录查看」。
              </div>
              <div v-for="node in targetTree" :key="node.target_dir">
                <button type="button" class="w-full px-3.5 py-2 flex items-center justify-between gap-2 bg-subtle/30 hover:bg-subtle/60 text-left" @click="toggleTargetNode(node.target_dir)">
                  <div class="flex items-center gap-2 min-w-0">
                    <LoomIcon :name="expandedTargets[node.target_dir] ? 'chevron-down' : 'chevron-right'" :size="14" class="text-ink-muted" />
                    <LoomIcon name="folder" :size="14" class="text-accent" />
                    <span class="text-xs font-semibold font-mono text-ink truncate">{{ node.target_dir }}</span>
                  </div>
                  <span class="text-[11px] font-mono text-ink-muted num-tabular shrink-0">{{ node.count }} 项</span>
                </button>
                <div v-if="expandedTargets[node.target_dir]" class="divide-y divide-subtle/60">
                  <div v-for="it in node.items" :key="it.unit_id" class="pl-8 pr-3.5 py-2 flex items-start justify-between gap-2 text-xs">
                    <div class="min-w-0 flex-1 space-y-0.5">
                      <div class="flex items-center gap-1.5 flex-wrap">
                        <span class="px-1.5 py-0.5 rounded text-[11px] font-medium" :class="ACTION_META[it.action]?.cls || 'bg-subtle text-ink-muted'">{{ ACTION_META[it.action]?.label || it.action }}</span>
                        <span class="font-medium text-ink truncate">{{ it.name_after || it.name_before }}</span>
                      </div>
                      <div class="text-[11px] text-ink-muted font-mono truncate">{{ it.rel_path }}</div>
                    </div>
                    <button
                      type="button"
                      class="h-6 px-2 rounded-md border text-[11px] shrink-0"
                      :class="excludedKeys[it.stable_key] ? 'border-accent text-accent bg-accent/10' : 'border-subtle text-ink-muted hover:text-ink'"
                      @click="toggleExclude(it.stable_key)"
                    >
                      {{ excludedKeys[it.stable_key] ? '已跳过' : '不整理' }}
                    </button>
                  </div>
                </div>
              </div>
            </div>
          </template>
        </div>

        <!-- Drawer Footer -->
        <div class="px-5 py-3 border-t border-subtle bg-subtle/30 space-y-2">
          <div v-if="neededDestructive.length > 0 || planOpsCount > 500" class="flex flex-wrap items-center gap-3 text-xs">
            <label v-for="d in neededDestructive" :key="d.key" class="inline-flex items-center gap-1.5 cursor-pointer text-amber-700 dark:text-amber-300">
              <input v-model="confirmDestructive[d.key]" type="checkbox" class="rounded border-strong" />
              <span>允许{{ d.label }}</span>
            </label>
            <label v-if="planOpsCount > 500" class="inline-flex items-center gap-1.5 cursor-pointer text-red-600">
              <input v-model="confirmLargeBatch" type="checkbox" class="rounded border-strong" />
              <span>确认批量整理 ({{ planOpsCount }} 项)</span>
            </label>
          </div>
          <div class="flex items-center justify-between gap-2">
            <div class="text-xs text-ink-muted">
              <span v-if="executeBlockReason">{{ executeBlockReason }}</span>
              <span v-else class="text-ink font-medium">就绪，将执行 {{ planOpsCount }} 项整理</span>
            </div>
            <div class="flex items-center gap-2">
              <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary" @click="closeDrawer">取消</button>
              <button
                type="button"
                :disabled="!canExecute"
                class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 disabled:opacity-45"
                @click="executeInPlace"
              >
                <LoomIcon name="play" :size="13" />
                <span>{{ executing ? '启动中...' : `开始整理 (${planOpsCount})` }}</span>
              </button>
            </div>
          </div>
        </div>
      </aside>
    </div>
  </div>
</template>
