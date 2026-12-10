<script setup>
import { ref, onMounted, onUnmounted } from 'vue'
import { api } from './api'
import LoomIcon from './components/LoomIcon.vue'
import WorkbenchView from './components/WorkbenchView.vue'
import PluginHubView from './components/PluginHubView.vue'
import RecordsView from './components/RecordsView.vue'

const NAV_ITEMS = [
  { key: 'workbench', label: '工作台', icon: 'workbench' },
  { key: 'plugins', label: '插件中心', icon: 'plugins' },
  { key: 'records', label: '记录与撤销', icon: 'records' }
]

const tab = ref('workbench')
const overview = ref({})
const activeRun = ref(null)
const sseStatus = ref('connecting')
const dark = ref(false)
const toasts = ref([])
const workbenchRef = ref(null)
const pluginHubRef = ref(null)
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
    const runs = overview.value?.recent_runs || []
    const running = runs.find((r) => r.status === 'running' || r.status === 'paused')
    activeRun.value = running || null
  } catch {
    // non-fatal
  }
}

async function controlRun(action) {
  if (!activeRun.value) return
  try {
    await api(`/api/v1/runs/${activeRun.value.id}/${action}`, { method: 'POST' })
    await loadOverview()
  } catch (e) {
    pushToast(e.message, 'error')
  }
}

function switchTab(next) {
  tab.value = next
  if (next === 'plugins') {
    pluginHubRef.value?.resetSubView?.()
  }
}

function openConnectionConfig(pluginId) {
  tab.value = 'plugins'
  setTimeout(() => {
    pluginHubRef.value?.resetSubView?.()
    pluginHubRef.value?.openConfig?.(pluginId)
  }, 0)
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
      if (evName === 'loom.bridge' && payload?.data?.event === 'task_done' && payload?.data?.title) {
        pushToast(`Loom 已完成：${payload.data.title}，已加入待整理列表`)
      }
      workbenchRef.value?.onSSEEvent?.(evName, payload)
      pluginHubRef.value?.onSSEEvent?.(evName, payload)
      if (tab.value === 'records') {
        recordsRef.value?.refresh?.()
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
    <!-- Desktop Sidebar Rail -->
    <aside class="hidden md:flex md:w-56 shrink-0 flex-col border-r border-subtle bg-canvas">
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
          class="w-full h-9 px-3 rounded-lg text-left text-sm font-medium flex items-center justify-between transition-colors cursor-pointer"
          :class="tab === item.key ? 'bg-accent/10 text-accent font-semibold' : 'text-ink-secondary hover:bg-subtle hover:text-ink'"
          @click="switchTab(item.key)"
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

      <!-- Telemetry Footer -->
      <div class="p-3 border-t border-subtle space-y-2 text-xs">
        <div class="flex items-center justify-between text-ink-muted">
          <span class="flex items-center gap-1.5">
            <span class="w-2 h-2 rounded-full" :class="overview.cd2_connected ? 'bg-emerald-500' : 'bg-slate-400'" />
            <span>{{ overview.cd2_connected ? 'CD2 已连接' : 'CD2 未连接' }}</span>
          </span>
          <span class="text-[11px] text-ink-muted">
            {{ overview.loom_link?.enabled ? 'Loom 已互连' : overview.loom_bridge?.available ? 'Loom 已联动' : '未连 Loom' }}
          </span>
        </div>
        <div class="flex items-center justify-between text-ink-muted">
          <span class="flex items-center gap-1.5">
            <span class="w-2 h-2 rounded-full" :class="sseStatus === 'connected' ? 'bg-emerald-500' : 'bg-amber-500'" />
            <span>{{ sseStatus === 'connected' ? '实时在线' : '重连中' }}</span>
          </span>
          <button
            type="button"
            class="h-7 px-2 rounded-md border border-subtle bg-surface text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1 transition-colors cursor-pointer"
            :aria-label="dark ? '切换浅色主题' : '切换暗夜主题'"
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
        <div class="flex items-center gap-2 min-w-0">
          <span class="font-semibold text-[15px] tracking-tight text-ink truncate">
            {{ NAV_ITEMS.find(n => n.key === tab)?.label }}
          </span>
          <button
            type="button"
            class="hidden sm:inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-full text-xs font-medium transition-colors cursor-pointer"
            :class="overview.cd2_connected ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-400 hover:bg-emerald-500/20' : 'bg-subtle text-ink-muted hover:text-ink'"
            @click="openConnectionConfig('cd2_conn')"
          >
            <span class="w-1.5 h-1.5 rounded-full" :class="overview.cd2_connected ? 'bg-emerald-500' : 'bg-slate-400'" />
            <span>{{ overview.cd2_connected ? 'CD2 缓存在线' : '接入 CD2' }}</span>
          </button>
          <button
            v-if="overview.p115_connected"
            type="button"
            class="hidden sm:inline-flex items-center gap-1 px-2.5 py-0.5 rounded-full text-xs font-medium transition-colors cursor-pointer"
            :class="overview.p115_risk?.circuit === 'open' || overview.loom_bridge?.circuit_open ? 'bg-red-500/10 text-red-600' : 'bg-accent/10 text-accent hover:bg-accent/15'"
            @click="openConnectionConfig('p115_conn')"
          >
            <span v-if="overview.p115_risk?.circuit === 'open' || overview.loom_bridge?.circuit_open">115 保护冷却中</span>
            <span v-else class="num-tabular">115 安全余量 {{ overview.p115_risk?.hour_used || 0 }}/{{ overview.p115_risk?.hour_limit || 200 }}</span>
          </button>
        </div>

        <div class="flex items-center gap-2 shrink-0">
          <a
            v-if="overview.loom_link?.enabled && overview.loom_link?.loom_url"
            :href="overview.loom_link.loom_url"
            target="_blank"
            rel="noopener"
            class="h-8 px-2.5 rounded-lg border border-accent/35 bg-accent/5 text-xs font-medium text-accent hover:bg-accent/10 flex items-center gap-1 transition-colors"
          >
            <LoomIcon name="link" :size="13" />
            <span>打开 Loom ↗</span>
          </a>
          <button
            type="button"
            class="md:hidden h-8 w-8 rounded-lg border border-subtle bg-surface flex items-center justify-center text-ink-secondary cursor-pointer"
            :aria-label="dark ? '切换浅色主题' : '切换暗夜主题'"
            @click="toggleTheme"
          >
            <LoomIcon :name="dark ? 'sun' : 'moon'" :size="15" />
          </button>
          <button
            type="button"
            class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink hover:border-strong flex items-center gap-1.5 transition-colors cursor-pointer"
            @click="loadOverview"
          >
            <LoomIcon name="refresh" :size="13" />
            <span>刷新</span>
          </button>
        </div>
      </header>

      <!-- Workspace Content -->
      <main class="flex-1 p-3 md:p-5 pb-20 md:pb-6 w-full max-w-[1440px] mx-auto space-y-4">
        <!-- Global Active Run Progress Bar -->
        <section
          v-if="activeRun && (activeRun.status === 'running' || activeRun.status === 'paused')"
          class="loom-panel rounded-xl px-4 py-3 flex flex-wrap items-center justify-between gap-3 border-accent/35 bg-accent/5"
        >
          <div class="flex items-center gap-3 flex-1 min-w-[240px]">
            <span
              class="px-2 py-0.5 rounded-full text-xs font-semibold"
              :class="activeRun.status === 'running' ? 'bg-accent text-white' : 'bg-amber-500/15 text-amber-600'"
            >
              {{ activeRun.status === 'running' ? '正在整理' : '已暂停' }}
            </span>
            <div class="flex-1 max-w-md">
              <div class="h-2 rounded-full bg-subtle overflow-hidden">
                <div
                  class="h-full bg-accent transition-all"
                  :style="{
                    width: `${activeRun.counters?.total ? Math.round(((activeRun.counters.applied + activeRun.counters.failed + activeRun.counters.skipped) / activeRun.counters.total) * 100) : 0}%`
                  }"
                />
              </div>
              <div class="text-[11px] text-ink-muted font-mono num-tabular mt-1">
                成功 {{ activeRun.counters?.applied || 0 }} / 失败 {{ activeRun.counters?.failed || 0 }} / 共 {{ activeRun.counters?.total || 0 }}
              </div>
            </div>
          </div>
          <div class="flex items-center gap-1.5">
            <button v-if="activeRun.status === 'running'" type="button" class="h-7 px-2.5 rounded-md border border-subtle bg-surface text-xs cursor-pointer" @click="controlRun('pause')">暂停</button>
            <button v-if="activeRun.status === 'paused'" type="button" class="h-7 px-2.5 rounded-md bg-accent text-white text-xs cursor-pointer" @click="controlRun('resume')">继续</button>
            <button type="button" class="h-7 px-2.5 rounded-md border border-red-500/40 bg-surface text-red-600 text-xs cursor-pointer" @click="controlRun('abort')">停止</button>
          </div>
        </section>

        <WorkbenchView
          v-if="tab === 'workbench'"
          ref="workbenchRef"
          :overview="overview"
          @toast="pushToast"
          @refresh-overview="loadOverview"
          @open-records="switchTab('records')"
          @open-config="openConnectionConfig"
        />
        <PluginHubView
          v-else-if="tab === 'plugins'"
          ref="pluginHubRef"
          :overview="overview"
          @toast="pushToast"
          @refresh-overview="loadOverview"
          @open-records="switchTab('records')"
          @open-workbench="switchTab('workbench')"
        />
        <RecordsView v-else-if="tab === 'records'" ref="recordsRef" @toast="pushToast" @refresh-overview="loadOverview" />
      </main>
    </div>

    <!-- Mobile Bottom Nav (3 clean tabs) -->
    <nav class="md:hidden fixed bottom-0 inset-x-0 z-30 h-14 border-t border-subtle bg-surface flex items-center justify-around px-1">
      <button
        v-for="item in NAV_ITEMS"
        :key="item.key"
        type="button"
        class="flex flex-col items-center justify-center gap-0.5 px-3 py-1 text-[11px] font-medium rounded-md cursor-pointer"
        :class="tab === item.key ? 'text-accent font-semibold' : 'text-ink-muted'"
        @click="switchTab(item.key)"
      >
        <LoomIcon :name="item.icon" :size="17" />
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
        <button type="button" class="opacity-75 hover:opacity-100 shrink-0 cursor-pointer" aria-label="关闭提示" @click="dismissToast(t.id)">
          <LoomIcon name="close" :size="14" />
        </button>
      </div>
    </div>
  </div>
</template>
