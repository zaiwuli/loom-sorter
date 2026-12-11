<script setup>
import { ref, computed, onMounted } from 'vue'
import { api, fmtBytes } from '../api'
import PluginIcon from './PluginIcon.vue'
import ConfirmRunPanel from './ConfirmRunPanel.vue'

const props = defineProps({
  overview: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['toast', 'open-records', 'open-config'])

// 3 explicit steps: select -> preview -> confirm
const step = ref('select')
const storageKind = ref('cloud115') // 'cloud115' | 'local'
const activeTaskId = ref(0)
const locateNotice = ref('')

// Directory browser state
const currentRef = ref('')
const currentName = ref('')
const parentRef = ref('')
const breadcrumbs = ref([])
const entries = ref([])
const selectedDir = ref(null)
const browsing = ref(false)
const browseError = ref('')

// Preview & Fine-tune state
const previewing = ref(false)
const previewData = ref(null) // { plan_id, plan, target_tree, suggested_targets, ... }
const previewFilter = ref('all') // all | move | clean | skip
const previewQuery = ref('')
const expandedGroups = ref({})
const overrides = ref({}) // stable_key -> { exclude, target, name }
const editingKey = ref('')
const editTarget = ref('')
const editName = ref('')
const applyingOverride = ref(false)

const effectiveBackend = computed(() => {
  if (storageKind.value === 'local') return 'local'
  const eff = props.overview?.effective_115_backend
  if (eff === 'cd2' || eff === 'p115') return eff
  if (props.overview?.cd2_connected) return 'cd2'
  if (props.overview?.p115_connected) return 'p115'
  return 'cd2'
})

const activeTargetRef = computed(() => selectedDir.value?.ref || currentRef.value)
const activeTargetName = computed(() => selectedDir.value?.name || currentName.value || currentRef.value || '根目录')

async function loadDir(refPath = '') {
  browsing.value = true
  browseError.value = ''
  selectedDir.value = null
  try {
    const be = effectiveBackend.value
    const q = new URLSearchParams({ backend: be })
    if (refPath) q.set('ref', refPath)
    const res = await api(`/api/v1/browse?${q.toString()}`)
    currentRef.value = res.current_ref || refPath || ''
    currentName.value = res.current_name || ''
    parentRef.value = res.parent_ref || ''
    breadcrumbs.value = res.breadcrumbs || []
    entries.value = res.entries || []
  } catch (e) {
    browseError.value = e.message || '目录加载失败'
    entries.value = []
  } finally {
    browsing.value = false
  }
}

function switchStorage(kind) {
  storageKind.value = kind
  locateNotice.value = ''
  activeTaskId.value = 0
  step.value = 'select'
  loadDir('')
}

function onEntryClick(entry) {
  if (entry.kind !== 'dir') return
  if (entry.locked) {
    emit('toast', '云锦正在处理该目录，暂时无法选择', 'error')
    return
  }
  selectedDir.value = selectedDir.value?.ref === entry.ref ? null : entry
}

function onEntryDblClick(entry) {
  if (entry.kind !== 'dir' || entry.locked) return
  loadDir(entry.ref)
}

// 等待 App 的 overview 加载完成再选后端，避免深链直达时 overview 尚空、
// effectiveBackend 落回默认 'cd2' 导致误报未连接。
async function waitOverviewReady(maxMs = 3000) {
  const started = Date.now()
  while (Date.now() - started < maxMs) {
    const ov = props.overview
    if (ov && (ov.effective_115_backend || ov.cd2_connected !== undefined || ov.p115_connected !== undefined)) return
    await new Promise((r) => setTimeout(r, 100))
  }
}

async function openTaskInBrowser(task) {
  step.value = 'select'
  locateNotice.value = ''
  activeTaskId.value = Number(task?.id) || 0
  previewData.value = null
  overrides.value = {}

  if (task?.resolved_backend === 'local') {
    storageKind.value = 'local'
    await loadDir(task.resolved_ref || '')
    return
  }

  storageKind.value = 'cloud115'
  await waitOverviewReady()
  const be = effectiveBackend.value
  if (be === 'cd2') {
    try {
      const res = await api(`/api/v1/loom-tasks/${task.id}/resolve-cd2`, { method: 'POST' })
      const resolvedTarget = res.ref || res.path
      if (resolvedTarget) {
        if (!res.exact) {
          locateNotice.value = '没找到任务精确子目录，已为你打开上级目录，请手动选择。'
        }
        await loadDir(resolvedTarget)
        return
      }
    } catch {
      locateNotice.value = '自动定位任务目录失败，已打开根目录，请手动选择。'
    }
    await loadDir('')
  } else {
    await loadDir(task.resolved_ref || task.target_cid || '')
  }
}

function buildOverridesArray() {
  const list = []
  for (const [k, v] of Object.entries(overrides.value)) {
    if (v.exclude) list.push({ stable_key: k, field: 'exclude', value: 'true' })
    if (v.target) list.push({ stable_key: k, field: 'target', value: v.target })
    if (v.name) list.push({ stable_key: k, field: 'name', value: v.name })
  }
  return list
}

async function generatePreview(rescan = false) {
  if (!activeTargetRef.value) {
    emit('toast', '请先选择一个要整理的目录', 'error')
    return
  }
  previewing.value = true
  try {
    const res = await api('/api/v1/workbench/preview', {
      method: 'POST',
      body: {
        backend: effectiveBackend.value,
        root_ref: activeTargetRef.value,
        rescan,
        overrides: buildOverridesArray()
      }
    })
    previewData.value = res
    const exp = {}
    for (const node of res.target_tree || []) {
      exp[node.target_dir] = true
    }
    expandedGroups.value = exp
    step.value = 'preview'
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    previewing.value = false
  }
}

async function toggleExclude(item) {
  const key = item.stable_key
  const cur = overrides.value[key] || {}
  overrides.value = { ...overrides.value, [key]: { ...cur, exclude: !cur.exclude } }
  await applyOverrideToPlan(key, 'exclude', !cur.exclude ? 'true' : 'false')
}

function startEdit(item, targetDir = '') {
  editingKey.value = item.stable_key
  const fallbackDir = targetDir && !targetDir.startsWith('[') ? targetDir : ''
  editTarget.value = overrides.value[item.stable_key]?.target || fallbackDir
  editName.value = overrides.value[item.stable_key]?.name || item.name_after || item.name_before || ''
}

async function commitEdit(item) {
  const key = item.stable_key
  const cur = overrides.value[key] || {}
  overrides.value = {
    ...overrides.value,
    [key]: { ...cur, target: editTarget.value.trim(), name: editName.value.trim() }
  }
  editingKey.value = ''
  if (editTarget.value.trim()) {
    await applyOverrideToPlan(key, 'target', editTarget.value.trim())
  }
  if (editName.value.trim()) {
    await applyOverrideToPlan(key, 'name', editName.value.trim())
  }
}

async function applyOverrideToPlan(stableKey, field, value) {
  const pid = previewData.value?.plan?.id
  if (!pid) {
    await generatePreview(false)
    return
  }
  applyingOverride.value = true
  try {
    await api(`/api/v1/plans/${pid}/override`, {
      method: 'POST',
      body: { stable_key: stableKey, field, value }
    })
    await generatePreview(false)
  } catch {
    await generatePreview(false)
  } finally {
    applyingOverride.value = false
  }
}

const filteredTree = computed(() => {
  const nodes = previewData.value?.target_tree || []
  const q = previewQuery.value.trim().toLowerCase()
  return nodes
    .map((node) => {
      const items = (node.items || []).filter((it) => {
        if (previewFilter.value === 'move' && !['move', 'move_rename', 'rename', 'merge_into', 'group_series'].includes(it.action)) return false
        if (previewFilter.value === 'clean' && !['trash', 'quarantine', 'rmdir_empty'].includes(it.action)) return false
        if (previewFilter.value === 'skip' && it.action !== 'skip' && !overrides.value[it.stable_key]?.exclude) return false
        if (q && !(it.name_before || '').toLowerCase().includes(q) && !(it.name_after || '').toLowerCase().includes(q)) return false
        return true
      })
      return { ...node, items }
    })
    .filter((n) => n.items.length > 0)
})

function onExecuted() {
  step.value = 'select'
  previewData.value = null
  activeTaskId.value = 0
  emit('open-records')
}

function onSSEEvent() {}

defineExpose({ openTaskInBrowser, onSSEEvent })

onMounted(() => {
  loadDir('')
})
</script>

<template>
  <div class="space-y-4">
    <!-- 3-Step Stepper Header -->
    <div class="loom-panel rounded-xl px-4 py-3 flex items-center justify-between gap-3 flex-wrap">
      <div class="flex items-center gap-2 text-xs font-medium flex-wrap">
        <button
          type="button"
          class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg transition cursor-pointer"
          :class="step === 'select' ? 'bg-accent text-accent-fg font-semibold' : 'text-ink-secondary hover:bg-subtle'"
          @click="step = 'select'"
        >
          <span class="w-4 h-4 rounded-full bg-current/15 flex items-center justify-center text-[10px]">1</span>
          <span>选择目录</span>
        </button>
        <PluginIcon icon="chevronRight" class="w-3.5 h-3.5 text-ink-muted" />
        <button
          type="button"
          :disabled="!previewData"
          class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg transition disabled:opacity-40 cursor-pointer"
          :class="step === 'preview' ? 'bg-accent text-accent-fg font-semibold' : 'text-ink-secondary hover:bg-subtle'"
          @click="previewData && (step = 'preview')"
        >
          <span class="w-4 h-4 rounded-full bg-current/15 flex items-center justify-center text-[10px]">2</span>
          <span>预览调整</span>
        </button>
        <PluginIcon icon="chevronRight" class="w-3.5 h-3.5 text-ink-muted" />
        <button
          type="button"
          :disabled="!previewData?.plan?.id"
          class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg transition disabled:opacity-40 cursor-pointer"
          :class="step === 'confirm' ? 'bg-accent text-accent-fg font-semibold' : 'text-ink-secondary hover:bg-subtle'"
          @click="previewData?.plan?.id && (step = 'confirm')"
        >
          <span class="w-4 h-4 rounded-full bg-current/15 flex items-center justify-center text-[10px]">3</span>
          <span>确认执行</span>
        </button>
      </div>

      <!-- Storage Switch: Only 115 vs Local (no CD2/115 toggle!) -->
      <div v-if="step === 'select'" class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle text-xs">
        <button
          type="button"
          class="h-7 px-3 rounded-md font-medium transition cursor-pointer"
          :class="storageKind === 'cloud115' ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="switchStorage('cloud115')"
        >
          115 网盘
        </button>
        <button
          type="button"
          class="h-7 px-3 rounded-md font-medium transition cursor-pointer"
          :class="storageKind === 'local' ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary hover:text-ink'"
          @click="switchStorage('local')"
        >
          本地存储
        </button>
      </div>
    </div>

    <!-- Step 1: Select Directory -->
    <section v-if="step === 'select'" class="loom-panel rounded-xl overflow-hidden">
      <div v-if="locateNotice" class="px-4 py-2.5 bg-amber-500/10 border-b border-amber-500/25 text-xs text-amber-800 dark:text-amber-300">
        {{ locateNotice }}
      </div>

      <!-- Breadcrumb Bar -->
      <div class="px-4 py-2.5 border-b border-subtle bg-subtle/40 flex items-center justify-between gap-2 flex-wrap text-xs">
        <div class="flex items-center gap-1.5 min-w-0 flex-wrap">
          <button
            v-if="parentRef"
            type="button"
            class="h-7 px-2 rounded-md border border-subtle bg-surface hover:border-strong text-ink-secondary inline-flex items-center gap-1 cursor-pointer"
            @click="loadDir(parentRef)"
          >
            <PluginIcon icon="arrowUp" class="w-3 h-3" />
            <span>上级</span>
          </button>
          <template v-for="(bc, idx) in breadcrumbs" :key="bc.ref">
            <PluginIcon v-if="idx > 0" icon="chevronRight" class="w-3 h-3 text-ink-muted" />
            <button type="button" class="px-1.5 py-0.5 rounded hover:bg-subtle font-medium text-ink-secondary hover:text-ink cursor-pointer" @click="loadDir(bc.ref)">
              {{ bc.name }}
            </button>
          </template>
          <span v-if="!breadcrumbs.length" class="font-mono text-ink-muted">{{ currentRef || '/' }}</span>
        </div>

        <button type="button" class="h-7 px-2.5 rounded-md border border-subtle bg-surface hover:border-strong text-ink-secondary inline-flex items-center gap-1 cursor-pointer" @click="loadDir(currentRef)">
          <PluginIcon icon="refresh" class="w-3 h-3" :class="browsing ? 'animate-spin' : ''" />
          <span>刷新</span>
        </button>
      </div>

      <div v-if="browseError" class="p-8 text-center space-y-2.5 text-xs">
        <div class="text-red-600 dark:text-red-400 font-medium">{{ browseError }}</div>
        <button v-if="storageKind === 'cloud115'" type="button" class="h-8 px-3.5 rounded-lg bg-accent text-accent-fg font-semibold cursor-pointer" @click="emit('open-config', 'p115')">
          去设置检查 115 / CD2 连接
        </button>
      </div>

      <div v-else-if="browsing" class="p-8 text-center text-xs text-ink-muted">正在加载目录列表...</div>

      <div v-else-if="!entries.length" class="p-10 text-center text-xs text-ink-muted">当前目录为空。</div>

      <div v-else class="divide-y divide-[var(--border-subtle)] max-h-[54vh] overflow-y-auto loom-scroll">
        <div
          v-for="e in entries"
          :key="e.ref || e.name"
          class="px-4 py-2.5 flex items-center justify-between gap-3 text-xs transition-colors"
          :class="[
            e.locked ? 'opacity-55 cursor-not-allowed bg-subtle/20' : e.kind === 'dir' ? 'hover:bg-subtle/40 cursor-pointer' : 'opacity-75',
            selectedDir?.ref === e.ref ? 'bg-accent/10 ring-1 ring-inset ring-accent/30' : ''
          ]"
          @click="onEntryClick(e)"
          @dblclick="onEntryDblClick(e)"
        >
          <div class="flex items-center gap-2.5 min-w-0">
            <PluginIcon :icon="e.locked ? 'lock' : e.kind === 'dir' ? 'folder' : 'file'" class="w-4 h-4 shrink-0" :class="e.locked ? 'text-amber-500' : e.kind === 'dir' ? 'text-accent' : 'text-ink-muted'" />
            <span class="truncate font-medium text-ink">{{ e.name }}</span>
            <span v-if="e.locked" class="shrink-0 px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-700 dark:text-amber-300 text-[10px] font-semibold">云锦正在处理</span>
          </div>
          <div class="flex items-center gap-2 shrink-0">
            <span v-if="e.kind !== 'dir' && e.size" class="font-mono text-ink-muted">{{ fmtBytes(e.size) }}</span>
            <button
              v-if="e.kind === 'dir' && !e.locked"
              type="button"
              class="h-6 px-2 rounded border border-subtle bg-surface hover:border-strong text-[11px] text-ink-secondary cursor-pointer"
              @click.stop="loadDir(e.ref)"
            >
              进入
            </button>
          </div>
        </div>
      </div>

      <!-- Step 1 Footer CTA -->
      <div class="px-4 py-3 border-t border-subtle bg-subtle/30 flex items-center justify-between gap-3 flex-wrap text-xs">
        <div class="min-w-0">
          <span class="text-ink-muted">已选目录：</span>
          <span class="font-semibold text-ink font-mono break-all">{{ activeTargetName }}</span>
        </div>
        <button
          type="button"
          :disabled="previewing || !activeTargetRef"
          class="h-9 px-4 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg font-semibold inline-flex items-center gap-1.5 disabled:opacity-45 cursor-pointer"
          @click="generatePreview(false)"
        >
          <PluginIcon icon="eye" class="w-4 h-4" />
          <span>{{ previewing ? '正在生成预览...' : '下一步：生成预览' }}</span>
        </button>
      </div>
    </section>

    <!-- Step 2: Preview & Fine-Tune -->
    <section v-else-if="step === 'preview' && previewData" class="space-y-3">
      <div class="loom-panel rounded-xl px-4 py-3 flex items-center justify-between gap-3 flex-wrap text-xs">
        <div class="flex items-center gap-2 flex-wrap">
          <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
            <button
              v-for="f in [{ v: 'all', l: '全部' }, { v: 'move', l: '移动' }, { v: 'clean', l: '清理' }, { v: 'skip', l: '不动' }]"
              :key="f.v"
              type="button"
              class="h-7 px-2.5 rounded-md font-medium cursor-pointer"
              :class="previewFilter === f.v ? 'bg-surface text-accent font-semibold shadow-sm' : 'text-ink-secondary'"
              @click="previewFilter = f.v"
            >
              {{ f.l }}
            </button>
          </div>
          <input v-model="previewQuery" placeholder="搜索文件名..." class="h-8 px-3 rounded-lg border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent w-44" />
        </div>
        <div class="flex items-center gap-2">
          <span v-if="previewData.plan?.id" class="text-ink-muted">草稿 #{{ previewData.plan.id.slice(0, 8) }} 已自动保存</span>
          <button type="button" :disabled="previewing" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface hover:border-strong text-ink-secondary inline-flex items-center gap-1 cursor-pointer" @click="generatePreview(true)">
            <PluginIcon icon="refresh" class="w-3.5 h-3.5" :class="previewing ? 'animate-spin' : ''" />
            <span>重新扫描</span>
          </button>
        </div>
      </div>

      <div v-if="!filteredTree.length" class="loom-panel rounded-xl p-10 text-center text-xs text-ink-muted">
        当前筛选条件下没有需要调整的文件项。
      </div>

      <div v-else class="space-y-2.5">
        <div v-for="node in filteredTree" :key="node.target_dir" class="loom-panel rounded-xl overflow-hidden">
          <button
            type="button"
            class="w-full px-4 py-2.5 bg-subtle/40 border-b border-subtle flex items-center justify-between gap-2 text-xs font-semibold text-ink cursor-pointer"
            @click="expandedGroups[node.target_dir] = !expandedGroups[node.target_dir]"
          >
            <div class="flex items-center gap-2 min-w-0">
              <PluginIcon :icon="expandedGroups[node.target_dir] ? 'chevronDown' : 'chevronRight'" class="w-3.5 h-3.5 text-ink-muted" />
              <PluginIcon icon="folder" class="w-4 h-4 text-accent" />
              <span class="truncate font-mono">{{ node.target_dir }}</span>
            </div>
            <span class="text-ink-muted font-mono shrink-0">{{ node.items.length }} 项</span>
          </button>

          <div v-if="expandedGroups[node.target_dir]" class="divide-y divide-[var(--border-subtle)] text-xs">
            <div v-for="it in node.items" :key="it.stable_key" class="px-4 py-2.5 flex flex-col gap-2">
              <div class="flex items-center justify-between gap-3 flex-wrap">
                <div class="min-w-0 flex-1">
                  <div class="font-medium text-ink truncate" :class="overrides[it.stable_key]?.exclude ? 'line-through opacity-50' : ''">{{ it.name_before }}</div>
                  <div class="text-ink-muted font-mono truncate mt-0.5">→ {{ it.name_after || it.name_before }}</div>
                </div>
                <div class="flex items-center gap-1.5 shrink-0">
                  <span class="px-2 py-0.5 rounded-full text-[11px] font-medium" :class="it.action === 'trash' || it.action === 'quarantine' ? 'bg-amber-500/15 text-amber-700' : it.action === 'skip' ? 'bg-subtle text-ink-muted' : 'bg-accent/10 text-accent'">
                    {{ it.action === 'trash' ? '回收站' : it.action === 'quarantine' ? '待核对' : it.action === 'rmdir_empty' ? '清理空目录' : it.action === 'skip' ? '不动' : '整理' }}
                  </span>
                  <button type="button" class="h-7 px-2 rounded-md border border-subtle bg-surface hover:border-strong text-ink-secondary cursor-pointer" @click="startEdit(it, node.target_dir)">改路径/改名</button>
                  <button type="button" :disabled="applyingOverride" class="h-7 px-2 rounded-md border border-subtle bg-surface hover:border-strong text-ink-muted cursor-pointer" @click="toggleExclude(it)">
                    {{ overrides[it.stable_key]?.exclude ? '恢复' : '不动这项' }}
                  </button>
                </div>
              </div>

              <div v-if="editingKey === it.stable_key" class="grid grid-cols-1 sm:grid-cols-3 gap-2 pt-1">
                <input v-model="editTarget" placeholder="目标子目录" class="h-8 px-2.5 rounded-lg border border-subtle bg-subtle/60 font-mono" />
                <input v-model="editName" placeholder="目标文件名" class="h-8 px-2.5 rounded-lg border border-subtle bg-subtle/60 font-mono" />
                <div class="flex items-center gap-1.5">
                  <button type="button" class="h-8 px-3 rounded-lg bg-accent text-accent-fg font-semibold cursor-pointer" @click="commitEdit(it)">应用</button>
                  <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface cursor-pointer" @click="editingKey = ''">取消</button>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- Step 2 Footer -->
      <div class="loom-panel rounded-xl px-4 py-3 flex items-center justify-between gap-3">
        <button type="button" class="h-9 px-4 rounded-xl border border-subtle bg-surface hover:border-strong text-xs font-semibold text-ink-secondary cursor-pointer" @click="step = 'select'">
          上一步：重选目录
        </button>
        <button
          type="button"
          :disabled="!previewData.plan?.operations?.length"
          class="h-10 px-5 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg text-sm font-semibold disabled:opacity-40 cursor-pointer"
          @click="step = 'confirm'"
        >
          下一步：确认执行 ({{ previewData.plan?.operations?.length || 0 }} 项)
        </button>
      </div>
    </section>

    <!-- Step 3: Confirm & Execute (Unified ConfirmRunPanel) -->
    <ConfirmRunPanel
      v-else-if="step === 'confirm' && previewData?.plan"
      :plan="previewData.plan"
      :loom-task-id="activeTaskId"
      @toast="(m, t) => emit('toast', m, t)"
      @back="step = 'preview'"
      @executed="onExecuted"
    />
  </div>
</template>
