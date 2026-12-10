<script setup>
import { ref, computed, watch, onMounted } from 'vue'
import { api, fmtBytes } from '../api'
import LoomIcon from './LoomIcon.vue'

const props = defineProps({ overview: { type: Object, default: () => ({}) } })
const emit = defineEmits(['toast', 'refresh-overview', 'open-records', 'open-settings'])

const backend = ref('p115')
const currentRef = ref('')
const currentName = ref('')
const parentRef = ref('')
const breadcrumbs = ref([])
const quickRoots = ref([])
const entries = ref([])
const browsing = ref(false)
const browseError = ref('')
const filterText = ref('')
const initialized = ref(false)

// In-memory live preview state
const previewing = ref(false)
const previewData = ref(null)
const previewError = ref('')
const expandedTargets = ref({})
const excludedKeys = ref({})

// In-place execution state
const confirmDestructive = ref({ trash: false, quarantine: false, merge_into: false, rmdir_empty: false })
const confirmLargeBatch = ref(false)
const executing = ref(false)
const activeRun = ref(null)

const POLICY_OPTIONS = [
  { value: '', label: '自动判断' },
  { value: 'KEEP_WHOLE', label: '整包移动' },
  { value: 'UNPACK', label: '拆开整理' },
  { value: 'STAGING', label: '先不动' }
]

const POLICY_LABELS = {
  '': '自动判断',
  KEEP_WHOLE: '整包移动',
  UNPACK: '拆开整理',
  STAGING: '先不动'
}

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
const overviewLoaded = computed(() => props.overview && props.overview.ruleset_ver !== undefined)
const recentLoomTasks = computed(() => bridge.value?.recent_completed || [])

const filteredEntries = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  if (!q) return entries.value
  return entries.value.filter((e) => e.name.toLowerCase().includes(q))
})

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
  if (executing.value) return '正在提交...'
  if (previewing.value) return '正在计算预览...'
  if (!previewData.value) return '请先选择要整理的目录'
  if (planOpsCount.value === 0) return '当前目录暂无需要移动的项目'
  if ((planStats.value.blocking_conflicts || 0) > 0) return `有 ${planStats.value.blocking_conflicts} 项冲突需要先排除`
  for (const item of neededDestructive.value) {
    if (!confirmDestructive.value[item.key]) return '请先勾选左侧确认项'
  }
  if (planOpsCount.value > 500 && !confirmLargeBatch.value) return '请先勾选大批量确认'
  return ''
})

const canExecute = computed(() => executeBlockReason.value === '')

function kindLabel(kind) {
  const k = String(kind || '').toLowerCase()
  if (k.includes('unpack') || k.includes('extract')) return '已解压'
  if (k.includes('offline')) return '离线完成'
  if (k.includes('download')) return '已下载'
  return kind || '已完成'
}

function buildOverridesPayload() {
  return Object.entries(excludedKeys.value)
    .filter(([, v]) => v)
    .map(([k]) => ({ stable_key: k, field: 'exclude', value: 'true' }))
}

async function browse(targetRef = '', targetBackend = backend.value, autoPreview = true) {
  backend.value = targetBackend
  browsing.value = true
  browseError.value = ''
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

function resetConfirmations() {
  confirmDestructive.value = { trash: false, quarantine: false, merge_into: false, rmdir_empty: false }
  confirmLargeBatch.value = false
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
    emit('toast', `${entry.name} 已设为「${POLICY_LABELS[nextPolicy] || '自动判断'}」，正在更新预览`)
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
        overrides: buildOverridesPayload()
      }
    })
    emit('toast', `已开始整理 (${res.plan.operations?.length || planOpsCount.value} 项)`)
    resetConfirmations()
    await refreshActiveRun()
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

function jumpToLoomTask(t) {
  const br = bridge.value
  if (props.overview?.p115_connected) {
    if (t.target_cid && t.target_cid !== '0') {
      emit('toast', `正在打开: ${t.title || 'Loom 目录'}`)
      browse(t.target_cid, 'p115', true)
      return
    }
    if (br?.extract_output_cid) {
      emit('toast', '已打开 Loom 115 解压输出目录')
      browse(br.extract_output_cid, 'p115', true)
      return
    }
    if (br?.cloud_root_cid) {
      emit('toast', '已打开 Loom 115 根目录')
      browse(br.cloud_root_cid, 'p115', true)
      return
    }
  }
  if (br?.local_extract_output) {
    emit('toast', '已打开 Loom 本地解压输出目录')
    browse(br.local_extract_output, 'local', true)
    return
  }
  if (br?.local_work_dir) {
    emit('toast', '已打开 Loom 本地工作目录')
    browse(br.local_work_dir, 'local', true)
    return
  }
  emit('toast', '尚未连接到 115 或 Loom 解压目录，请先在「设置」检查', 'error')
}

function initDefaultView() {
  if (initialized.value) return
  initialized.value = true
  const br = bridge.value
  if (props.overview?.p115_connected) {
    const initRef = br?.extract_output_cid || br?.cloud_root_cid || '0'
    browse(initRef, 'p115', true)
  } else {
    const localRef = br?.local_extract_output || br?.local_work_dir || ''
    browse(localRef, 'local', true)
  }
}

function onSSEEvent(evName) {
  if (evName.startsWith('run.')) {
    refreshActiveRun().then(() => {
      if (evName === 'run.finished') {
        browse(currentRef.value, backend.value, true)
      }
    })
  }
}

defineExpose({ onSSEEvent })

watch(
  () => overviewLoaded.value,
  (ready) => {
    if (ready) initDefaultView()
  },
  { immediate: true }
)

onMounted(() => {
  refreshActiveRun()
  // Fallback in case overview request is slow or fails
  setTimeout(() => {
    if (!initialized.value) initDefaultView()
  }, 1500)
})
</script>

<template>
  <div class="flex flex-col gap-3 pb-24">
    <!-- 0. Compact 3-Step Guide + Bridge Status Notice -->
    <div class="flex flex-wrap items-center justify-between gap-2 px-1 text-xs text-ink-secondary">
      <div class="flex flex-wrap items-center gap-2">
        <span class="inline-flex items-center gap-1.5 font-medium text-ink">
          <span class="w-4 h-4 rounded-full bg-accent text-white text-[10px] font-bold inline-flex items-center justify-center">1</span>
          左侧选择要整理的目录
        </span>
        <LoomIcon name="chevron-right" :size="13" class="text-ink-muted" />
        <span class="inline-flex items-center gap-1.5">
          <span class="w-4 h-4 rounded-full bg-subtle text-ink-secondary text-[10px] font-bold inline-flex items-center justify-center">2</span>
          右侧核对整理后位置
        </span>
        <LoomIcon name="chevron-right" :size="13" class="text-ink-muted" />
        <span class="inline-flex items-center gap-1.5">
          <span class="w-4 h-4 rounded-full bg-subtle text-ink-secondary text-[10px] font-bold inline-flex items-center justify-center">3</span>
          点击底部「开始整理」
        </span>
      </div>
      <button
        v-if="overviewLoaded && !bridge.available"
        type="button"
        class="px-2.5 py-1 rounded-md bg-amber-500/10 border border-amber-500/30 text-amber-700 dark:text-amber-300 text-xs font-medium hover:bg-amber-500/15 transition-colors"
        @click="emit('open-settings')"
      >
        未检测到 Loom 共享数据，点此去设置检查
      </button>
    </div>

    <!-- 1. Loom Recent Completed Tasks (One-click entry to sort unpacked folders) -->
    <section v-if="recentLoomTasks.length > 0" class="loom-panel rounded-xl px-3.5 py-2.5">
      <div class="flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 text-xs font-semibold text-ink">
          <LoomIcon name="link" :size="14" class="text-accent" />
          <span>Loom 最近解压与下载</span>
          <span class="text-[11px] font-normal text-ink-muted">点一下直接进入对应目录整理</span>
        </div>
      </div>
      <div class="mt-2 flex gap-2 overflow-x-auto loom-scroll pb-1">
        <button
          v-for="t in recentLoomTasks.slice(0, 8)"
          :key="t.id"
          type="button"
          class="shrink-0 max-w-[260px] px-3 py-2 rounded-lg border border-subtle bg-subtle/40 hover:border-accent hover:bg-accent/5 text-left transition-colors"
          @click="jumpToLoomTask(t)"
        >
          <div class="text-xs font-medium text-ink truncate">{{ t.title || `任务 #${t.id}` }}</div>
          <div class="text-[11px] text-ink-muted flex items-center gap-2 mt-1">
            <span class="px-1.5 py-0.5 rounded bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 font-medium">{{ kindLabel(t.kind) }}</span>
            <span class="text-accent font-medium">进入整理</span>
          </div>
        </button>
      </div>
    </section>

    <!-- 2. Location Switcher + Quick Shortcuts + Breadcrumbs -->
    <section class="loom-panel rounded-xl p-3 space-y-2.5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <!-- Backend Switch -->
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

        <!-- Quick Roots -->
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

        <!-- Search & Rescan -->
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

      <!-- Breadcrumbs -->
      <div class="flex items-center gap-1.5 text-xs overflow-x-auto loom-scroll pt-0.5">
        <button
          type="button"
          :disabled="!parentRef"
          class="h-6 px-2 rounded-md border border-subtle bg-surface text-ink-secondary hover:text-ink disabled:opacity-40 flex items-center gap-1 shrink-0"
          aria-label="返回上级目录"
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

    <!-- 3. Dual-Pane Workspace: Left Directory + Right Preview -->
    <div class="grid grid-cols-1 lg:grid-cols-[minmax(340px,44%)_minmax(0,1fr)] gap-3 items-start">
      <!-- Left Pane: Current Directory -->
      <section class="loom-panel rounded-xl overflow-hidden flex flex-col">
        <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 flex items-center justify-between gap-2">
          <div class="text-xs font-semibold text-ink">
            当前目录
            <span class="ml-1 text-ink-muted font-mono num-tabular">({{ filteredEntries.length }})</span>
          </div>
          <div class="text-[11px] text-ink-muted">点名称进入文件夹，右侧可指定处理方式</div>
        </div>

        <div v-if="browseError" class="p-4 text-xs text-red-600 bg-red-500/5 space-y-2">
          <div>{{ browseError }}</div>
          <button
            type="button"
            class="px-2.5 py-1 rounded-md border border-red-500/30 bg-surface text-red-600 font-medium"
            @click="emit('open-settings')"
          >
            去设置检查目录或 115 连接
          </button>
        </div>
        <div v-else-if="browsing" class="p-6 text-center text-xs text-ink-muted">
          正在读取目录...
        </div>
        <div v-else-if="filteredEntries.length === 0" class="p-6 text-center text-xs text-ink-muted">
          这个目录是空的
        </div>
        <div v-else class="divide-y divide-subtle max-h-[56vh] overflow-y-auto loom-scroll">
          <div
            v-for="entry in filteredEntries"
            :key="entry.stable_key"
            class="px-3 py-2 flex items-center justify-between gap-2 hover:bg-subtle/40 transition-colors"
          >
            <button
              v-if="entry.kind === 'dir'"
              type="button"
              class="flex items-center gap-2 min-w-0 flex-1 text-left group"
              @click="browse(entry.ref, backend, true)"
            >
              <LoomIcon name="folder" :size="16" class="text-accent" />
              <span class="text-[13px] font-medium text-ink group-hover:text-accent truncate">{{ entry.name }}</span>
              <span v-if="entry.locked" class="px-1.5 py-0.5 rounded-md bg-sky-500/10 text-sky-600 text-[11px] font-medium shrink-0 flex items-center gap-1">
                <LoomIcon name="lock" :size="11" />
                Loom 处理中
              </span>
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
                title="自动判断: 按规则处理 | 整包移动: 保持文件夹不拆散 | 拆开整理: 拆出里面文件分类 | 先不动: 暂时跳过"
                @change="setFolderPolicy(entry, $event.target.value)"
              >
                <option v-for="opt in POLICY_OPTIONS" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
              </select>
            </div>
          </div>
        </div>
      </section>

      <!-- Right Pane: Live Preview of Where Files Will Go -->
      <section class="loom-panel rounded-xl overflow-hidden flex flex-col">
        <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 flex flex-wrap items-center justify-between gap-2">
          <div class="text-xs font-semibold text-ink">
            整理后预览
            <span v-if="previewData" class="ml-1.5 text-ink-muted font-normal">
              将执行 <strong class="text-ink font-mono num-tabular">{{ planOpsCount }}</strong> 项移动/改名
            </span>
          </div>
          <div v-if="previewData" class="text-[11px] text-ink-secondary truncate max-w-[260px]" :title="libraryTargetLabel">
            归类目标: <span class="font-mono text-ink">{{ libraryTargetLabel }}</span>
          </div>
        </div>

        <div v-if="previewError" class="p-4 text-xs text-red-600 bg-red-500/5">
          {{ previewError }}
        </div>
        <div v-else-if="previewing && !previewData" class="p-6 text-center text-xs text-ink-muted">
          正在扫描并生成整理预览...
        </div>
        <div v-else-if="targetTree.length === 0" class="p-6 text-center text-xs text-ink-muted space-y-1.5">
          <div class="font-medium text-ink">当前目录暂无可整理的文件</div>
          <div>可切换上方快捷目录，或点击左侧子文件夹进入查看。</div>
        </div>
        <div v-else class="divide-y divide-subtle max-h-[56vh] overflow-y-auto loom-scroll">
          <!-- Helpful hint when everything is skipped -->
          <div v-if="planOpsCount === 0" class="px-3.5 py-2.5 bg-amber-500/5 text-xs text-amber-700 dark:text-amber-300">
            当前目录里的项目都处于「保持原位」或「先不动」。如果是 Loom 解压出来的目录，可以点击左侧对应文件夹进入，或把它右侧的下拉框改为「拆开整理」。
          </div>
          <div v-for="node in targetTree" :key="node.target_dir">
            <button
              type="button"
              class="w-full px-3.5 py-2 flex items-center justify-between gap-2 hover:bg-subtle/40 transition-colors text-left"
              @click="toggleTargetNode(node.target_dir)"
            >
              <div class="flex items-center gap-2 min-w-0">
                <LoomIcon :name="expandedTargets[node.target_dir] ? 'chevron-down' : 'chevron-right'" :size="14" class="text-ink-muted" />
                <LoomIcon name="folder" :size="15" class="text-accent" />
                <span class="text-[13px] font-semibold font-mono text-ink truncate">{{ node.target_dir }}</span>
              </div>
              <div class="flex items-center gap-1.5 shrink-0 text-[11px] num-tabular">
                <span v-if="node.conflict_count > 0" class="px-1.5 py-0.5 rounded-full bg-red-500/10 text-red-600 font-semibold">
                  冲突 {{ node.conflict_count }}
                </span>
                <span class="px-1.5 py-0.5 rounded-full bg-subtle text-ink-secondary font-mono">{{ node.count }} 项</span>
                <span class="text-ink-muted font-mono hidden sm:inline">{{ fmtBytes(node.total_bytes) }}</span>
              </div>
            </button>

            <div v-if="expandedTargets[node.target_dir]" class="bg-subtle/20 divide-y divide-subtle/60 border-t border-subtle/60">
              <div
                v-for="it in node.items"
                :key="it.unit_id"
                class="pl-9 pr-3.5 py-2 flex items-start justify-between gap-2 text-xs"
              >
                <div class="min-w-0 flex-1 space-y-0.5">
                  <div class="flex items-center gap-1.5 flex-wrap">
                    <span class="px-1.5 py-0.5 rounded-md text-[11px] font-medium" :class="ACTION_META[it.action]?.cls || 'bg-subtle text-ink-muted'">
                      {{ ACTION_META[it.action]?.label || it.action }}
                    </span>
                    <span class="font-medium text-ink truncate">{{ it.name_after || it.name_before }}</span>
                  </div>
                  <div class="text-[11px] text-ink-muted font-mono truncate">
                    <span v-if="it.name_after && it.name_after !== it.name_before">原名: {{ it.name_before }} · </span>
                    <span>{{ it.rel_path }}</span>
                  </div>
                </div>
                <div class="flex items-center gap-2 shrink-0">
                  <span class="text-[11px] font-mono text-ink-muted num-tabular">{{ fmtBytes(it.size) }}</span>
                  <button
                    type="button"
                    class="h-6 px-2 rounded-md border text-[11px] transition-colors"
                    :class="excludedKeys[it.stable_key] ? 'border-accent text-accent bg-accent/10' : 'border-subtle text-ink-muted hover:text-ink hover:border-strong'"
                    @click="toggleExclude(it.stable_key)"
                  >
                    {{ excludedKeys[it.stable_key] ? '已跳过' : '不整理' }}
                  </button>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>
    </div>

    <!-- 4. Sticky Bottom Execution Bar -->
    <div class="fixed bottom-14 md:bottom-0 left-0 md:left-60 right-0 z-20 border-t border-subtle bg-surface/95 backdrop-blur px-4 py-2.5">
      <div class="max-w-[1600px] mx-auto flex flex-wrap items-center justify-between gap-3">
        <!-- Active Run Progress -->
        <div v-if="activeRun && (activeRun.status === 'running' || activeRun.status === 'paused')" class="flex items-center gap-3 flex-1 min-w-[240px]">
          <span class="px-2 py-0.5 rounded-full text-xs font-semibold" :class="activeRun.status === 'running' ? 'bg-sky-500/15 text-sky-600' : 'bg-amber-500/15 text-amber-600'">
            {{ activeRun.status === 'running' ? '整理中' : '已暂停' }}
          </span>
          <div class="flex-1 max-w-xs">
            <div class="h-2 rounded-full bg-subtle overflow-hidden">
              <div
                class="h-full bg-accent transition-all"
                :style="{ width: `${activeRun.counters?.total ? Math.round(((activeRun.counters.applied + activeRun.counters.failed + activeRun.counters.skipped) / activeRun.counters.total) * 100) : 0}%` }"
              />
            </div>
            <div class="text-[11px] text-ink-muted font-mono num-tabular mt-0.5">
              成功 {{ activeRun.counters?.applied || 0 }} / 失败 {{ activeRun.counters?.failed || 0 }} / 共 {{ activeRun.counters?.total || 0 }}
            </div>
          </div>
          <div class="flex items-center gap-1.5">
            <button v-if="activeRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle text-xs" @click="controlRun('pause')">暂停</button>
            <button v-if="activeRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-white text-xs" @click="controlRun('resume')">继续</button>
            <button type="button" class="h-7 px-2.5 rounded-md border border-red-500/40 text-red-600 text-xs" @click="controlRun('abort')">停止</button>
          </div>
        </div>

        <!-- Plan Summary & Confirmations -->
        <div v-else class="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs flex-1 min-w-0">
          <div class="flex items-center gap-2 font-mono num-tabular">
            <span class="text-ink font-semibold">待整理 {{ planOpsCount }} 项</span>
            <span v-if="executeBlockReason && planOpsCount > 0" class="text-amber-600 dark:text-amber-400 font-sans">({{ executeBlockReason }})</span>
          </div>
          <div v-if="neededDestructive.length > 0" class="flex flex-wrap items-center gap-3">
            <label v-for="d in neededDestructive" :key="d.key" class="inline-flex items-center gap-1.5 cursor-pointer text-amber-700 dark:text-amber-300">
              <input v-model="confirmDestructive[d.key]" type="checkbox" class="rounded border-strong" />
              <span>允许{{ d.label }}</span>
            </label>
          </div>
          <label v-if="planOpsCount > 500" class="inline-flex items-center gap-1.5 cursor-pointer text-red-600">
            <input v-model="confirmLargeBatch" type="checkbox" class="rounded border-strong" />
            <span>确认批量整理 ({{ planOpsCount }} 项)</span>
          </label>
        </div>

        <!-- Action Buttons -->
        <div class="flex items-center gap-2 shrink-0">
          <button
            type="button"
            class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong"
            @click="emit('open-records')"
          >
            历史记录
          </button>
          <button
            type="button"
            :disabled="!canExecute"
            :title="executeBlockReason"
            class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 disabled:opacity-45 transition-colors"
            @click="executeInPlace"
          >
            <LoomIcon name="play" :size="13" />
            <span>{{ executing ? '启动中...' : `开始整理 (${planOpsCount})` }}</span>
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
