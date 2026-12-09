<script setup>
import { ref, onMounted, onUnmounted } from 'vue'
import { api } from './api'
import OverviewView from './components/OverviewView.vue'
import SourcesView from './components/SourcesView.vue'
import RulesView from './components/RulesView.vue'
import PlansView from './components/PlansView.vue'
import RunsView from './components/RunsView.vue'
import HistoryView from './components/HistoryView.vue'
import SettingsView from './components/SettingsView.vue'

const NAV_ITEMS = [
  { key: 'overview', label: '总览' },
  { key: 'sources', label: '来源' },
  { key: 'rules', label: '规则' },
  { key: 'plans', label: '计划' },
  { key: 'runs', label: '运行' },
  { key: 'history', label: '历史' },
  { key: 'settings', label: '设置' }
]

const tab = ref('overview')
const overview = ref({})
const selectedPlanId = ref('')
const selectedRunId = ref('')
const sseStatus = ref('connecting')
const dark = ref(false)
const toasts = ref([])
const runsRef = ref(null)

let es = null
let reconnectTimer = null
let backoffMs = 1500

function pushToast(message, type = 'success') {
  const id = Date.now() + Math.random()
  toasts.value.push({ id, message, type })
  if (type === 'success') {
    setTimeout(() => dismissToast(id), 3000)
  }
}

function dismissToast(id) {
  toasts.value = toasts.value.filter((t) => t.id !== id)
}

async function loadOverview() {
  try {
    overview.value = await api('/api/v1/overview')
  } catch {
    // non-fatal
  }
}

function connectSSE() {
  if (es) es.close()
  sseStatus.value = 'connecting'
  es = new EventSource('/api/v1/events')
  es.onopen = () => {
    sseStatus.value = 'connected'
    backoffMs = 1500
    loadOverview()
  }
  es.onmessage = () => loadOverview()
  for (const evName of ['run.started', 'run.progress', 'run.paused', 'run.finished', 'handoff.consumed', 'p115.circuit']) {
    es.addEventListener(evName, () => {
      loadOverview()
      if (tab.value === 'runs' && runsRef.value) runsRef.value.refresh()
    })
  }
  es.onerror = () => {
    sseStatus.value = 'reconnecting'
    es.close()
    clearTimeout(reconnectTimer)
    reconnectTimer = setTimeout(() => {
      backoffMs = Math.min(15000, Math.round(backoffMs * 1.6))
      connectSSE()
    }, backoffMs)
  }
}

function toggleTheme() {
  dark.value = !dark.value
  document.documentElement.classList.toggle('dark', dark.value)
  localStorage.setItem('sorter-theme', dark.value ? 'dark' : 'light')
}

function openPlan(id) {
  selectedPlanId.value = id
  tab.value = 'plans'
}

function openRun(id) {
  selectedRunId.value = id
  tab.value = 'runs'
}

async function pollHandoffNow() {
  try {
    const res = await api('/api/v1/handoff/poll', { method: 'POST' })
    pushToast(`交接对账完成：新处理 ${res.count} 条 Manifest`)
    await loadOverview()
  } catch (e) {
    pushToast(e.message, 'error')
  }
}

onMounted(() => {
  dark.value = localStorage.getItem('sorter-theme') === 'dark'
  document.documentElement.classList.toggle('dark', dark.value)
  loadOverview()
  connectSSE()
})

onUnmounted(() => {
  if (es) es.close()
  clearTimeout(reconnectTimer)
})
</script>

<template>
  <div class="min-h-screen flex bg-canvas text-ink">
    <!-- Desktop Sidebar (256px, Swiss Style matching Loom family) -->
    <aside class="hidden md:flex md:w-64 shrink-0 flex-col border-r border-subtle bg-surface">
      <div class="h-14 px-5 flex items-center justify-between border-b border-subtle">
        <div>
          <div class="text-sm font-bold tracking-tight text-ink">Loom Sorter</div>
          <div class="text-[11px] text-ink-muted">声明式媒体整理 · Dry-run 优先</div>
        </div>
      </div>
      <nav class="p-3 space-y-1 flex-1">
        <button
          v-for="item in NAV_ITEMS"
          :key="item.key"
          type="button"
          class="w-full h-9 px-3 rounded-lg text-left text-sm font-medium flex items-center justify-between transition-colors"
          :class="tab === item.key ? 'bg-accent/10 text-accent font-semibold' : 'text-ink-secondary hover:bg-subtle hover:text-ink'"
          @click="tab = item.key"
        >
          <span>{{ item.label }}</span>
          <span v-if="item.key === 'plans' && overview.pending_plans > 0" class="px-1.5 py-0.5 rounded-full bg-accent text-white text-[10px]">{{ overview.pending_plans }}</span>
        </button>
      </nav>
      <div class="p-3 border-t border-subtle text-[11px] text-ink-muted flex items-center justify-between">
        <span>SSE: {{ sseStatus === 'connected' ? '已连接' : '重连中' }}</span>
        <button type="button" class="text-ink-secondary hover:text-ink" @click="toggleTheme">{{ dark ? '浅色' : '暗夜' }}</button>
      </div>
    </aside>

    <!-- Main Column -->
    <div class="flex-1 min-w-0 flex flex-col">
      <!-- Sticky Top Bar -->
      <header class="h-14 sticky top-0 z-30 border-b border-subtle bg-surface/90 backdrop-blur px-4 md:px-6 flex items-center justify-between gap-3">
        <div class="flex items-center gap-2.5">
          <span class="font-semibold text-sm text-ink">{{ NAV_ITEMS.find(n => n.key === tab)?.label }}</span>
          <span v-if="overview.p115_risk?.circuit === 'open'" class="px-2 py-0.5 rounded-full bg-red-500/15 text-red-600 text-xs font-semibold">
            115 熔断保护中
          </span>
          <span v-if="overview.loom_status?.p115?.circuit === 'open'" class="px-2 py-0.5 rounded-full bg-amber-500/15 text-amber-700 text-xs font-semibold">
            上游 Loom 115 熔断
          </span>
          <span v-if="sseStatus !== 'connected'" class="px-2 py-0.5 rounded-full bg-amber-500/15 text-amber-700 text-xs">
            重新连接中...
          </span>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="md:hidden h-8 px-2.5 rounded-lg border border-subtle text-xs" @click="toggleTheme">{{ dark ? '浅色' : '暗夜' }}</button>
          <button type="button" class="h-8 px-3 rounded-lg border border-subtle text-xs hover:border-strong" @click="loadOverview">刷新状态</button>
        </div>
      </header>

      <!-- Workspace Content -->
      <main class="flex-1 p-4 md:p-6 pb-20 md:pb-6 max-w-7xl w-full mx-auto">
        <OverviewView v-if="tab === 'overview'" :overview="overview" @nav="tab = $event" @open-plan="openPlan" @open-run="openRun" @poll-handoff="pollHandoffNow" />
        <SourcesView v-else-if="tab === 'sources'" @toast="pushToast" @plan-created="openPlan" @open-plan="openPlan" />
        <RulesView v-else-if="tab === 'rules'" @toast="pushToast" />
        <PlansView v-else-if="tab === 'plans'" :selected-plan-id="selectedPlanId" @toast="pushToast" @run-started="tab = 'runs'" />
        <RunsView v-else-if="tab === 'runs'" ref="runsRef" :selected-run-id="selectedRunId" @toast="pushToast" @open-plan="openPlan" />
        <HistoryView v-else-if="tab === 'history'" @toast="pushToast" @open-plan="openPlan" />
        <SettingsView v-else-if="tab === 'settings'" @toast="pushToast" />
      </main>
    </div>

    <!-- Mobile Bottom Nav -->
    <nav class="md:hidden fixed bottom-0 inset-x-0 z-30 h-14 border-t border-subtle bg-surface flex items-center justify-around px-1">
      <button
        v-for="item in NAV_ITEMS"
        :key="item.key"
        type="button"
        class="px-2 py-1 text-[11px] font-medium rounded"
        :class="tab === item.key ? 'text-accent font-semibold' : 'text-ink-muted'"
        @click="tab = item.key"
      >
        {{ item.label }}
      </button>
    </nav>

    <!-- Toasts (Success auto-dismiss 3s; Error sticky until closed) -->
    <div class="fixed bottom-16 md:bottom-5 right-4 z-50 space-y-2 max-w-sm">
      <div
        v-for="t in toasts"
        :key="t.id"
        class="px-3.5 py-2.5 rounded-xl shadow-lg border text-xs flex items-center justify-between gap-3"
        :class="t.type === 'error' ? 'bg-red-600 text-white border-red-700' : 'bg-surface text-ink border-subtle'"
      >
        <span>{{ t.message }}</span>
        <button type="button" class="opacity-75 hover:opacity-100 shrink-0" @click="dismissToast(t.id)">✕</button>
      </div>
    </div>
  </div>
</template>
