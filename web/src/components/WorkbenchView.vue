<script setup>
import { ref, computed, watch, onMounted } from 'vue'
import { api, fmtBytes, fmtTime } from '../api'
import LoomIcon from './LoomIcon.vue'

const props = defineProps({ overview: { type: Object, default: () => ({}) } })
const emit = defineEmits(['toast', 'refresh-overview', 'open-records'])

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
const showRecentLoom = ref(true)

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

const POLICY_CYCLE = ['', 'KEEP_WHOLE', 'UNPACK', 'STAGING']
const POLICY_META = {
  '': { label: '自动', cls: 'bg-subtle text-ink-muted border-subtle hover:border-strong' },
  KEEP_WHOLE: { label: '整包 KEEP_WHOLE', cls: 'bg-amber-500/10 text-amber-700 dark:text-amber-300 border-amber-500/30' },
  UNPACK: { label: '拆包 UNPACK', cls: 'bg-sky-500/10 text-sky-700 dark:text-sky-300 border-sky-500/30' },
  STAGING: { label: '暂存 STAGING', cls: 'bg-slate-500/15 text-ink-secondary border-strong' }
}

const ACTION_META = {
  move: { label: '移动', cls: 'bg-accent/10 text-accent' },
  rename: { label: '重命名', cls: 'bg-sky-500/10 text-sky-600' },
  move_rename: { label: '移动并改名', cls: 'bg-accent/10 text-accent' },
  group_series: { label: '系列归组', cls: 'bg-emerald-500/10 text-emerald-600' },
  trash: { label: '回收站', cls: 'bg-red-500/10 text-red-600' },
  quarantine: { label: '隔离区', cls: 'bg-amber-500/10 text-amber-600' },
  rmdir_empty: { label: '清残空目录', cls: 'bg-slate-500/10 text-ink-muted' },
  skip: { label: '跳过', cls: 'bg-subtle text-ink-muted' }
}

const recentLoomTasks = computed(() => props.overview?.loom_bridge?.recent_completed || [])

const filteredEntries = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  if (!q) return entries.value
  return entries.value.filter((e) => e.name.toLowerCase().includes(q))
})

const planStats = computed(() => previewData.value?.plan?.stats || {})
const planOpsCount = computed(() => (previewData.value?.plan?.operations || []).length)
const targetTree = computed(() => previewData.value?.target_tree || [])

const neededDestructive = computed(() => {
  const st = planStats.value
  const list = []
  if (st.trash_count > 0) list.push({ key: 'trash', label: `移入回收站 (${st.trash_count})` })
  if (st.quarantine_count > 0) list.push({ key: 'quarantine', label: `移入隔离区 (${st.quarantine_count})` })
  if (st.merge_count > 0) list.push({ key: 'merge_into', label: `合并目录 (${st.merge_count})` })
  if (st.rmdir_empty_count > 0) list.push({ key: 'rmdir_empty', label: `清理空目录 (${st.rmdir_empty_count})` })
  return list
})

const canExecute = computed(() => {
  if (executing.value || !previewData.value || planOpsCount.value === 0) return false
  if ((planStats.value.blocking_conflicts || 0) > 0) return false
  for (const item of neededDestructive.value) {
    if (!confirmDestructive.value[item.key]) return false
  }
  if (planOpsCount.value > 500 && !confirmLargeBatch.value) return false
  return true
})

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
    // Auto-expand first 4 target buckets
    const nextExp = { ...expandedTargets.value }
    for (const [idx, node] of (res.target_tree || []).entries()) {
      if (nextExp[node.target_dir] === undefined) {
        nextExp[node.target_dir] = idx < 4
      }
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
    emit('toast', `${entry.name} 边界已设为 ${POLICY_META[nextPolicy]?.label || '自动'}`)
    await runLivePreview(false)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function cycleFolderPolicy(entry) {
  const cur = entry.folder_policy || ''
  const idx = POLICY_CYCLE.indexOf(cur)
  const next = POLICY_CYCLE[(idx + 1) % POLICY_CYCLE.length]
  setFolderPolicy(entry, next)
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
    emit('toast', `已审批并启动执行 (${res.plan.operations?.length || planOpsCount.value} 项操作)`) 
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
  if (t.target_cid && t.target_cid !== '0') {
    browse(t.target_cid, 'p115', true)
  } else if (props.overview?.loom_bridge?.extract_output_cid) {
    browse(props.overview.loom_bridge.extract_output_cid, 'p115', true)
  } else if (props.overview?.loom_bridge?.local_extract_output) {
    browse(props.overview.loom_bridge.local_extract_output, 'local', true)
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
  () => props.overview?.p115_connected,
  (connected) => {
    if (connected && !currentRef.value) {
      const br = props.overview?.loom_bridge
      const initRef = br?.extract_output_cid || br?.cloud_root_cid || '0'
      browse(initRef, 'p115', true)
    }
  }
)

onMounted(() => {
  refreshActiveRun()
  if (props.overview?.p115_connected) {
    const br = props.overview?.loom_bridge
    browse(br?.extract_output_cid || br?.cloud_root_cid || '0', 'p115', true)
  } else {
    browse('', 'local', true)
  }
})
</script>

<template>
  <div class="flex flex-col gap-3 pb-24">
    <!-- 1. Loom Recent Completed Tasks Strip -->
    <section v-if="recentLoomTasks.length > 0" class="loom-panel rounded-xl px-3.5 py-2.5">
      <div class="flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 text-xs font-semibold text-ink">
          <LoomIcon name="link" :size="14" class="text-accent" />
          <span>Loom 最近完成记录</span>
          <span class="px-1.5 py-0.5 rounded-full bg-subtle text-ink-muted font-mono text-[11px] num-tabular">{{ recentLoomTasks.length }}</span>
        </div>
        <button type="button" class="text-xs text-ink-muted hover:text-ink" @click="showRecentLoom = !showRecentLoom">
          {{ showRecentLoom ? '收起' : '展开' }}
        </button>
      </div>
      <div v-if="showRecentLoom" class="mt-2 flex gap-2 overflow-x-auto loom-scroll pb-1">
        <button
          v-for="t in recentLoomTasks.slice(0, 8)"
          :key="t.id"
          type="button"
          class="shrink-0 max-w-[260px] px-2.5 py-1.5 rounded-lg border border-subtle bg-subtle/40 hover:border-strong hover:bg-subtle/80 text-left transition-colors"
          @click="jumpToLoomTask(t)"
        >
          <div class="text-xs font-medium text-ink truncate">{{ t.title || `任务 #${t.id}` }}</div>
          <div class="text-[11px] text-ink-muted flex items-center gap-2 mt-0.5 font-mono num-tabular">
            <span>{{ t.kind }}</span>
            <span v-if="t.target_cid && t.target_cid !== '0'">CID {{ t.target_cid }}</span>
          </div>
        </button>
      </div>
    </section>

    <!-- 2. Backend Switcher + Quick Roots + Breadcrumb Toolbar -->
    <section class="loom-panel rounded-xl p-3 space-y-2.5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <!-- Segmented Backend Switch -->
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

        <!-- Quick Roots from Loom Bridge & Sorter -->
        <div class="flex flex-wrap items-center gap-1.5 flex-1 min-w-0">
          <button
            v-for="qr in quickRoots"
            :key="qr.key"
            type="button"
            class="h-7 px-2.5 rounded-md border text-xs font-medium transition-colors truncate max-w-[180px]"
            :class="currentRef === qr.ref ? 'bg-accent/10 border-accent/40 text-accent' : 'bg-surface border-subtle text-ink-secondary hover:border-strong hover:text-ink'"
            :title="qr.ref"
            @click="browse(qr.ref, qr.backend, true)"
          >
            {{ qr.label }}
          </button>
        </div>

        <!-- Actions -->
        <div class="flex items-center gap-1.5 shrink-0">
          <input
            v-model="filterText"
            type="text"
            placeholder="筛选当前目录..."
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

      <!-- Interactive Breadcrumbs -->
      <div class="flex items-center gap-1.5 text-xs overflow-x-auto loom-scroll pt-0.5">
        <button
          type="button"
          :disabled="!parentRef"
          class="h-6 px-2 rounded-md border border-subtle bg-surface text-ink-secondary hover:text-ink disabled:opacity-40 flex items-center gap-1 shrink-0"
          aria-label="返回上级目录"
          @click="browse(parentRef, backend, true)"
        >
          <LoomIcon name="arrow-up" :size="12" />
          <span>上级</span>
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
        <span v-if="previewData" class="ml-auto text-[11px] text-ink-muted font-mono num-tabular shrink-0">
          {{ previewData.cached ? '内存缓存命中' : '已实时扫描' }} · {{ previewData.item_count }} 项
        </span>
      </div>
    </section>

    <!-- 3. Dual-Pane Main Workspace: Left Directory Browser + Right Target Aggregation Tree -->
    <div class="grid grid-cols-1 lg:grid-cols-[minmax(340px,43%)_minmax(0,1fr)] gap-3 items-start">
      <!-- Left Pane: Directory Entries with Folder Policy Badges -->
      <section class="loom-panel rounded-xl overflow-hidden flex flex-col">
        <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 flex items-center justify-between gap-2">
          <div class="text-xs font-semibold text-ink">
            当前目录内容
            <span class="ml-1.5 text-ink-muted font-mono num-tabular">({{ filteredEntries.length }})</span>
          </div>
          <div class="text-[11px] text-ink-muted">点击目录徽章切换包边界状态</div>
        </div>

        <div v-if="browseError" class="p-4 text-xs text-red-600 bg-red-500/5">
          {{ browseError }}
        </div>
        <div v-else-if="browsing" class="p-6 text-center text-xs text-ink-muted">
          正在读取目录...
        </div>
        <div v-else-if="filteredEntries.length === 0" class="p-6 text-center text-xs text-ink-muted">
          当前目录为空或无匹配项
        </div>
        <div v-else class="divide-y divide-subtle max-h-[58vh] overflow-y-auto loom-scroll">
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
                Loom 占用
              </span>
            </button>
            <div v-else class="flex items-center gap-2 min-w-0 flex-1">
              <LoomIcon name="file" :size="15" class="text-ink-muted" />
              <span class="text-[13px] text-ink-secondary truncate">{{ entry.name }}</span>
            </div>

            <div class="flex items-center gap-2 shrink-0">
              <span v-if="entry.kind === 'file'" class="text-[11px] font-mono text-ink-muted num-tabular">{{ fmtBytes(entry.size) }}</span>
              <button
                v-if="entry.kind === 'dir'"
                type="button"
                class="h-6 px-2 rounded-md border text-[11px] font-medium transition-colors"
                :class="POLICY_META[entry.folder_policy || '']?.cls"
                title="点击循环切换: 自动 -> 整包 KEEP_WHOLE -> 拆包 UNPACK -> 暂存 STAGING"
                @click.stop="cycleFolderPolicy(entry)"
              >
                {{ POLICY_META[entry.folder_policy || '']?.label || '自动' }}
              </button>
            </div>
          </div>
        </div>
      </section>

      <!-- Right Pane: Target Aggregation Tree (Live In-Memory Preview) -->
      <section class="loom-panel rounded-xl overflow-hidden flex flex-col">
        <div class="px-3.5 py-2.5 border-b border-subtle bg-subtle/50 flex items-center justify-between gap-2">
          <div class="text-xs font-semibold text-ink">
            目标聚合树（实时内存预览）
            <span v-if="previewData" class="ml-1.5 text-ink-muted font-mono num-tabular">
              {{ targetTree.length }} 个目标目录 · {{ planStats.total_units || 0 }} 个单元
            </span>
          </div>
          <div v-if="previewData?.auto_safe" class="px-2 py-0.5 rounded-full bg-emerald-500/10 text-emerald-600 text-[11px] font-medium">
            安全可直执
          </div>
        </div>

        <div v-if="previewError" class="p-4 text-xs text-red-600 bg-red-500/5">
          {{ previewError }}
        </div>
        <div v-else-if="previewing && !previewData" class="p-6 text-center text-xs text-ink-muted">
          正在分析目录并计算目标聚合树...
        </div>
        <div v-else-if="targetTree.length === 0" class="p-6 text-center text-xs text-ink-muted">
          暂无待整理项目
        </div>
        <div v-else class="divide-y divide-subtle max-h-[58vh] overflow-y-auto loom-scroll">
          <div v-for="node in targetTree" :key="node.target_dir">
            <!-- Group Header -->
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
                <span v-if="node.review_count > 0" class="px-1.5 py-0.5 rounded-full bg-amber-500/10 text-amber-600 font-medium">
                  待复核 {{ node.review_count }}
                </span>
                <span class="px-1.5 py-0.5 rounded-full bg-subtle text-ink-secondary font-mono">{{ node.count }} 项</span>
                <span class="text-ink-muted font-mono hidden sm:inline">{{ fmtBytes(node.total_bytes) }}</span>
              </div>
            </button>

            <!-- Group Items -->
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
                    <span v-if="it.folder_policy" class="px-1.5 py-0.5 rounded-md border text-[10px] font-medium" :class="POLICY_META[it.folder_policy]?.cls">
                      {{ it.folder_policy }}
                    </span>
                    <span class="font-medium text-ink truncate">{{ it.name_after || it.name_before }}</span>
                  </div>
                  <div class="text-[11px] text-ink-muted font-mono truncate">
                    <span v-if="it.name_after && it.name_after !== it.name_before">原名: {{ it.name_before }} · </span>
                    <span>{{ it.rel_path }}</span>
                    <span v-if="it.rule_id"> · {{ it.rule_id }}</span>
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
                    {{ excludedKeys[it.stable_key] ? '已排除' : '排除' }}
                  </button>
                </div>
              </div>
            </div>
          </div>
        </div>
      </section>
    </div>

    <!-- 4. Sticky Bottom In-Place Execution Bar -->
    <div class="fixed bottom-14 md:bottom-0 left-0 md:left-60 right-0 z-20 border-t border-subtle bg-surface/95 backdrop-blur px-4 py-2.5">
      <div class="max-w-[1600px] mx-auto flex flex-wrap items-center justify-between gap-3">
        <!-- Active Run Progress if running/paused -->
        <div v-if="activeRun && (activeRun.status === 'running' || activeRun.status === 'paused')" class="flex items-center gap-3 flex-1 min-w-[240px]">
          <span class="px-2 py-0.5 rounded-full text-xs font-semibold" :class="activeRun.status === 'running' ? 'bg-sky-500/15 text-sky-600' : 'bg-amber-500/15 text-amber-600'">
            {{ activeRun.status === 'running' ? '执行中' : '已暂停' }}
          </span>
          <div class="flex-1 max-w-xs">
            <div class="h-2 rounded-full bg-subtle overflow-hidden">
              <div
                class="h-full bg-accent transition-all"
                :style="{ width: `${activeRun.counters?.total ? Math.round(((activeRun.counters.applied + activeRun.counters.failed + activeRun.counters.skipped) / activeRun.counters.total) * 100) : 0}%` }"
              />
            </div>
            <div class="text-[11px] text-ink-muted font-mono num-tabular mt-0.5">
              成功 {{ activeRun.counters?.applied || 0 }} / 失败 {{ activeRun.counters?.failed || 0 }} / 总计 {{ activeRun.counters?.total || 0 }}
            </div>
          </div>
          <div class="flex items-center gap-1.5">
            <button v-if="activeRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle text-xs" @click="controlRun('pause')">暂停</button>
            <button v-if="activeRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-white text-xs" @click="controlRun('resume')">继续</button>
            <button type="button" class="h-7 px-2.5 rounded-md border border-red-500/40 text-red-600 text-xs" @click="controlRun('abort')">中止</button>
          </div>
        </div>

        <!-- Otherwise: Live Plan Summary & Destructive Confirmations -->
        <div v-else class="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs flex-1 min-w-0">
          <div class="flex items-center gap-3 font-mono num-tabular">
            <span class="text-ink font-semibold">待执行 {{ planOpsCount }} 项</span>
            <span v-if="planStats.safe_move_ops" class="text-emerald-600">安全移动 {{ planStats.safe_move_ops }}</span>
            <span v-if="planStats.blocking_conflicts" class="text-red-600 font-semibold">阻塞冲突 {{ planStats.blocking_conflicts }}</span>
          </div>
          <div v-if="neededDestructive.length > 0" class="flex flex-wrap items-center gap-3">
            <label v-for="d in neededDestructive" :key="d.key" class="inline-flex items-center gap-1.5 cursor-pointer text-amber-700 dark:text-amber-300">
              <input v-model="confirmDestructive[d.key]" type="checkbox" class="rounded border-strong" />
              <span>确认{{ d.label }}</span>
            </label>
          </div>
          <label v-if="planOpsCount > 500" class="inline-flex items-center gap-1.5 cursor-pointer text-red-600">
            <input v-model="confirmLargeBatch" type="checkbox" class="rounded border-strong" />
            <span>确认大批量 ({{ planOpsCount }} 项)</span>
          </label>
        </div>

        <!-- Right Action Buttons -->
        <div class="flex items-center gap-2 shrink-0">
          <button
            type="button"
            class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong"
            @click="emit('open-records')"
          >
            查看记录
          </button>
          <button
            type="button"
            :disabled="!canExecute"
            class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 disabled:opacity-45 transition-colors"
            @click="executeInPlace"
          >
            <LoomIcon name="play" :size="13" />
            <span>{{ executing ? '提交中...' : '审批并原地执行' }}</span>
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
