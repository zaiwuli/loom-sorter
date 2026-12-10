<script setup>
import { ref, onMounted, onUnmounted } from 'vue'
import { api } from './api'
import LoomIcon from './components/LoomIcon.vue'
import WorkbenchView from './components/WorkbenchView.vue'
import RulesView from './components/RulesView.vue'
import RecordsView from './components/RecordsView.vue'
import SettingsView from './components/SettingsView.vue'

const NAV_ITEMS = [
  { key: 'workbench', label: '工作台', icon: 'workbench' },
  { key: 'rules', label: '规则', icon: 'rules' },
  { key: 'records', label: '记录与回收站', icon: 'records' },
  { key: 'settings', label: '设置', icon: 'settings' }
]

const tab = ref('workbench')
const overview = ref({})
const sseStatus = ref('connecting')
const dark = ref(false)
const toasts = ref([])
const workbenchRef = ref(null)
const recordsRef = ref(null)

let es = null
let reconnectTimer = null
let backoffMs = 1500

function pushToast(message, type = 'success') {
  const id = Date.now() + Math.random()
  toasts.value.push({ id, message, type })
  if (type === 'success') {
    setTimeout(() => dismissToast(id), 3200)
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
  for (const evName of ['run.started', 'run.progress', 'run.paused', 'run.finished', 'handoff.consumed', 'p115.circuit', 'loom.bridge']) {
    es.addEventListener(evName, (evt) => {
      let payload = null
      try { payload = JSON.parse(evt.data) } catch {}
      loadOverview()
      if (workbenchRef.value && workbenchRef.value.onSSEEvent) {
        workbenchRef.value.onSSEEvent(evName, payload)
      }
      if (tab.value === 'records' && recordsRef.value && recordsRef.value.refresh) {
        recordsRef.value.refresh()
      }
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

function applyTheme(isDark) {
  dark.value = isDark
  const mode = isDark ? 'dark' : 'light'
  document.documentElement.setAttribute('data-theme', mode)
  localStorage.setItem('sorter-theme', mode)
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', isDark ? '#0B0F17' : '#F8FAFC')
}

function toggleTheme() {
  applyTheme(!dark.value)
}

onMounted(() => {
  const saved = localStorage.getItem('sorter-theme')
  const preferDark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches
  applyTheme(saved ? saved === 'dark' : preferDark)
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
    <!-- Desktop Sidebar Rail (240px, Swiss Style aligned with Loom DESIGN.md) -->
    <aside class="hidden md:flex md:w-60 shrink-0 flex-col border-r border-subtle bg-canvas">
      <div class="h-14 px-4 flex items-center gap-2.5 border-b border-subtle">
        <div class="w-8 h-8 rounded-lg bg-accent/10 text-accent flex items-center justify-center">
          <LoomIcon name="brand" :size="18" />
        </div>
        <div class="min-w-0">
          <div class="text-sm font-semibold tracking-tight text-ink leading-tight">Loom Sorter</div>
          <div class="text-[11px] text-ink-muted truncate">媒体整理工作台</div>
        </div>
      </div>

      <nav class="p-2.5 space-y-1 flex-1" aria-label="主导航">
        <button
          v-for="item in NAV_ITEMS"
          :key="item.key"
          type="button"
          class="w-full h-9 px-3 rounded-lg text-left text-sm font-medium flex items-center justify-between transition-colors"
          :class="tab === item.key ? 'bg-accent/10 text-accent font-semibold' : 'text-ink-secondary hover:bg-subtle hover:text-ink'"
          @click="tab = item.key"
        >
          <span class="flex items-center gap-2.5 min-w-0">
            <LoomIcon :name="item.icon" :size="16" />
            <span class="truncate">{{ item.label }}</span>
          </span>
          <span
            v-if="item.key === 'records' && overview.pending_plans > 0"
            class="px-1.5 py-0.5 rounded-full bg-accent text-white text-[11px] num-tabular"
          >
            {{ overview.pending_plans }}
          </span>
        </button>
      </nav>

      <!-- Bridge & Telemetry Footer -->
      <div class="p-3 border-t border-subtle space-y-2 text-xs">
        <div class="flex items-center justify-between text-ink-muted">
          <span class="flex items-center gap-1.5">
            <span
              class="w-2 h-2 rounded-full"
              :class="overview.loom_bridge?.available ? 'bg-emerald-500' : 'bg-slate-400'"
            />
            <span>{{ overview.loom_bridge?.available ? 'Loom 桥接在线' : '独立运行模式' }}</span>
          </span>
          <span class="font-mono text-[11px] num-tabular">v{{ overview.ruleset_ver || 1 }}</span>
        </div>
        <div class="flex items-center justify-between text-ink-muted">
          <span class="flex items-center gap-1.5">
            <span
              class="w-2 h-2 rounded-full"
              :class="sseStatus === 'connected' ? 'bg-emerald-500' : 'bg-amber-500'"
            />
            <span>{{ sseStatus === 'connected' ? '实时连接' : '重连中' }}</span>
          </span>
          <button
            type="button"
            class="h-7 px-2 rounded-md border border-subtle bg-surface text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1 transition-colors"
            :aria-label="dark ? '切换浅色主题' : '切换暗夜主题'"
            :title="dark ? '切换浅色主题' : '切换暗夜主题'"
            @click="toggleTheme"
          >
            <LoomIcon :name="dark ? 'sun' : 'moon'" :size="13" />
            <span>{{ dark ? '浅色' : '暗夜' }}</span>
          </button>
        </div>
      </div>
    </aside>

    <!-- Main Column -->
    <div class="flex-1 min-w-0 flex flex-col">
      <!-- Lean Sticky Top Bar -->
      <header class="h-12 sticky top-0 z-30 border-b border-subtle bg-surface/95 backdrop-blur px-4 flex items-center justify-between gap-3">
        <div class="flex items-center gap-2.5 min-w-0">
          <span class="font-semibold text-[15px] tracking-tight text-ink truncate">
            {{ NAV_ITEMS.find(n => n.key === tab)?.label }}
          </span>
          <span
            v-if="overview.p115_connected"
            class="hidden sm:inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 text-xs font-medium"
          >
            115 {{ overview.p115_source === 'loom_bridge' ? '热同步' : '已连接' }}
          </span>
          <span
            v-if="overview.p115_risk?.circuit === 'open' || overview.loom_bridge?.circuit_open"
            class="px-2 py-0.5 rounded-full bg-red-500/10 text-red-600 text-xs font-semibold"
          >
            115 熔断保护中
          </span>
          <span
            v-if="overview.loom_bridge?.active_task_count > 0"
            class="hidden sm:inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-sky-500/10 text-sky-600 text-xs font-medium num-tabular"
          >
            <LoomIcon name="lock" :size="12" />
            Loom 活跃任务 {{ overview.loom_bridge.active_task_count }}
          </span>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          <button
            type="button"
            class="md:hidden h-8 w-8 rounded-lg border border-subtle bg-surface flex items-center justify-center text-ink-secondary"
            :aria-label="dark ? '切换浅色主题' : '切换暗夜主题'"
            @click="toggleTheme"
          >
            <LoomIcon :name="dark ? 'sun' : 'moon'" :size="15" />
          </button>
          <button
            type="button"
            class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1.5 transition-colors"
            @click="loadOverview"
          >
            <LoomIcon name="refresh" :size="13" />
            <span>刷新</span>
          </button>
        </div>
      </header>

      <!-- Workspace Content -->
      <main class="flex-1 p-3 md:p-4 pb-20 md:pb-5 w-full max-w-[1600px] mx-auto">
        <WorkbenchView
          v-if="tab === 'workbench'"
          ref="workbenchRef"
          :overview="overview"
          @toast="pushToast"
          @refresh-overview="loadOverview"
          @open-records="tab = 'records'"
          @open-settings="tab = 'settings'"
        />
        <RulesView v-else-if="tab === 'rules'" @toast="pushToast" />
        <RecordsView v-else-if="tab === 'records'" ref="recordsRef" @toast="pushToast" @refresh-overview="loadOverview" />
        <SettingsView v-else-if="tab === 'settings'" @toast="pushToast" @refresh-overview="loadOverview" />
      </main>
    </div>

    <!-- Mobile Bottom Nav (4 converged tabs) -->
    <nav class="md:hidden fixed bottom-0 inset-x-0 z-30 h-14 border-t border-subtle bg-surface flex items-center justify-around px-1">
      <button
        v-for="item in NAV_ITEMS"
        :key="item.key"
        type="button"
        class="flex flex-col items-center justify-center gap-0.5 px-2.5 py-1 text-[11px] font-medium rounded-md"
        :class="tab === item.key ? 'text-accent font-semibold' : 'text-ink-muted'"
        @click="tab = item.key"
      >
        <LoomIcon :name="item.icon" :size="16" />
        <span>{{ item.label }}</span>
      </button>
    </nav>

    <!-- Toasts -->
    <div class="fixed bottom-16 md:bottom-5 right-4 z-50 space-y-2 max-w-sm">
      <div
        v-for="t in toasts"
        :key="t.id"
        class="loom-toast px-3.5 py-2.5 rounded-xl border text-xs flex items-center justify-between gap-3"
        :class="t.type === 'error' ? 'bg-red-600 text-white border-red-700' : 'bg-surface text-ink border-subtle'"
      >
        <span>{{ t.message }}</span>
        <button type="button" class="opacity-75 hover:opacity-100 shrink-0" aria-label="关闭提示" @click="dismissToast(t.id)">
          <LoomIcon name="close" :size="14" />
        </button>
      </div>
    </div>
  </div>
</template>
