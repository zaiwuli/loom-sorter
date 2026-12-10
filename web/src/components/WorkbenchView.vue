<script setup>
import { ref, computed, onMounted } from 'vue'
import { api, fmtBytes } from '../api'
import LoomIcon from './LoomIcon.vue'

const props = defineProps({
  overview: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['toast', 'refresh-overview', 'open-records', 'open-config'])

// Homepage is ALWAYS Loom Task List ('tasks'); button switches to CD2 115 File Browser ('files')
const viewMode = ref('tasks') // 'tasks' | 'files'

// === LOOM TASK LIST ===
const tasksLoading = ref(false)
const tasksData = ref({ available: false, error: '', p115_connected: false, cd2_connected: false, stats: {}, items: [] })
const statFilter = ref('') // '' | pending_sort | active | sorted | ignored
const kindFilter = ref('') // '' | extract | offline
const taskQuery = ref('')
const busyTaskId = ref(null)
const resolvingTaskId = ref(null)

// === 4-STAGE ORGANIZE FLOW (Select -> Preview -> Fine-tune -> Execute) ===
const stage = ref('select') // 'select' | 'preview'
const backend = ref('cd2') // 'cd2' (primary) | 'p115' (fallback when CD2 not configured)
const currentRef = ref('')
const currentName = ref('')
const parentRef = ref('')
const breadcrumbs = ref([])
const quickRoots = ref([])
const entries = ref([])
const selectedDirEntry = ref(null) // optional highlighted folder in current listing
const browsing = ref(false)
const browseError = ref('')
const filterText = ref('')
const activeTask = ref(null)

// Preview & Inline Fine-Tuning State (all tweaks recompute in-memory with 0 cloud API calls!)
const previewing = ref(false)
const previewData = ref(null)
const previewError = ref('')
const previewFilter = ref('all') // all | move | trash | skip | conflict
const previewQuery = ref('')
const expandedGroups = ref({})

// Fine-tune overrides keyed by stable_key
const excludedMap = ref({}) // { [stable_key]: true }
const customTargetMap = ref({}) // { [stable_key]: '新目标文件夹' }
const customNameMap = ref({}) // { [stable_key]: '新文件名.mp4' }

// Inline editing UI state
const editingTargetKey = ref('')
const editingTargetVal = ref('')
const editingNameKey = ref('')
const editingNameVal = ref('')

// Single plain confirmation checkbox + execute state
const userConfirmed = ref(false)
const executing = ref(false)

const LOOM_STATUS = {
  queued: { label: '排队中', cls: 'bg-subtle text-ink-secondary' },
  running: { label: '进行中', cls: 'bg-sky-500/10 text-sky-600 dark:text-sky-400' },
  paused: { label: '已暂停', cls: 'bg-amber-500/10 text-amber-600 dark:text-amber-400' },
  done: { label: '已完成', cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' },
  failed: { label: '失败', cls: 'bg-red-500/10 text-red-600' },
  canceled: { label: '已取消', cls: 'bg-subtle text-ink-muted' }
}

const SORT_STATUS = {
  pending: { label: '待整理', cls: 'bg-accent/10 text-accent' },
  sorted: { label: '已整理', cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' },
  ignored: { label: '已忽略', cls: 'bg-subtle text-ink-muted' }
}

const POLICY_OPTIONS = [
  { value: '', label: '自动' },
  { value: 'KEEP_WHOLE', label: '整包移动' },
  { value: 'UNPACK', label: '拆开整理' },
  { value: 'STAGING', label: '先不动' }
]

const ACTION_META = {
  move: { label: '移动', cls: 'bg-accent/10 text-accent' },
  rename: { label: '改名', cls: 'bg-sky-500/10 text-sky-600 dark:text-sky-400' },
  move_rename: { label: '移动并改名', cls: 'bg-accent/10 text-accent' },
  group_series: { label: '按系列归类', cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' },
  trash: { label: '移入回收站', cls: 'bg-red-500/10 text-red-600 dark:text-red-400' },
  quarantine: { label: '待核对区', cls: 'bg-amber-500/10 text-amber-600 dark:text-amber-400' },
  rmdir_empty: { label: '清理空目录', cls: 'bg-slate-500/10 text-ink-muted' },
  skip: { label: '保持不动', cls: 'bg-subtle text-ink-muted' }
}

// Only show cloud tasks (user removed local sorting)
const taskStats = computed(() => tasksData.value?.stats || { total: 0, pending_sort: 0, active: 0, sorted: 0, ignored: 0 })

const filteredTasks = computed(() => {
  const q = taskQuery.value.trim().toLowerCase()
  return (tasksData.value?.items || []).filter((t) => {
    if (t.resolved_backend === 'local') return false
    if (kindFilter.value === 'extract' && t.kind !== 'extract') return false
    if (kindFilter.value === 'offline' && t.kind === 'extract') return false
    if (statFilter.value === 'pending_sort' && !(t.status === 'done' && t.sort_status === 'pending')) return false
    if (statFilter.value === 'active' && !['running', 'queued', 'paused'].includes(t.status)) return false
    if (statFilter.value === 'sorted' && t.sort_status !== 'sorted') return false
    if (statFilter.value === 'ignored' && t.sort_status !== 'ignored') return false
    if (q) {
      const hay = `${t.title || ''} ${t.detail || ''} ${t.cd2_path || ''}`.toLowerCase()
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

// Target directory to preview: either the folder user checked, or the currently opened folder
const scanTargetRef = computed(() => selectedDirEntry.value?.ref || currentRef.value)
const scanTargetLabel = computed(() => {
  if (selectedDirEntry.value) {
    return `${currentName.value} / ${selectedDirEntry.value.name}`
  }
  return currentRef.value || currentName.value || '未选择'
})

const planStats = computed(() => previewData.value?.plan?.stats || {})
const planOpsCount = computed(() => (previewData.value?.plan?.operations || []).length)
const suggestedTargets = computed(() => previewData.value?.suggested_targets || [])

const rawTargetTree = computed(() => previewData.value?.target_tree || [])

// Flatten preview stats for beginner filter pills
const previewCounts = computed(() => {
  let all = 0
  let move = 0
  let trash = 0
  let skip = 0
  for (const g of rawTargetTree.value) {
    for (const it of g.items || []) {
      all++
      if (it.action === 'trash' || it.action === 'quarantine') trash++
      else if (it.action === 'skip') skip++
      else move++
    }
  }
  return { all, move, trash, skip, conflict: planStats.value.blocking_conflicts || 0 }
})

const filteredTargetTree = computed(() => {
  const q = previewQuery.value.trim().toLowerCase()
  const f = previewFilter.value
  return rawTargetTree.value
    .map((node) => {
      const items = (node.items || []).filter((it) => {
        if (f === 'move' && !['move', 'rename', 'move_rename', 'group_series', 'rmdir_empty'].includes(it.action)) return false
        if (f === 'trash' && !['trash', 'quarantine'].includes(it.action)) return false
        if (f === 'skip' && it.action !== 'skip') return false
        if (q) {
          const hay = `${it.name_before} ${it.name_after} ${it.rel_path} ${node.target_dir}`.toLowerCase()
          if (!hay.includes(q)) return false
        }
        return true
      })
      return { ...node, items, filteredCount: items.length }
    })
    .filter((node) => node.filteredCount > 0)
})

const hasTweakCount = computed(() => {
  const ex = Object.values(excludedMap.value).filter(Boolean).length
  const tg = Object.values(customTargetMap.value).filter(Boolean).length
  const nm = Object.values(customNameMap.value).filter(Boolean).length
  return ex + tg + nm
})

const needsSimpleConfirm = computed(() => {
  const st = planStats.value
  return (st.trash_count || 0) > 0 || (st.quarantine_count || 0) > 0 || (st.merge_count || 0) > 0 || (st.rmdir_empty_count || 0) > 0 || planOpsCount.value > 500
})

const executeBlockReason = computed(() => {
  if (executing.value) return '正在启动...'
  if (previewing.value) return '正在更新预览...'
  if (!previewData.value) return '尚未生成预览'
  if (planOpsCount.value === 0) return '当前没有勾选需要整理的文件'
  if ((planStats.value.blocking_conflicts || 0) > 0) return `有 ${planStats.value.blocking_conflicts} 个文件存在同名冲突，请取消勾选或改名`
  if (needsSimpleConfirm.value && !userConfirmed.value) return '请先勾选左侧确认框'
  return ''
})

const canExecute = computed(() => executeBlockReason.value === '')

function fmtShort(ts) {
  if (!ts) return '--'
  return new Date(ts * 1000).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

function toggleStat(val) {
  statFilter.value = statFilter.value === val ? '' : val
}

function buildOverridesPayload() {
  const list = []
  for (const [k, v] of Object.entries(excludedMap.value)) {
    if (v) list.push({ stable_key: k, field: 'exclude', value: 'true' })
  }
  for (const [k, v] of Object.entries(customTargetMap.value)) {
    if (v && v.trim()) list.push({ stable_key: k, field: 'target', value: v.trim() })
  }
  for (const [k, v] of Object.entries(customNameMap.value)) {
    if (v && v.trim()) list.push({ stable_key: k, field: 'name', value: v.trim() })
  }
  return list
}

function resetTweaks() {
  excludedMap.value = {}
  customTargetMap.value = {}
  customNameMap.value = {}
  editingTargetKey.value = ''
  editingNameKey.value = ''
  userConfirmed.value = false
}

async function loadTasks(syncFirst = false) {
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

async function setTaskStatus(task, nextStatus) {
  busyTaskId.value = task.id
  try {
    await api(`/api/v1/loom-tasks/${task.id}/status`, {
      method: 'POST',
      body: { sort_status: nextStatus }
    })
    await loadTasks(false)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    busyTaskId.value = null
  }
}

// Switch between Homepage (Loom Tasks) and CD2 115 File Browser
async function toggleFileBrowser() {
  if (viewMode.value === 'files') {
    viewMode.value = 'tasks'
    return
  }
  viewMode.value = 'files'
  activeTask.value = null
  const preferred = props.overview?.cd2_connected ? 'cd2' : props.overview?.p115_connected ? 'p115' : 'cd2'
  await browseOnly('', preferred, false)
}

// Single-level browse ONLY. NEVER calls /workbench/preview!
async function browseOnly(targetRef = '', targetBackend = backend.value, forceCloudRefresh = false) {
  backend.value = targetBackend
  stage.value = 'select'
  selectedDirEntry.value = null
  browsing.value = true
  browseError.value = ''
  try {
    const qs = new URLSearchParams({ backend: targetBackend })
    if (targetRef) qs.set('ref', targetRef)
    if (forceCloudRefresh) qs.set('refresh', '1')
    const res = await api(`/api/v1/browse?${qs.toString()}`)
    currentRef.value = res.current_ref || ''
    currentName.value = res.current_name || ''
    parentRef.value = res.parent_ref || ''
    breadcrumbs.value = res.breadcrumbs || []
    quickRoots.value = res.quick_roots || []
    entries.value = res.entries || []
    previewData.value = null
    previewError.value = ''
    resetTweaks()
  } catch (e) {
    browseError.value = e.message
    entries.value = []
  } finally {
    browsing.value = false
  }
}

function toggleSelectDir(entry) {
  if (selectedDirEntry.value?.ref === entry.ref) {
    selectedDirEntry.value = null
  } else {
    selectedDirEntry.value = entry
  }
}

// Explicitly called ONLY when clicking "下一步：生成整理预览" (or fine-tuning from memory cache)
async function generatePreview(rescan = false) {
  const root = scanTargetRef.value
  if (!root) return
  stage.value = 'preview'
  previewing.value = true
  previewError.value = ''
  try {
    const res = await api('/api/v1/workbench/preview', {
      method: 'POST',
      body: {
        backend: backend.value,
        root_ref: root,
        rescan,
        overrides: buildOverridesPayload()
      }
    })
    previewData.value = res
    // Preserve expanded state or expand first 6 groups
    const nextExp = { ...expandedGroups.value }
    for (const [idx, node] of (res.target_tree || []).entries()) {
      if (nextExp[node.target_dir] === undefined) {
        nextExp[node.target_dir] = idx < 6
      }
    }
    expandedGroups.value = nextExp
  } catch (e) {
    previewError.value = e.message
  } finally {
    previewing.value = false
  }
}

// Open a Loom task directly via CD2 (or borrowed 115 if CD2 not set up yet)
async function openTaskToSort(task, autoPreview = false) {
  resolvingTaskId.value = task.id
  try {
    const resolved = await api(`/api/v1/loom-tasks/${task.id}/resolve-cd2`, { method: 'POST' })
    activeTask.value = task
    viewMode.value = 'files'
    const targetBE = resolved.backend === 'cd2' ? 'cd2' : 'p115'
    const targetRef = resolved.ref || task.resolved_ref || ''
    if (!targetRef) {
      emit('toast', '未能自动定位该任务文件夹，请在目录中手动选择', 'error')
      await browseOnly('', targetBE, false)
      return
    }
    if (resolved.hint) emit('toast', resolved.hint)
    await browseOnly(targetRef, targetBE, false)
    if (autoPreview && resolved.exact && !browseError.value) {
      await generatePreview(false)
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    resolvingTaskId.value = null
  }
}

// Inline Fine-tuning helpers (0 cloud requests!)
function toggleItemChecked(it) {
  const currentlyExcluded = !!excludedMap.value[it.stable_key]
  excludedMap.value = { ...excludedMap.value, [it.stable_key]: !currentlyExcluded }
  generatePreview(false)
}

function startEditTarget(it, curDir) {
  editingNameKey.value = ''
  editingTargetKey.value = it.stable_key
  editingTargetVal.value = customTargetMap.value[it.stable_key] || (curDir.startsWith('[') || curDir.startsWith('.') ? '' : curDir)
}

function saveEditTarget(stableKey, value) {
  const clean = String(value || '').trim().replace(/^\/+|\/+$/g, '')
  editingTargetKey.value = ''
  if (!clean) {
    const copy = { ...customTargetMap.value }
    delete copy[stableKey]
    customTargetMap.value = copy
  } else {
    customTargetMap.value = { ...customTargetMap.value, [stableKey]: clean }
    if (excludedMap.value[stableKey]) {
      const ex = { ...excludedMap.value }
      delete ex[stableKey]
      excludedMap.value = ex
    }
  }
  generatePreview(false)
}

function startEditName(it) {
  editingTargetKey.value = ''
  editingNameKey.value = it.stable_key
  editingNameVal.value = customNameMap.value[it.stable_key] || it.name_after || it.name_before
}

function saveEditName(stableKey) {
  const clean = String(editingNameVal.value || '').trim()
  editingNameKey.value = ''
  if (!clean) {
    const copy = { ...customNameMap.value }
    delete copy[stableKey]
    customNameMap.value = copy
  } else {
    customNameMap.value = { ...customNameMap.value, [stableKey]: clean }
  }
  generatePreview(false)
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
    await generatePreview(false)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function clearAllTweaks() {
  resetTweaks()
  generatePreview(false)
}

function toggleGroup(dir) {
  expandedGroups.value = { ...expandedGroups.value, [dir]: !expandedGroups.value[dir] }
}

async function executeNow() {
  if (!previewData.value?.plan) return
  executing.value = true
  try {
    const st = planStats.value
    const confirmed = []
    if (st.trash_count > 0) confirmed.push('trash')
    if (st.quarantine_count > 0) confirmed.push('quarantine')
    if (st.merge_count > 0) confirmed.push('merge_into')
    if (st.rmdir_empty_count > 0) confirmed.push('rmdir_empty')

    const res = await api('/api/v1/workbench/execute', {
      method: 'POST',
      body: {
        backend: backend.value,
        root_ref: scanTargetRef.value,
        library_root: previewData.value.library_root,
        content_hash: previewData.value.plan.content_hash,
        confirm_destructive: confirmed,
        confirm_large_batch: planOpsCount.value > 500,
        overrides: buildOverridesPayload(),
        loom_task_id: activeTask.value?.id || 0
      }
    })
    emit('toast', `已开始整理 ${res.plan?.operations?.length || planOpsCount.value} 个项目，完成后可随时在「记录与撤销」一键还原`)
    resetTweaks()
    previewData.value = null
    stage.value = 'select'
    if (activeTask.value) {
      activeTask.value = null
      viewMode.value = 'tasks'
    }
    emit('refresh-overview')
    await loadTasks(false)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    executing.value = false
  }
}

function onSSEEvent(evName) {
  if (evName === 'loom.bridge' || evName === 'run.finished') {
    loadTasks(false)
  }
}

defineExpose({ onSSEEvent, loadTasks })

onMounted(async () => {
  await loadTasks(false)
  try {
    const params = new URLSearchParams(window.location.search)
    const jumpTaskId = Number(params.get('sort_task') || '0')
    if (jumpTaskId > 0) {
      const found = (tasksData.value?.items || []).find((t) => Number(t.id) === jumpTaskId)
      if (found) {
        window.history.replaceState({}, '', window.location.pathname)
        await openTaskToSort(found, false)
      }
    }
  } catch {}
})
</script>

<template>
  <div class="space-y-4">
    <!-- Top Bar: Clear Homepage Header + Single Prominent Switch Button -->
    <section class="loom-panel rounded-xl px-4 py-3 flex flex-wrap items-center justify-between gap-3">
      <div class="min-w-0">
        <div class="text-sm font-semibold text-ink">
          {{ viewMode === 'tasks' ? 'Loom 任务列表' : '115 网盘文件浏览与整理' }}
        </div>
        <div class="text-xs text-ink-muted mt-0.5">
          <template v-if="viewMode === 'tasks'">
            自动同步 Loom 的离线与解压任务，点任意已完成任务即可手动整理
          </template>
          <template v-else>
            {{ backend === 'cd2' ? '正通过 CD2 缓存浏览 115（不扫描、防风控），确认后直接云端整理' : '正借用 Loom 的 115 连接浏览（建议接入 CD2 更稳）' }}
          </template>
        </div>
      </div>

      <button
        type="button"
        class="h-9 px-4 rounded-xl text-xs font-semibold flex items-center gap-2 transition-colors cursor-pointer shrink-0"
        :class="viewMode === 'tasks' ? 'bg-accent hover:bg-accent-hover text-white' : 'border border-strong bg-surface text-ink hover:bg-subtle'"
        @click="toggleFileBrowser"
      >
        <LoomIcon :name="viewMode === 'tasks' ? 'folder' : 'arrow-left'" :size="14" />
        <span>{{ viewMode === 'tasks' ? '浏览 115 文件 (CD2)' : '返回 Loom 任务列表' }}</span>
      </button>
    </section>

    <!-- ================================================================ -->
    <!-- VIEW 1 (DEFAULT HOMEPAGE): LOOM TASK LIST                        -->
    <!-- ================================================================ -->
    <template v-if="viewMode === 'tasks'">
      <!-- Not connected to Loom DB -->
      <section v-if="!tasksLoading && !tasksData.available" class="loom-panel rounded-xl p-8 text-center space-y-3">
        <div class="w-12 h-12 rounded-2xl bg-accent/10 text-accent mx-auto flex items-center justify-center">
          <LoomIcon name="link" :size="22" />
        </div>
        <div class="space-y-1 max-w-md mx-auto">
          <div class="text-sm font-semibold text-ink">还没有检测到 Loom 的任务数据</div>
          <div class="text-xs text-ink-secondary leading-relaxed">
            把 Loom 的数据目录共享挂载进来后，Loom 的 115 登录信息、目录和离线/解压任务会自动借用过来，完全不用重新填写。
          </div>
        </div>
        <div class="flex flex-wrap items-center justify-center gap-2.5 pt-2">
          <button
            type="button"
            class="h-9 px-4 rounded-xl bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 cursor-pointer"
            @click="emit('open-config', 'p115_conn')"
          >
            <LoomIcon name="link" :size="14" />
            <span>输入 Loom 地址一键配对</span>
          </button>
          <button
            type="button"
            class="h-9 px-4 rounded-xl border border-strong bg-surface hover:bg-subtle text-xs font-semibold text-ink flex items-center gap-1.5 cursor-pointer"
            @click="toggleFileBrowser"
          >
            <LoomIcon name="folder" :size="14" />
            <span>通过 CD2 浏览 115 文件</span>
          </button>
          <button
            type="button"
            class="h-9 px-3.5 rounded-xl border border-subtle bg-surface hover:border-strong text-xs text-ink-secondary hover:text-ink cursor-pointer"
            @click="loadTasks(true)"
          >
            重新检测
          </button>
        </div>
      </section>

      <!-- Loom Connected -->
      <template v-else>
        <!-- Clickable Stat Cards -->
        <div class="grid grid-cols-2 sm:grid-cols-5 gap-2">
          <button
            v-for="st in [
              { key: '', label: '全部任务', val: taskStats.total || 0, cls: 'text-ink' },
              { key: 'pending_sort', label: '待整理', val: taskStats.pending_sort || 0, cls: 'text-accent' },
              { key: 'active', label: '进行中', val: taskStats.active || 0, cls: 'text-sky-600 dark:text-sky-400' },
              { key: 'sorted', label: '已整理', val: taskStats.sorted || 0, cls: 'text-emerald-600 dark:text-emerald-400' },
              { key: 'ignored', label: '已忽略', val: taskStats.ignored || 0, cls: 'text-ink-secondary' }
            ]"
            :key="st.key"
            type="button"
            class="loom-panel rounded-xl px-3.5 py-2.5 text-left transition-colors cursor-pointer"
            :class="statFilter === st.key ? 'border-accent bg-accent/5' : 'hover:border-strong'"
            @click="toggleStat(st.key)"
          >
            <div class="text-[11px] text-ink-muted">{{ st.label }}</div>
            <div class="text-lg font-semibold font-mono num-tabular mt-0.5" :class="st.cls">{{ st.val }}</div>
          </button>
        </div>

        <!-- Task Table -->
        <section class="loom-panel rounded-xl overflow-hidden">
          <div class="px-4 py-2.5 border-b border-subtle bg-subtle/35 flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2 flex-wrap">
              <div class="inline-flex p-0.5 rounded-lg bg-surface border border-subtle text-xs">
                <button
                  v-for="k in [{ k: '', l: '全部' }, { k: 'extract', l: '解压任务' }, { k: 'offline', l: '离线任务' }]"
                  :key="k.k"
                  type="button"
                  class="h-6 px-2.5 rounded-md font-medium cursor-pointer"
                  :class="kindFilter === k.k ? 'bg-accent text-white' : 'text-ink-secondary hover:text-ink'"
                  @click="kindFilter = k.k"
                >
                  {{ k.l }}
                </button>
              </div>
              <span v-if="tasksData.cd2_connected" class="px-2 py-0.5 rounded-full bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 text-[11px] font-medium">
                已联动 CD2 · 点任务自动定位并云端整理
              </span>
            </div>

            <div class="flex items-center gap-2">
              <input
                v-model="taskQuery"
                type="text"
                placeholder="搜索任务..."
                class="h-7 w-44 sm:w-56 px-2.5 rounded-md border border-subtle bg-surface text-xs"
              />
              <button
                type="button"
                :disabled="tasksLoading"
                class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink flex items-center gap-1 cursor-pointer"
                @click="loadTasks(true)"
              >
                <LoomIcon name="refresh" :size="13" :class="tasksLoading ? 'animate-spin' : ''" />
                <span>刷新</span>
              </button>
            </div>
          </div>

          <div v-if="tasksLoading && filteredTasks.length === 0" class="py-14 text-center text-xs text-ink-muted">正在同步 Loom 任务...</div>
          <div v-else-if="filteredTasks.length === 0" class="py-14 text-center text-xs text-ink-muted">暂无符合条件的云端任务</div>
          <div v-else class="divide-y divide-subtle">
            <div
              v-for="t in filteredTasks"
              :key="t.id"
              class="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3 hover:bg-subtle/35 transition-colors"
            >
              <div class="min-w-0 flex-1 space-y-1">
                <div class="flex items-center gap-2 flex-wrap">
                  <LoomIcon :name="t.kind === 'extract' ? 'folder' : 'cloud'" :size="15" class="text-accent" />
                  <span class="text-[13px] font-semibold text-ink truncate max-w-[440px]">{{ t.title || `任务 #${t.id}` }}</span>
                  <span class="px-1.5 py-0.5 rounded-md text-[11px] font-medium" :class="LOOM_STATUS[t.status]?.cls || 'bg-subtle text-ink-muted'">
                    {{ LOOM_STATUS[t.status]?.label || t.status }}
                  </span>
                  <span v-if="t.status === 'done'" class="px-1.5 py-0.5 rounded-md text-[11px] font-medium" :class="SORT_STATUS[t.sort_status]?.cls || ''">
                    {{ SORT_STATUS[t.sort_status]?.label || '待整理' }}
                  </span>
                </div>
                <div class="text-[11px] text-ink-muted flex flex-wrap items-center gap-x-3 gap-y-0.5">
                  <span v-if="t.cd2_path" class="font-mono text-emerald-700 dark:text-emerald-400 truncate max-w-[400px]">
                    位置: {{ t.cd2_path }}
                  </span>
                  <span v-else-if="t.resolved_label" class="text-ink-secondary truncate max-w-[400px]">
                    位置: {{ t.resolved_label }}
                  </span>
                  <span class="font-mono num-tabular shrink-0">{{ fmtShort(t.updated_at || t.created_at) }}</span>
                </div>
              </div>

              <div class="flex items-center gap-1.5 shrink-0">
                <template v-if="t.status === 'done'">
                  <button
                    type="button"
                    :disabled="resolvingTaskId === t.id"
                    class="h-7 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink cursor-pointer"
                    @click="openTaskToSort(t, false)"
                  >
                    打开目录
                  </button>
                  <button
                    type="button"
                    :disabled="resolvingTaskId === t.id"
                    class="h-7 px-3 rounded-lg text-xs font-semibold flex items-center gap-1 cursor-pointer"
                    :class="t.sort_status === 'pending' ? 'bg-accent hover:bg-accent-hover text-white' : 'border border-subtle bg-surface text-ink-secondary hover:text-ink'"
                    @click="openTaskToSort(t, true)"
                  >
                    <LoomIcon name="eye" :size="12" />
                    <span>{{ resolvingTaskId === t.id ? '定位中...' : '去整理' }}</span>
                  </button>
                  <button
                    v-if="t.sort_status === 'pending'"
                    type="button"
                    :disabled="busyTaskId === t.id"
                    class="h-7 px-2 rounded-lg border border-subtle text-xs text-ink-muted hover:text-ink cursor-pointer"
                    @click="setTaskStatus(t, 'ignored')"
                  >
                    忽略
                  </button>
                  <button
                    v-else
                    type="button"
                    :disabled="busyTaskId === t.id"
                    class="h-7 px-2 rounded-lg border border-subtle text-xs text-ink-muted hover:text-ink cursor-pointer"
                    @click="setTaskStatus(t, 'pending')"
                  >
                    恢复
                  </button>
                </template>
                <span v-else class="text-[11px] text-ink-muted">等待完成</span>
              </div>
            </div>
          </div>
        </section>
      </template>
    </template>

    <!-- ================================================================ -->
    <!-- VIEW 2: CD2 115 FILE BROWSER -> PREVIEW -> FINE-TUNE -> EXECUTE  -->
    <!-- ================================================================ -->
    <section v-else class="loom-panel rounded-xl overflow-hidden flex flex-col">
      <!-- Clean 4-Step Progress Bar -->
      <div class="px-4 py-3 border-b border-subtle bg-subtle/30 flex flex-wrap items-center justify-between gap-3">
        <div class="flex items-center gap-1.5 text-xs flex-wrap">
          <button
            type="button"
            class="px-2.5 py-1 rounded-full font-semibold transition-colors cursor-pointer"
            :class="stage === 'select' ? 'bg-accent text-white' : 'bg-surface border border-subtle text-ink-secondary hover:text-ink'"
            @click="stage = 'select'"
          >
            1. 选择目录
          </button>
          <LoomIcon name="chevron-right" :size="12" class="text-ink-muted" />
          <span
            class="px-2.5 py-1 rounded-full font-semibold"
            :class="stage === 'preview' ? 'bg-accent text-white' : 'bg-surface border border-subtle text-ink-muted'"
          >
            2. 预览与微调
          </span>
          <LoomIcon name="chevron-right" :size="12" class="text-ink-muted" />
          <span class="px-2.5 py-1 rounded-full font-medium bg-surface border border-subtle text-ink-muted">
            3. 确认执行
          </span>
          <span v-if="activeTask" class="ml-1 px-2 py-0.5 rounded-md bg-accent/10 text-accent text-[11px] truncate max-w-[220px]">
            任务: {{ activeTask.title }}
          </span>
        </div>

        <!-- Subtle source switcher (CD2 primary, 115 fallback only when needed) -->
        <div v-if="stage === 'select'" class="inline-flex p-0.5 rounded-lg bg-surface border border-subtle text-xs">
          <button
            type="button"
            class="h-7 px-3 rounded-md font-medium flex items-center gap-1.5 cursor-pointer"
            :class="backend === 'cd2' ? 'bg-accent text-white' : 'text-ink-secondary hover:text-ink'"
            @click="browseOnly('', 'cd2', false)"
          >
            <LoomIcon name="server" :size="13" />
            <span>CD2 浏览 (推荐)</span>
          </button>
          <button
            type="button"
            class="h-7 px-3 rounded-md font-medium flex items-center gap-1.5 cursor-pointer"
            :class="backend === 'p115' ? 'bg-accent text-white' : 'text-ink-secondary hover:text-ink'"
            @click="browseOnly('', 'p115', false)"
          >
            <LoomIcon name="cloud" :size="13" />
            <span>115 直连</span>
          </button>
        </div>

        <div v-else class="flex items-center gap-2">
          <button
            type="button"
            class="h-7 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink flex items-center gap-1 cursor-pointer"
            @click="stage = 'select'"
          >
            <LoomIcon name="arrow-left" :size="12" />
            <span>重选目录</span>
          </button>
          <button
            type="button"
            :disabled="previewing"
            class="h-7 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink flex items-center gap-1 cursor-pointer disabled:opacity-50"
            @click="generatePreview(true)"
          >
            <LoomIcon name="refresh" :size="12" :class="previewing ? 'animate-spin' : ''" />
            <span>重新扫描</span>
          </button>
        </div>
      </div>

      <!-- ============================================================ -->
      <!-- STAGE 1: SELECT DIRECTORY (ZERO AUTO-PREVIEW)                -->
      <!-- ============================================================ -->
      <template v-if="stage === 'select'">
        <div class="px-4 py-2.5 border-b border-subtle bg-surface space-y-2">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5">
              <button
                v-for="qr in quickRoots"
                :key="qr.key"
                type="button"
                class="h-6 px-2.5 rounded-md border text-[11px] font-medium transition-colors truncate max-w-[180px] cursor-pointer"
                :class="currentRef === qr.ref ? 'bg-accent/10 border-accent/40 text-accent' : 'bg-surface border-subtle text-ink-secondary hover:border-strong hover:text-ink'"
                @click="browseOnly(qr.ref, qr.backend, false)"
              >
                {{ qr.label }}
              </button>
            </div>
            <div class="flex items-center gap-1.5">
              <input
                v-model="filterText"
                type="text"
                placeholder="搜索当前文件夹..."
                class="h-7 w-40 px-2.5 rounded-md border border-subtle bg-surface text-xs"
              />
              <button
                type="button"
                :disabled="browsing"
                class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink flex items-center gap-1 cursor-pointer"
                @click="browseOnly(currentRef, backend, backend === 'cd2')"
              >
                <LoomIcon name="refresh" :size="12" :class="browsing ? 'animate-spin' : ''" />
                <span>刷新本层</span>
              </button>
            </div>
          </div>

          <!-- Breadcrumbs -->
          <div class="flex items-center gap-1.5 text-xs overflow-x-auto loom-scroll">
            <button
              type="button"
              :disabled="!parentRef"
              class="h-6 px-2 rounded-md border border-subtle bg-surface text-ink-secondary hover:text-ink disabled:opacity-40 flex items-center gap-1 shrink-0 cursor-pointer"
              @click="browseOnly(parentRef, backend, false)"
            >
              <LoomIcon name="arrow-up" :size="12" />
              <span>上一级</span>
            </button>
            <template v-for="(bc, idx) in breadcrumbs" :key="bc.ref + idx">
              <LoomIcon v-if="idx > 0" name="chevron-right" :size="12" class="text-ink-muted" />
              <button
                type="button"
                class="px-1.5 py-0.5 rounded-md truncate max-w-[200px] cursor-pointer"
                :class="idx === breadcrumbs.length - 1 ? 'font-semibold text-ink bg-subtle' : 'text-ink-secondary hover:text-accent'"
                @click="browseOnly(bc.ref, backend, false)"
              >
                {{ bc.name }}
              </button>
            </template>
          </div>
        </div>

        <!-- File / Folder List (Clean Finder/115 style: click name to open, click checkbox to select) -->
        <div class="min-h-[320px] max-h-[52vh] overflow-y-auto loom-scroll">
          <div v-if="browseError" class="m-6 p-5 rounded-xl border border-subtle bg-subtle/25 text-center space-y-2.5 text-xs">
            <div class="text-sm font-semibold text-ink">
              {{ backend === 'cd2' ? '还没有连接 CloudDrive2 (CD2)' : '还没有连接到 115 网盘' }}
            </div>
            <div class="text-ink-secondary max-w-md mx-auto">
              {{ backend === 'cd2' ? '只需填一下 CD2 地址和账号，就能通过本地缓存安全浏览 115 并直接云端整理。' : browseError }}
            </div>
            <div class="pt-1">
              <button
                type="button"
                class="h-9 px-4 rounded-xl bg-accent hover:bg-accent-hover text-white font-semibold cursor-pointer"
                @click="emit('open-config', backend === 'cd2' ? 'cd2_conn' : 'p115_conn')"
              >
                {{ backend === 'cd2' ? '去连接 CloudDrive2' : '去查看 115 连接' }}
              </button>
            </div>
          </div>

          <div v-else-if="browsing" class="py-16 text-center text-xs text-ink-muted">
            正在打开目录（仅读本层缓存，不会触发扫描）...
          </div>

          <div v-else-if="filteredEntries.length === 0" class="py-16 text-center text-xs text-ink-muted">
            这个文件夹是空的
          </div>

          <div v-else class="divide-y divide-subtle">
            <div
              v-for="entry in filteredEntries"
              :key="entry.stable_key"
              class="px-4 py-2.5 flex items-center justify-between gap-3 transition-colors"
              :class="selectedDirEntry?.ref === entry.ref ? 'bg-accent/5' : 'hover:bg-subtle/40'"
            >
              <div class="flex items-center gap-3 min-w-0 flex-1">
                <!-- Select checkbox for folders -->
                <input
                  v-if="entry.kind === 'dir'"
                  type="checkbox"
                  :checked="selectedDirEntry?.ref === entry.ref"
                  :aria-label="`选中 ${entry.name}`"
                  class="h-4 w-4 rounded cursor-pointer shrink-0"
                  @change="toggleSelectDir(entry)"
                />
                <span v-else class="w-4 shrink-0" />

                <button
                  v-if="entry.kind === 'dir'"
                  type="button"
                  class="flex items-center gap-2 min-w-0 flex-1 text-left group cursor-pointer"
                  @click="browseOnly(entry.ref, backend, false)"
                >
                  <LoomIcon name="folder" :size="17" class="text-accent" />
                  <span class="text-[13px] font-medium text-ink group-hover:text-accent truncate">{{ entry.name }}</span>
                  <span v-if="entry.locked" class="px-1.5 py-0.5 rounded bg-sky-500/10 text-sky-600 text-[10px]">Loom 处理中</span>
                </button>
                <div v-else class="flex items-center gap-2 min-w-0 flex-1">
                  <LoomIcon name="file" :size="15" class="text-ink-muted" />
                  <span class="text-[13px] text-ink-secondary truncate">{{ entry.name }}</span>
                </div>
              </div>

              <div class="flex items-center gap-2 shrink-0 text-[11px] text-ink-muted">
                <span v-if="entry.kind === 'file'" class="font-mono num-tabular">{{ fmtBytes(entry.size) }}</span>
                <button
                  v-else
                  type="button"
                  class="h-6 px-2 rounded-md border border-subtle bg-surface hover:border-strong text-ink-secondary hover:text-ink cursor-pointer"
                  @click="browseOnly(entry.ref, backend, false)"
                >
                  打开
                </button>
              </div>
            </div>
          </div>
        </div>

        <!-- Stage 1 Bottom Staging Bar -->
        <div class="px-4 py-3 border-t border-subtle bg-subtle/30 flex flex-wrap items-center justify-between gap-3">
          <div class="min-w-0 text-xs space-y-0.5">
            <div class="text-[11px] text-ink-muted">
              {{ selectedDirEntry ? '已勾选要整理的文件夹（点“取消勾选”则整理当前打开的整个目录）' : '将整理当前打开的文件夹（也可勾选上方某一个子文件夹单独整理）' }}
            </div>
            <div class="font-mono font-semibold text-ink truncate max-w-[540px]" :title="scanTargetRef">
              {{ scanTargetLabel }}
            </div>
          </div>

          <button
            type="button"
            :disabled="!scanTargetRef || !!browseError || browsing"
            class="h-9 px-5 rounded-xl bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 cursor-pointer disabled:opacity-45 shrink-0"
            @click="generatePreview(false)"
          >
            <span>下一步：生成整理预览</span>
            <LoomIcon name="arrow-right" :size="14" />
          </button>
        </div>
      </template>

      <!-- ============================================================ -->
      <!-- STAGE 2 & 3: SIDE-BY-SIDE PREVIEW & INLINE FINE-TUNING       -->
      <!-- ============================================================ -->
      <template v-else>
        <div class="p-4 space-y-3.5">
          <!-- Filter Pills + Search -->
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5 text-xs">
              <button
                v-for="tabItem in [
                  { key: 'all', label: `全部 (${previewCounts.all})` },
                  { key: 'move', label: `准备移动 (${previewCounts.move})` },
                  { key: 'trash', label: `清理广告 (${previewCounts.trash})` },
                  { key: 'skip', label: `保持不动 (${previewCounts.skip})` }
                ]"
                :key="tabItem.key"
                type="button"
                class="h-7 px-3 rounded-lg border font-medium transition-colors cursor-pointer num-tabular"
                :class="previewFilter === tabItem.key ? 'bg-accent text-white border-accent' : 'bg-surface border-subtle text-ink-secondary hover:text-ink'"
                @click="previewFilter = tabItem.key"
              >
                {{ tabItem.label }}
              </button>
              <button
                v-if="hasTweakCount > 0"
                type="button"
                class="h-7 px-2.5 rounded-lg border border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300 font-medium cursor-pointer"
                @click="clearAllTweaks"
              >
                已微调 {{ hasTweakCount }} 处 · 重置
              </button>
            </div>

            <input
              v-model="previewQuery"
              type="text"
              placeholder="搜索预览中的文件..."
              class="h-7 w-44 px-2.5 rounded-lg border border-subtle bg-surface text-xs"
            />
          </div>

          <div v-if="previewError" class="p-4 rounded-xl bg-red-500/10 border border-red-500/25 text-xs text-red-600">
            {{ previewError }}
          </div>

          <div v-else-if="previewing && !previewData" class="py-16 text-center text-xs text-ink-muted">
            正在分析文件整理方案，请稍候...
          </div>

          <template v-else-if="previewData">
            <!-- Subfolder mode switcher (only shown when current dir has subfolders and user didn't pick a single subfolder) -->
            <div v-if="!selectedDirEntry && dirEntries.length > 0" class="rounded-xl border border-subtle bg-subtle/20 px-3.5 py-2.5 space-y-2">
              <div class="text-[11px] font-semibold text-ink-secondary">子文件夹处理方式（可选微调，改完即时更新、不发网盘请求）</div>
              <div class="flex flex-wrap gap-2">
                <div
                  v-for="d in dirEntries.slice(0, 8)"
                  :key="d.stable_key"
                  class="inline-flex items-center gap-1.5 rounded-lg border border-subtle bg-surface px-2.5 py-1 text-xs"
                >
                  <LoomIcon name="folder" :size="13" class="text-accent" />
                  <span class="max-w-[140px] truncate text-ink">{{ d.name }}</span>
                  <select
                    :value="d.folder_policy || ''"
                    class="h-6 px-1 rounded border border-subtle bg-subtle/40 text-[11px] cursor-pointer"
                    @change="setFolderPolicy(d, $event.target.value)"
                  >
                    <option v-for="opt in POLICY_OPTIONS" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
                  </select>
                </div>
              </div>
            </div>

            <!-- Before -> After Comparison Groups -->
            <div v-if="filteredTargetTree.length === 0" class="py-12 text-center text-xs text-ink-muted">
              当前筛选下没有文件
            </div>
            <div v-else class="rounded-xl border border-subtle overflow-hidden divide-y divide-subtle max-h-[48vh] overflow-y-auto loom-scroll">
              <div v-for="node in filteredTargetTree" :key="node.target_dir">
                <!-- Group Header -->
                <button
                  type="button"
                  class="w-full px-3.5 py-2.5 flex items-center justify-between gap-2 bg-subtle/35 hover:bg-subtle/60 text-left cursor-pointer"
                  @click="toggleGroup(node.target_dir)"
                >
                  <div class="flex items-center gap-2 min-w-0">
                    <LoomIcon :name="expandedGroups[node.target_dir] ? 'chevron-down' : 'chevron-right'" :size="14" class="text-ink-muted" />
                    <LoomIcon name="folder" :size="15" class="text-accent" />
                    <span class="text-xs font-semibold text-ink truncate">
                      {{ node.target_dir === '.sorter-trash' ? '回收站（保留30天）' : node.target_dir }}
                    </span>
                  </div>
                  <span class="px-2 py-0.5 rounded-full bg-surface border border-subtle text-[11px] font-mono text-ink-secondary num-tabular shrink-0">
                    {{ node.filteredCount }} 个
                  </span>
                </button>

                <!-- File Rows: Checkbox + Before -> After + Inline Edit -->
                <div v-if="expandedGroups[node.target_dir]" class="divide-y divide-subtle/60">
                  <div
                    v-for="it in node.items"
                    :key="it.unit_id"
                    class="px-4 py-2.5 flex flex-col md:flex-row md:items-center gap-2.5 text-xs transition-opacity"
                    :class="excludedMap[it.stable_key] ? 'opacity-50 bg-subtle/15' : 'hover:bg-subtle/20'"
                  >
                    <!-- Left: Checkbox + Original File -->
                    <div class="flex items-start gap-2.5 md:w-[44%] min-w-0">
                      <input
                        type="checkbox"
                        :checked="!excludedMap[it.stable_key] && it.action !== 'skip'"
                        :aria-label="`勾选整理 ${it.name_before}`"
                        class="h-4 w-4 rounded mt-0.5 cursor-pointer shrink-0"
                        @change="toggleItemChecked(it)"
                      />
                      <div class="min-w-0 flex-1">
                        <div class="text-ink-secondary truncate" :title="it.name_before">{{ it.name_before }}</div>
                        <div class="text-[11px] text-ink-muted font-mono truncate" :title="it.rel_path">{{ it.rel_path }}</div>
                      </div>
                    </div>

                    <!-- Arrow -->
                    <LoomIcon name="arrow-right" :size="14" class="hidden md:block text-ink-muted shrink-0" />

                    <!-- Right: Target Folder + New Filename (both inline-editable!) -->
                    <div class="flex-1 min-w-0 flex flex-wrap items-center justify-between gap-2 pl-6 md:pl-0">
                      <div class="min-w-0 flex-1 space-y-1">
                        <!-- Action & Editable Target Dir -->
                        <div class="flex items-center gap-1.5 flex-wrap">
                          <span class="px-1.5 py-0.5 rounded text-[11px] font-medium shrink-0" :class="ACTION_META[it.action]?.cls || 'bg-subtle text-ink-muted'">
                            {{ ACTION_META[it.action]?.label || it.action }}
                          </span>

                          <!-- Inline Edit Target Folder -->
                          <div v-if="editingTargetKey === it.stable_key" class="flex items-center gap-1 flex-wrap">
                            <input
                              v-model="editingTargetVal"
                              list="sorter-suggested-targets"
                              placeholder="输入目标文件夹"
                              class="h-6 w-44 px-2 rounded border border-accent bg-surface text-xs"
                              @keyup.enter="saveEditTarget(it.stable_key, editingTargetVal)"
                            />
                            <button type="button" class="h-6 px-2 rounded bg-accent text-white text-[11px] cursor-pointer" @click="saveEditTarget(it.stable_key, editingTargetVal)">确定</button>
                            <button type="button" class="h-6 px-1.5 rounded border border-subtle text-[11px] cursor-pointer" @click="editingTargetKey = ''">取消</button>
                          </div>
                          <button
                            v-else
                            type="button"
                            title="点击修改目标文件夹"
                            class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-transparent hover:border-strong hover:bg-subtle text-[11px] text-ink-secondary cursor-pointer max-w-[240px]"
                            @click="startEditTarget(it, node.target_dir)"
                          >
                            <span class="truncate">{{ node.target_dir === '.sorter-trash' ? '回收站' : node.target_dir }}</span>
                            <LoomIcon name="edit" :size="11" class="opacity-60" />
                          </button>
                        </div>

                        <!-- Inline Edit Filename -->
                        <div v-if="editingNameKey === it.stable_key" class="flex items-center gap-1">
                          <input
                            v-model="editingNameVal"
                            class="h-6 flex-1 min-w-[180px] px-2 rounded border border-accent bg-surface text-xs"
                            @keyup.enter="saveEditName(it.stable_key)"
                          />
                          <button type="button" class="h-6 px-2 rounded bg-accent text-white text-[11px] cursor-pointer" @click="saveEditName(it.stable_key)">确定</button>
                          <button type="button" class="h-6 px-1.5 rounded border border-subtle text-[11px] cursor-pointer" @click="editingNameKey = ''">取消</button>
                        </div>
                        <button
                          v-else
                          type="button"
                          title="点击修改整理后的文件名"
                          class="inline-flex items-center gap-1 text-left font-medium text-ink hover:text-accent cursor-pointer max-w-full"
                          @click="startEditName(it)"
                        >
                          <span class="truncate">{{ it.name_after || it.name_before }}</span>
                          <LoomIcon name="edit" :size="11" class="opacity-50 shrink-0" />
                        </button>
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </div>

            <!-- Datalist for 1-click target folder suggestions -->
            <datalist id="sorter-suggested-targets">
              <option v-for="t in suggestedTargets" :key="t" :value="t" />
            </datalist>
          </template>
        </div>

        <!-- Stage 4: Bottom Confirm & Execute Bar -->
        <div class="px-4 py-3.5 border-t border-subtle bg-subtle/30 flex flex-wrap items-center justify-between gap-3">
          <div class="space-y-1 text-xs">
            <div class="text-ink font-medium">
              准备执行：移动/改名 <strong class="font-mono text-accent">{{ planStats.safe_move_ops || 0 }}</strong> 个
              <span v-if="(planStats.trash_count || 0) > 0">
                · 移入回收站 <strong class="font-mono text-amber-600">{{ planStats.trash_count }}</strong> 个（保留30天可恢复）
              </span>
              <span v-if="(planStats.rmdir_empty_count || 0) > 0">
                · 清理空文件夹 <strong class="font-mono">{{ planStats.rmdir_empty_count }}</strong> 个
              </span>
            </div>
            <label v-if="needsSimpleConfirm && planOpsCount > 0" class="inline-flex items-center gap-2 cursor-pointer text-ink-secondary">
              <input v-model="userConfirmed" type="checkbox" class="h-4 w-4 rounded cursor-pointer" />
              <span>我已核对以上预览结果，确认开始整理（整理后支持一键撤销）</span>
            </label>
          </div>

          <button
            type="button"
            :disabled="!canExecute"
            :title="executeBlockReason"
            class="h-10 px-5 rounded-xl bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 cursor-pointer disabled:opacity-45 shrink-0"
            @click="executeNow"
          >
            <LoomIcon name="play" :size="13" />
            <span>{{ executing ? '启动中...' : `确认开始整理 (${planOpsCount})` }}</span>
          </button>
        </div>
      </template>
    </section>
  </div>
</template>
