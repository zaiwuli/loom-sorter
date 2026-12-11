<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { api } from './api'
import LoomMark from './components/LoomMark.vue'
import PluginIcon from './components/PluginIcon.vue'
import InboxView from './components/InboxView.vue'
import WorkbenchView from './components/WorkbenchView.vue'
import RulesView from './components/RulesView.vue'
import PluginHubView from './components/PluginHubView.vue'
import RecordsView from './components/RecordsView.vue'

const TAB_TITLES = {
  inbox: '待整理',
  workbench: '整理台',
  rules: '规则',
  records: '记录',
  settings: '设置'
}

const NAV_GROUPS = [
  {
    title: '整理',
    items: [
      { id: 'inbox', label: '待整理', icon: 'inbox' },
      { id: 'workbench', label: '整理台', icon: 'workbench' },
      { id: 'rules', label: '规则', icon: 'rules' }
    ]
  },
  {
    title: '系统',
    items: [
      { id: 'records', label: '记录', icon: 'records' },
      { id: 'settings', label: '设置', icon: 'settings' }
    ]
  }
]

const MOBILE_NAV = [
  { id: 'inbox', label: '待整理', icon: 'inbox' },
  { id: 'workbench', label: '整理台', icon: 'workbench' },
  { id: 'rules', label: '规则', icon: 'rules' },
  { id: 'records', label: '记录', icon: 'records' },
  { id: 'settings', label: '设置', icon: 'settings' }
]

const tab = ref('inbox')
const settingsSubTitle = ref('')
const overview = ref({})
const loadError = ref('')
const activeRun = ref(null)
const sseStatus = ref('connecting')
const theme = ref('light')
const toastMsg = ref('')

const inboxRef = ref(null)
const workbenchRef = ref(null)
const settingsRef = ref(null)
const recordsRef = ref(null)

let es = null
let reconnectTimer = null
let backoffMs = 1500
let toastTimer = null

const is115Online = computed(() => !!(overview.value?.cd2_connected || overview.value?.p115_connected))
const isLoomLinked = computed(() => {
  const mode = overview.value?.loom_link_mode
  if (mode) return mode !== 'none'
  return !!(overview.value?.loom_link?.enabled || overview.value?.loom_bridge?.available)
})

const riskAlert = computed(() => {
  const r = overview.value?.p115_risk
  if (!r) return null
  if (r.circuit_open) {
    return { level: 'danger', text: '115 风控冷却中' }
  }
  const hourPct = r.hour_limit > 0 ? r.hour_used / r.hour_limit : 0
  const dayPct = r.day_limit > 0 ? r.day_used / r.day_limit : 0
  if (hourPct >= 0.8 || dayPct >= 0.8) {
    return { level: 'warn', text: `115 预算 ${r.hour_used}/${r.hour_limit}` }
  }
  return null
})

function pushToast(message, type = 'success') {
  if (!message) return
  toastMsg.value = type === 'error' && !String(message).startsWith('失败：') ? `失败：${message}` : String(message)
  if (toastTimer) clearTimeout(toastTimer)
  toastTimer = setTimeout(() => {
    toastMsg.value = ''
    toastTimer = null
  }, 3400)
}

async function loadOverview() {
  try {
    loadError.value = ''
    overview.value = await api('/api/v1/overview')
    const runs = overview.value?.recent_runs || []
    activeRun.value = runs.find((r) => r.status === 'running' || r.status === 'paused') || null
  } catch (e) {
    loadError.value = e.message || '加载服务状态失败，请点击重试'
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
  if (next !== 'settings') {
    settingsSubTitle.value = ''
  } else {
    settingsRef.value?.resetSubView?.()
  }
  try {
    history.replaceState(null, '', `#${next}`)
  } catch {}
}

function openConnectionConfig(pluginId) {
  tab.value = 'settings'
  setTimeout(() => {
    settingsRef.value?.resetSubView?.()
    settingsRef.value?.openConfig?.(pluginId)
  }, 0)
}

function openWorkbenchForTask(task) {
  tab.value = 'workbench'
  setTimeout(() => {
    workbenchRef.value?.openTaskInBrowser?.(task)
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
        pushToast(`云锦已完成：${payload.data.title}，已加入待整理`)
      }
      inboxRef.value?.onSSEEvent?.(evName, payload)
      workbenchRef.value?.onSSEEvent?.(evName, payload)
      settingsRef.value?.onSSEEvent?.(evName, payload)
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

function applyTheme(nextTheme) {
  theme.value = nextTheme
  document.documentElement.setAttribute('data-theme', nextTheme)
  try {
    localStorage.setItem('loom_theme', nextTheme)
  } catch {}
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', nextTheme === 'dark' ? '#0B0F17' : '#F8FAFC')
}

function toggleTheme() {
  applyTheme(theme.value === 'dark' ? 'light' : 'dark')
}

function syncFromHash() {
  const m = location.hash.match(/^#(inbox|workbench|rules|records|settings)$/i)
  if (m) {
    tab.value = m[1].toLowerCase()
  }
  // Support deep link from Loom: /?sort_task=<id>
  try {
    const params = new URLSearchParams(window.location.search)
    if (params.get('sort_task')) {
      tab.value = 'inbox'
    }
  } catch {}
}

onMounted(() => {
  let saved = null
  try {
    saved = localStorage.getItem('loom_theme') || localStorage.getItem('sorter-theme')
  } catch {}
  const preferDark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches
  applyTheme(saved ? (saved === 'dark' ? 'dark' : 'light') : (preferDark ? 'dark' : 'light'))
  syncFromHash()
  loadOverview()
  connectSSE()
})

onUnmounted(() => {
  if (es) es.close()
  clearTimeout(reconnectTimer)
  if (toastTimer) clearTimeout(toastTimer)
})
</script>

<template>
  <div class="min-h-[100dvh] md:h-[100dvh] md:overflow-hidden flex bg-canvas text-ink">
    <!-- Desktop Sidebar Rail (256px, matching Loom) -->
    <aside class="hidden md:flex md:w-64 shrink-0 flex-col px-3.5 py-5 gap-6 bg-canvas select-none">
      <!-- Brand Header -->
      <div class="px-2 flex items-center justify-between gap-2">
        <div class="flex items-center gap-3 min-w-0">
          <LoomMark :size="40" />
          <div class="min-w-0">
            <div class="flex items-center gap-1.5">
              <span class="font-bold text-lg tracking-tight text-ink leading-none">云锦</span>
              <span class="px-1.5 py-0.5 rounded-md text-[10px] font-semibold bg-accent/10 text-accent leading-none">整理</span>
            </div>
            <div class="text-[11px] text-ink-muted mt-1 truncate">v{{ overview.version || '1.2.0' }}</div>
          </div>
        </div>
      </div>

      <!-- Grouped Navigation -->
      <nav aria-label="主导航" class="space-y-5 flex-1 overflow-y-auto loom-scroll">
        <div v-for="grp in NAV_GROUPS" :key="grp.title" class="space-y-1">
          <div class="px-3 pb-1 text-xs font-semibold text-ink-muted tracking-wide">{{ grp.title }}</div>
          <button
            v-for="item in grp.items"
            :key="item.id"
            type="button"
            :aria-current="tab === item.id ? 'page' : undefined"
            class="group w-full h-11 flex items-center gap-3 px-3.5 rounded-xl text-[15px] transition-colors duration-150 cursor-pointer"
            :class="
              tab === item.id
                ? 'bg-accent/10 text-accent font-semibold'
                : 'text-ink-secondary hover:bg-subtle hover:text-ink font-medium'
            "
            @click="switchTab(item.id)"
          >
            <PluginIcon
              :icon="item.icon"
              class="w-5 h-5 shrink-0"
              :class="tab === item.id ? 'text-accent' : 'text-ink-muted group-hover:text-ink-secondary'"
            />
            <span class="flex-1 text-left truncate">{{ item.label }}</span>
          </button>
        </div>
      </nav>

      <!-- Pinned Telemetry Footer (matching Loom) -->
      <div class="rounded-xl border border-subtle bg-surface px-3.5 py-2.5 flex items-center justify-between gap-2.5 text-xs">
        <div class="min-w-0 space-y-1">
          <div class="flex items-center gap-2 text-ink font-medium">
            <span class="w-2 h-2 rounded-full shrink-0" :class="is115Online ? 'bg-emerald-500' : 'bg-amber-500'" />
            <span class="truncate">{{ is115Online ? '115 在线' : '115 未连接' }}</span>
          </div>
          <div class="flex items-center gap-2 text-ink-muted">
            <span class="w-2 h-2 rounded-full shrink-0" :class="isLoomLinked ? 'bg-emerald-500' : 'bg-slate-400'" />
            <span class="truncate">{{ isLoomLinked ? '云锦已联动' : '云锦未联动' }}</span>
          </div>
        </div>
        <button
          type="button"
          title="切换浅色/暗夜主题"
          aria-label="切换浅色或暗夜主题"
          class="w-8 h-8 rounded-lg border border-subtle bg-subtle/50 hover:border-strong flex items-center justify-center text-ink-secondary hover:text-ink shrink-0 transition-colors cursor-pointer"
          @click="toggleTheme"
        >
          <PluginIcon :icon="theme === 'dark' ? 'sun' : 'moon'" class="w-4 h-4" />
        </button>
      </div>
    </aside>

    <!-- Main Inset Workspace Surface (matching Loom) -->
    <div class="flex-1 min-w-0 flex flex-col md:my-2 md:mr-2 md:rounded-xl md:border md:border-subtle md:bg-surface md:overflow-hidden pb-[calc(4.4rem+env(safe-area-inset-bottom))] md:pb-0">
      <!-- Sticky 56px Top Header -->
      <header class="h-14 px-4 sm:px-6 bg-surface/90 backdrop-blur-md border-b border-subtle sticky top-0 z-20 flex items-center justify-between gap-3 shrink-0">
        <div class="flex items-center gap-2.5 min-w-0">
          <LoomMark :size="30" class="md:hidden" />
          <div v-if="tab === 'settings' && settingsSubTitle" class="flex items-center gap-2 min-w-0 text-sm">
            <button
              type="button"
              class="text-ink-muted hover:text-ink inline-flex items-center gap-1 shrink-0 transition-colors cursor-pointer"
              @click="settingsRef?.resetSubView?.(); settingsSubTitle = ''"
            >
              <PluginIcon icon="arrowLeft" class="w-3.5 h-3.5" />
              <span>设置</span>
            </button>
            <span class="text-ink-muted">/</span>
            <h1 class="font-semibold text-xl text-ink truncate">{{ settingsSubTitle }}</h1>
          </div>
          <h1 v-else class="font-semibold text-xl text-ink truncate">{{ TAB_TITLES[tab] }}</h1>
        </div>

        <div class="flex items-center gap-2 shrink-0">
          <span
            v-if="riskAlert"
            class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs font-medium border whitespace-nowrap"
            :class="
              riskAlert.level === 'danger'
                ? 'border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300'
                : 'border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300'
            "
          >
            <span class="w-1.5 h-1.5 rounded-full" :class="riskAlert.level === 'danger' ? 'bg-red-500' : 'bg-amber-500'" />
            <span>{{ riskAlert.text }}</span>
          </span>

          <span
            v-if="sseStatus !== 'connected'"
            class="hidden sm:inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-xs border border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300 whitespace-nowrap"
            title="正在重新连接服务"
          >
            <span class="w-1.5 h-1.5 rounded-full bg-amber-500 animate-pulse" />
            <span>重新连接中</span>
          </span>

          <a
            v-if="overview.loom_link?.enabled && overview.loom_link?.loom_url"
            :href="overview.loom_link.loom_url"
            target="_blank"
            rel="noopener noreferrer"
            class="h-8 px-2.5 sm:px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-ink-secondary hover:text-ink text-xs font-medium inline-flex items-center gap-1.5 whitespace-nowrap transition-colors"
            title="打开已联动的云锦"
          >
            <PluginIcon icon="externalLink" class="w-3.5 h-3.5 text-accent" />
            <span class="hidden sm:inline">云锦</span>
          </a>

          <button
            v-if="tab === 'inbox'"
            type="button"
            class="h-8 px-3 rounded-lg bg-accent hover:bg-accent-hover text-accent-fg text-xs font-semibold inline-flex items-center gap-1.5 whitespace-nowrap transition-colors cursor-pointer"
            @click="switchTab('workbench')"
          >
            <PluginIcon icon="folder" class="w-3.5 h-3.5" />
            <span>整理目录</span>
          </button>

          <button
            type="button"
            title="切换浅色/暗夜主题"
            aria-label="切换浅色或暗夜主题"
            class="md:hidden w-8 h-8 rounded-lg border border-subtle bg-surface hover:border-strong flex items-center justify-center text-ink-secondary cursor-pointer"
            @click="toggleTheme"
          >
            <PluginIcon :icon="theme === 'dark' ? 'sun' : 'moon'" class="w-4 h-4" />
          </button>
        </div>
      </header>

      <!-- Persistent Global Alert Banners (matching Loom) -->
      <div
        v-if="loadError"
        role="alert"
        class="mx-4 sm:mx-6 mt-3 rounded-lg bg-red-500/10 border border-red-500/25 px-3.5 py-2 flex items-center justify-between gap-3 text-xs text-red-700 dark:text-red-300"
      >
        <span>{{ loadError }}</span>
        <button type="button" class="shrink-0 h-7 px-2.5 rounded-md bg-red-600 text-white font-semibold cursor-pointer" @click="loadOverview">
          重试
        </button>
      </div>
      <div
        v-else-if="!is115Online && tab !== 'settings'"
        class="mx-4 sm:mx-6 mt-3 rounded-lg bg-amber-500/10 border border-amber-500/25 px-3.5 py-2 flex items-center justify-between gap-3 text-xs text-amber-800 dark:text-amber-300"
      >
        <span>尚未连接 115 网盘，连接后即可整理网盘文件（本地目录整理可直接使用）。</span>
        <button type="button" class="shrink-0 h-7 px-2.5 rounded-md bg-accent text-accent-fg font-semibold whitespace-nowrap cursor-pointer" @click="switchTab('settings')">
          去设置
        </button>
      </div>
      <div
        v-if="activeRun"
        class="mx-4 sm:mx-6 mt-3 rounded-lg bg-accent/10 border border-accent/25 px-3.5 py-2.5 flex items-center justify-between gap-3 flex-wrap text-xs"
      >
        <div class="flex items-center gap-2.5 min-w-0">
          <span class="w-2 h-2 rounded-full shrink-0" :class="activeRun.status === 'running' ? 'bg-accent animate-pulse' : 'bg-amber-500'" />
          <span class="font-semibold text-ink">
            {{ activeRun.status === 'running' ? '正在执行整理' : '整理已暂停' }}
          </span>
          <span class="font-mono text-ink-secondary">
            成功 {{ activeRun.succeeded_ops || 0 }} / 失败 {{ activeRun.failed_ops || 0 }} / 共 {{ activeRun.total_ops || 0 }}
          </span>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            v-if="activeRun.status === 'running'"
            type="button"
            class="h-7 px-2.5 rounded-md border border-subtle bg-surface hover:border-strong text-ink font-medium cursor-pointer"
            @click="controlRun('pause')"
          >
            暂停
          </button>
          <button
            v-else
            type="button"
            class="h-7 px-2.5 rounded-md bg-accent text-accent-fg font-semibold cursor-pointer"
            @click="controlRun('resume')"
          >
            继续
          </button>
          <button
            type="button"
            class="h-7 px-2.5 rounded-md border border-red-500/30 bg-red-500/10 text-red-600 dark:text-red-400 font-medium cursor-pointer"
            @click="controlRun('abort')"
          >
            停止
          </button>
          <button
            type="button"
            class="h-7 px-2.5 rounded-md border border-subtle bg-surface hover:border-strong text-ink-secondary font-medium cursor-pointer"
            @click="switchTab('records')"
          >
            查看
          </button>
        </div>
      </div>

      <!-- Workspace Content Area -->
      <main class="flex-1 overflow-y-auto loom-scroll p-4 sm:p-5 bg-canvas/50 dark:bg-canvas/30">
        <InboxView
          v-show="tab === 'inbox'"
          ref="inboxRef"
          :overview="overview"
          @toast="pushToast"
          @organize-task="openWorkbenchForTask"
          @open-workbench="switchTab('workbench')"
          @open-records="switchTab('records')"
          @open-settings="openConnectionConfig"
          @reload-overview="loadOverview"
        />

        <WorkbenchView
          v-show="tab === 'workbench'"
          ref="workbenchRef"
          :overview="overview"
          @toast="pushToast"
          @open-records="switchTab('records')"
          @open-config="openConnectionConfig"
        />

        <RulesView
          v-if="tab === 'rules'"
          @toast="pushToast"
        />

        <RecordsView
          v-if="tab === 'records'"
          ref="recordsRef"
          @toast="pushToast"
        />

        <PluginHubView
          v-if="tab === 'settings'"
          ref="settingsRef"
          :overview="overview"
          @toast="pushToast"
          @open-workbench="switchTab('workbench')"
          @open-records="switchTab('records')"
          @open-rules="switchTab('rules')"
          @subview-change="(t) => (settingsSubTitle = t)"
          @reload-overview="loadOverview"
        />
      </main>
    </div>

    <!-- Mobile Bottom Tab Bar (5 tabs, safe-area aware, matching Loom) -->
    <nav
      aria-label="移动端主导航"
      class="md:hidden fixed bottom-0 inset-x-0 z-30 border-t border-subtle bg-surface/95 backdrop-blur-md grid grid-cols-5 pb-[env(safe-area-inset-bottom)]"
    >
      <button
        v-for="item in MOBILE_NAV"
        :key="item.id"
        type="button"
        class="py-2 flex flex-col items-center justify-center gap-0.5 text-[11px] font-medium transition-colors"
        :class="tab === item.id ? 'text-accent font-semibold' : 'text-ink-muted'"
        @click="switchTab(item.id)"
      >
        <PluginIcon :icon="item.icon" class="w-5 h-5" />
        <span>{{ item.label }}</span>
      </button>
    </nav>

    <!-- Single Dark Toast (matching Loom) -->
    <Transition name="fade">
      <div
        v-if="toastMsg"
        role="status"
        aria-live="polite"
        class="fixed bottom-20 md:bottom-5 left-1/2 -translate-x-1/2 z-50 max-w-md px-4 py-2.5 rounded-xl bg-slate-900 dark:bg-slate-800 text-white text-xs font-medium shadow-lg border border-white/10"
      >
        {{ toastMsg }}
      </div>
    </Transition>
  </div>
</template>
