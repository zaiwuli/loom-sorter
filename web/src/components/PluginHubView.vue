<script setup>
import { ref, computed, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import PluginIcon from './PluginIcon.vue'
import ToggleSwitch from './ToggleSwitch.vue'
import TreeOfflineDrawer from './TreeOfflineDrawer.vue'
import DateFoldDrawer from './DateFoldDrawer.vue'

const props = defineProps({
  overview: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['toast', 'open-workbench', 'open-records', 'open-rules', 'subview-change', 'reload-overview'])

const activeId = ref('')
const loading = ref(false)
const saving = ref(false)
const testingCD2 = ref(false)
const pairing = ref(false)
const pairMsg = ref('')
const pairOk = ref(false)

const treeDrawerOpen = ref(false)
const foldDrawerOpen = ref(false)

// Settings data
const settings = ref({
  loom_bridge: {},
  cd2: { enabled: false, connected: false, address: '', username: '', password: '', api_token: '', has_password: false, has_api_token: false, root_path: '/', library_root: '', min_interval_ms: 350 },
  app: { local_media_root: '/media', local_library_root: '', p115_library_root_cid: '', p115_auth_source: 'loom', p115_access_mode: 'auto', effective_115_backend: 'none', trash_retention_days: 30, ocr_url: '', has_p115_cookie: false, p115_source: 'none', p115_cookie: '' },
  git: { enabled: false, repo: '', branch: 'main', trees_dir: 'trees', plans_dir: 'plans', proxy_url: '', auto_clean_after_exec: false, has_token: false, token: '' }
})
const linkForm = ref({
  enabled: false,
  loom_url: '',
  self_url: '',
  secret: '',
  has_secret: false,
  on_notify_mode: 'queue_only',
  allow_auto_execute: false,
  last_paired_at: '',
  last_notify_at: ''
})
const pluginsState = ref({})

// Advanced features state
const sources = ref([])
const newSource = ref({ name: '', backend: 'local', root_ref: '', library_root: '' })
const scanningId = ref('')
const proposalJSON = ref('')
const loom1Text = ref('')
const decodeResult = ref(null)
const syncingIdx = ref('')
const tokens = ref([])
const newTokenName = ref('')
const createdPlainToken = ref('')

const STATUS_STYLES = {
  active: { pill: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 ring-emerald-500/30 font-semibold', dot: 'bg-emerald-500' },
  idle: { pill: 'bg-accent/12 text-accent ring-accent/25 font-medium', dot: 'bg-accent' },
  warn: { pill: 'bg-amber-500/15 text-amber-700 dark:text-amber-300 ring-amber-500/30 font-semibold', dot: 'bg-amber-500' },
  off: { pill: 'bg-slate-500/10 text-ink-muted ring-slate-500/20 font-medium', dot: 'bg-slate-400' }
}

const SETTING_GROUPS = computed(() => {
  const ov = props.overview || {}
  const linkMode = ov.loom_link_mode || (ov.loom_bridge?.available ? 'shared' : (ov.loom_link?.enabled ? 'http' : 'none'))
  const linkStatus = linkMode === 'shared'
    ? { state: 'active', label: '共享数据目录' }
    : linkMode === 'http'
      ? { state: 'active', label: '网络已配对' }
      : { state: 'off', label: '未联动' }

  const p115Ok = !!(ov.cd2_connected || ov.p115_connected)
  const p115Status = ov.p115_risk?.circuit_open
    ? { state: 'warn', label: '风控冷却中' }
    : p115Ok
      ? { state: 'active', label: ov.effective_115_backend === 'cd2' ? '经 CD2 在线' : '直连在线' }
      : { state: 'warn', label: '未连接' }

  const effRoots = ov.effective_library_roots || {}
  const libLabel = effRoots.cd2?.root || effRoots.p115?.root || effRoots.local?.root || '默认目录'

  return [
    {
      title: '核心连接与路径',
      items: [
        { id: 'loom_link', name: '云锦联动', desc: '配置共享数据目录或网络配对，接收云锦完成通知并同步交接清单', icon: 'link', status: linkStatus },
        { id: 'p115', name: '115 网盘', desc: '选择 115 登录来源（借用云锦或单独填写）、访问方式（CD2 / 直连）与风控状态', icon: 'cloud', status: p115Status },
        { id: 'library', name: '整理目标库', desc: '明确 115 目标库与本地目标库的唯一生效路径及来源', icon: 'folder', status: { state: 'idle', label: libLabel } },
        { id: 'trash', name: '回收站策略', desc: '设置回收站文件保留天数（7–90 天），随时可在记录页恢复或清理', icon: 'trash', status: { state: 'idle', label: `${settings.value.app.trash_retention_days || 30} 天保留` } }
      ]
    },
    {
      title: '辅助工具',
      items: [
        { id: 'tools', name: '日期归档与目录树导入', desc: '按日期自动折叠归档旧目录，或导入 115 目录树文本零请求预览整理', icon: 'calendar', status: { state: 'active', label: '已就绪' } }
      ]
    },
    {
      title: '高级功能',
      items: [
        { id: 'sources', name: '数据源与全量扫描', desc: '管理固定整理数据源（本地 / 115 / CD2），手动触发全量快照扫描', icon: 'scan', status: { state: sources.value.length ? 'active' : 'idle', label: `${sources.value.length} 个数据源` } },
        { id: 'git_external', name: 'Git 同步与外部提案', desc: '配置 Git 仓库推送目录树/拉取方案，导入外部 JSON 提案或解码旧版规则', icon: 'git', status: settings.value.git.enabled ? { state: 'active', label: '已启用 Git' } : { state: 'off', label: '按需使用' } },
        { id: 'library_index', name: '媒体库 SHA1 索引', desc: '维护本地 / 115 / CD2 目标库文件索引，用于精准去重与冲突检测', icon: 'layers', status: { state: 'idle', label: `本地 ${ov.library_index?.local || 0} · 云端 ${(ov.library_index?.cd2 || 0) + (ov.library_index?.p115 || 0)}` } },
        { id: 'tokens', name: 'API 访问令牌', desc: '管理外部脚本、快捷指令或自动化流程调用云锦整理的 Bearer 令牌', icon: 'lock', status: { state: tokens.value.length ? 'active' : 'idle', label: tokens.value.length ? `${tokens.value.length} 枚令牌` : '局域网免鉴权' } }
      ]
    }
  ]
})

const activeCard = computed(() => {
  for (const g of SETTING_GROUPS.value) {
    const found = g.items.find((x) => x.id === activeId.value)
    if (found) return found
  }
  return null
})

function openSection(id) {
  activeId.value = id
  emit('subview-change', activeCard.value?.name || '')
  if (id === 'sources') loadSources()
  if (id === 'tokens') loadTokens()
}

function resetSubView() {
  activeId.value = ''
  emit('subview-change', '')
}

function openConfig(id) {
  if (id === 'cd2_conn' || id === 'p115_conn') openSection('p115')
  else if (id === 'loom_link') openSection('loom_link')
  else if (id === 'rules') emit('open-rules')
  else openSection(id || 'loom_link')
}

async function loadAll() {
  loading.value = true
  try {
    const [stRes, lnkRes, plRes, srcRes, tokRes] = await Promise.allSettled([
      api('/api/v1/settings'),
      api('/api/v1/link'),
      api('/api/v1/plugins'),
      api('/api/v1/sources'),
      api('/api/v1/tokens')
    ])
    if (stRes.status === 'fulfilled') {
      const s = stRes.value
      settings.value.loom_bridge = s.loom_bridge || {}
      settings.value.cd2 = { ...settings.value.cd2, ...(s.cd2 || {}), password: '', api_token: '' }
      settings.value.app = { ...settings.value.app, ...(s.app || {}), p115_cookie: '' }
      settings.value.git = { ...settings.value.git, ...(s.git || {}), token: '' }
    }
    if (lnkRes.status === 'fulfilled') {
      linkForm.value = { ...linkForm.value, ...(lnkRes.value || {}), secret: '' }
    }
    if (plRes.status === 'fulfilled') {
      pluginsState.value = plRes.value?.plugins || {}
    }
    if (srcRes.status === 'fulfilled') {
      sources.value = srcRes.value?.items || []
    }
    if (tokRes.status === 'fulfilled') {
      tokens.value = tokRes.value?.items || []
    }
  } finally {
    loading.value = false
  }
}

async function loadSources() {
  try {
    const res = await api('/api/v1/sources')
    sources.value = res.items || []
  } catch {}
}

async function loadTokens() {
  try {
    const res = await api('/api/v1/tokens')
    tokens.value = res.items || []
  } catch {}
}

async function saveLoomLink() {
  saving.value = true
  try {
    const res = await api('/api/v1/link', {
      method: 'PUT',
      body: {
        enabled: linkForm.value.enabled,
        loom_url: linkForm.value.loom_url.trim(),
        self_url: linkForm.value.self_url.trim(),
        secret: linkForm.value.secret.trim(),
        on_notify_mode: linkForm.value.on_notify_mode,
        allow_auto_execute: linkForm.value.allow_auto_execute
      }
    })
    linkForm.value = { ...linkForm.value, ...res, secret: '' }
    emit('toast', '云锦联动设置已保存')
    emit('reload-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function pairLoomNow() {
  if (!linkForm.value.loom_url.trim()) {
    emit('toast', '请先填写云锦的访问地址', 'error')
    return
  }
  pairing.value = true
  pairMsg.value = ''
  pairOk.value = false
  try {
    const selfOrigin = linkForm.value.self_url.trim() || window.location.origin
    const res = await api('/api/v1/link/pair', {
      method: 'POST',
      body: {
        loom_url: linkForm.value.loom_url.trim(),
        self_url: selfOrigin,
        secret: linkForm.value.secret.trim(),
        on_notify_mode: linkForm.value.on_notify_mode,
        allow_auto_execute: linkForm.value.allow_auto_execute
      }
    })
    if (res.ok) {
      pairOk.value = true
      pairMsg.value = `双向配对成功！云锦版本 ${res.loom_version || '--'}，已同步 ${res.synced_tasks || 0} 条任务`
      emit('toast', '已与云锦完成双向配对')
      await loadAll()
      emit('reload-overview')
    } else {
      pairOk.value = false
      pairMsg.value = res.error || '配对失败，请检查地址和配对码'
      emit('toast', pairMsg.value, 'error')
    }
  } catch (e) {
    pairOk.value = false
    pairMsg.value = e.message || '配对失败'
    emit('toast', pairMsg.value, 'error')
  } finally {
    pairing.value = false
  }
}

async function saveP115AndCD2() {
  saving.value = true
  try {
    const body = {
      app: {
        p115_auth_source: settings.value.app.p115_auth_source,
        p115_access_mode: settings.value.app.p115_access_mode,
        p115_cookie: settings.value.app.p115_cookie.trim()
      },
      cd2: {
        enabled: settings.value.cd2.enabled,
        address: settings.value.cd2.address.trim(),
        username: settings.value.cd2.username.trim(),
        password: settings.value.cd2.password,
        api_token: settings.value.cd2.api_token.trim(),
        root_path: settings.value.cd2.root_path.trim() || '/',
        library_root: settings.value.cd2.library_root.trim(),
        min_interval_ms: Number(settings.value.cd2.min_interval_ms) || 350
      }
    }
    await api('/api/v1/settings', { method: 'PUT', body })
    emit('toast', '115 与 CD2 设置已保存')
    await loadAll()
    emit('reload-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function testCD2() {
  testingCD2.value = true
  try {
    const res = await api('/api/v1/cd2/test', {
      method: 'POST',
      body: {
        address: settings.value.cd2.address.trim(),
        username: settings.value.cd2.username.trim(),
        password: settings.value.cd2.password,
        api_token: settings.value.cd2.api_token.trim(),
        root_path: settings.value.cd2.root_path.trim() || '/'
      }
    })
    if (res.ok) {
      emit('toast', `CD2 连接成功（根目录共 ${res.root_entries ?? 0} 项）`)
    } else {
      emit('toast', res.error || 'CD2 连接失败', 'error')
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    testingCD2.value = false
  }
}

async function saveLibraryRoots() {
  saving.value = true
  try {
    await api('/api/v1/settings', {
      method: 'PUT',
      body: {
        app: {
          local_library_root: settings.value.app.local_library_root.trim(),
          p115_library_root_cid: settings.value.app.p115_library_root_cid.trim()
        },
        cd2: {
          enabled: settings.value.cd2.enabled,
          address: settings.value.cd2.address,
          username: settings.value.cd2.username,
          root_path: settings.value.cd2.root_path,
          library_root: settings.value.cd2.library_root.trim(),
          min_interval_ms: settings.value.cd2.min_interval_ms
        }
      }
    })
    emit('toast', '目标库设置已保存')
    await loadAll()
    emit('reload-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

function copyLoomCloudRootToSorter() {
  const cid = settings.value.loom_bridge?.cloud_root_cid || ''
  const name = settings.value.loom_bridge?.cloud_root_name || props.overview?.loom_link?.cloud_root_name || ''
  if (cid) settings.value.app.p115_library_root_cid = cid
  if (name) {
    const base = (settings.value.cd2.root_path || '/').replace(/\/$/, '')
    settings.value.cd2.library_root = `${base}/${name.replace(/^\//, '')}`
  }
  emit('toast', '已填入云锦的云端根目录，请点击「保存」生效')
}

async function saveTrashSettings() {
  saving.value = true
  try {
    await api('/api/v1/settings', {
      method: 'PUT',
      body: { app: { trash_retention_days: Number(settings.value.app.trash_retention_days) || 30 } }
    })
    emit('toast', '回收站保留天数已保存')
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function toggleToolPlugin(id, enabled) {
  try {
    await api(`/api/v1/plugins/${id}`, { method: 'PUT', body: { enabled } })
    pluginsState.value = { ...pluginsState.value, [id]: { ...(pluginsState.value[id] || {}), enabled } }
    emit('toast', enabled ? '已开启工具' : '已关闭工具')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

// Advanced: Sources & Scans
async function addSource() {
  if (!newSource.value.name.trim() || !newSource.value.root_ref.trim()) {
    emit('toast', '请填写数据源名称和目录路径/CID', 'error')
    return
  }
  saving.value = true
  try {
    await api('/api/v1/sources', { method: 'POST', body: newSource.value })
    newSource.value = { name: '', backend: 'local', root_ref: '', library_root: '' }
    emit('toast', '数据源已添加')
    await loadSources()
    emit('reload-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function deleteSource(id) {
  try {
    await api(`/api/v1/sources/${id}`, { method: 'DELETE' })
    emit('toast', '已删除数据源')
    await loadSources()
    emit('reload-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function scanSource(src) {
  scanningId.value = src.id
  try {
    const res = await api('/api/v1/scans', {
      method: 'POST',
      body: { backend: src.backend, root_ref: src.root_ref }
    })
    emit('toast', `扫描完成，共发现 ${res.snapshot?.item_count || 0} 项`)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    scanningId.value = ''
  }
}

// Advanced: Git & External Proposals
async function saveGitSettings() {
  saving.value = true
  try {
    await api('/api/v1/settings', { method: 'PUT', body: { git: settings.value.git } })
    emit('toast', 'Git 同步设置已保存')
    await loadAll()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function importProposal() {
  if (!proposalJSON.value.trim()) return
  saving.value = true
  try {
    const parsed = JSON.parse(proposalJSON.value)
    const res = await api('/api/v1/external/import-proposal', { method: 'POST', body: parsed })
    emit('toast', `外部提案已导入为草稿 #${res.plan?.id?.slice(0, 8) || ''}`)
    proposalJSON.value = ''
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function decodeLoom1() {
  if (!loom1Text.value.trim()) return
  try {
    decodeResult.value = await api('/api/v1/external/decode-loom1', { method: 'POST', body: { text: loom1Text.value } })
    emit('toast', '旧版规则解码成功')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

// Advanced: Library Index
async function syncLibraryIndex(backend) {
  syncingIdx.value = backend
  try {
    const res = await api('/api/v1/library-index/sync', { method: 'POST', body: { backend } })
    emit('toast', `索引同步完成（${res.indexed || 0} 项）`)
    emit('reload-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    syncingIdx.value = ''
  }
}

// Advanced: Tokens
async function createToken() {
  saving.value = true
  try {
    const res = await api('/api/v1/tokens', { method: 'POST', body: { name: newTokenName.value.trim() || '外部脚本令牌' } })
    createdPlainToken.value = res.plaintext || ''
    newTokenName.value = ''
    emit('toast', '新令牌已生成')
    await loadTokens()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function deleteToken(id) {
  try {
    await api(`/api/v1/tokens/${encodeURIComponent(id)}`, { method: 'DELETE' })
    emit('toast', '已吊销令牌')
    await loadTokens()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text)
    emit('toast', '已复制到剪贴板')
  } catch {
    emit('toast', '复制失败，请手动复制', 'error')
  }
}

function onSSEEvent() {
  // Keep lightweight
}

defineExpose({ resetSubView, openConfig, onSSEEvent })
onMounted(loadAll)
</script>

<template>
  <!-- Settings Card Grid Overview (matching Loom PluginHubView) -->
  <div v-if="!activeCard" class="max-w-5xl mx-auto space-y-6">
    <section v-for="grp in SETTING_GROUPS" :key="grp.title" class="space-y-2.5">
      <h2 class="text-xs font-semibold uppercase tracking-wider text-ink-muted px-1">{{ grp.title }}</h2>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <button
          v-for="item in grp.items"
          :key="item.id"
          type="button"
          class="loom-card rounded-xl p-4 text-left hover:border-strong transition flex items-start gap-3.5 cursor-pointer"
          @click="openSection(item.id)"
        >
          <div class="w-10 h-10 rounded-xl bg-accent/10 text-accent flex items-center justify-center shrink-0">
            <PluginIcon :icon="item.icon" class="w-5 h-5" />
          </div>
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex items-center justify-between gap-2">
              <span class="font-semibold text-sm text-ink truncate">{{ item.name }}</span>
              <span
                class="shrink-0 inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-[11px] ring-1 ring-inset"
                :class="STATUS_STYLES[item.status.state]?.pill"
              >
                <span class="w-1.5 h-1.5 rounded-full" :class="STATUS_STYLES[item.status.state]?.dot" />
                {{ item.status.label }}
              </span>
            </div>
            <p class="text-xs text-ink-muted line-clamp-2 leading-relaxed">{{ item.desc }}</p>
          </div>
        </button>
      </div>
    </section>
  </div>

  <!-- Active Setting Subpage -->
  <div v-else class="max-w-5xl mx-auto space-y-4">
    <div class="flex items-center justify-between gap-3 flex-wrap">
      <p class="text-xs text-ink-muted">{{ activeCard.desc }}</p>
      <button
        type="button"
        class="h-9 px-3.5 rounded-xl border border-subtle bg-surface hover:border-strong text-xs font-semibold text-ink-secondary hover:text-ink inline-flex items-center gap-1.5 transition cursor-pointer"
        @click="resetSubView"
      >
        <PluginIcon icon="arrowLeft" class="w-3.5 h-3.5" />
        <span>返回设置</span>
      </button>
    </div>

    <!-- 1. 云锦联动 -->
    <div v-if="activeId === 'loom_link'" class="space-y-4">
      <div class="loom-card rounded-2xl p-5 space-y-4">
        <div class="flex items-center justify-between gap-3 flex-wrap">
          <div>
            <div class="text-sm font-semibold text-ink">当前联动方式</div>
            <div class="text-xs text-ink-muted mt-0.5">
              <template v-if="overview.loom_link_mode === 'shared'">
                已检测到共享数据目录（同机部署），任务与目录配置自动同步；若同时配对网络地址，可额外接收即时完成通知与回传「已整理」状态。
              </template>
              <template v-else-if="overview.loom_link_mode === 'http'">
                当前通过网络配对与云锦互联，支持实时完成通知、任务拉取与状态回传。
              </template>
              <template v-else>
                尚未与云锦建立联动。填写云锦地址与配对码点击「一键配对连接」即可互通。
              </template>
            </div>
          </div>
          <span class="px-2.5 py-1 rounded-full text-xs font-semibold bg-accent/10 text-accent">
            {{ overview.loom_link_mode === 'shared' ? '共享数据目录' : overview.loom_link_mode === 'http' ? '网络配对' : '未联动' }}
          </span>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <label class="block text-xs font-semibold text-ink-secondary mb-1.5">云锦访问地址</label>
            <input v-model="linkForm.loom_url" placeholder="例如 http://192.168.1.10:5656" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
          </div>
          <div>
            <label class="block text-xs font-semibold text-ink-secondary mb-1.5">配对码（需与云锦端一致）</label>
            <input v-model="linkForm.secret" type="password" :placeholder="linkForm.has_secret ? '已加密保存（留空保持不变）' : '在云锦「设置 → 联动云锦整理」生成并粘贴到这里'" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
          </div>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <label class="block text-xs font-semibold text-ink-secondary mb-1.5">收到云锦完成通知后如何处理</label>
            <select v-model="linkForm.on_notify_mode" class="w-full h-10 px-3 rounded-xl text-sm border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent">
              <option value="queue_only">仅加入待整理（推荐，0 网盘扫描最防风控）</option>
              <option value="auto_preview">自动生成草稿（待确认后再执行）</option>
              <option value="auto_safe">安全小批量自动执行（需开启下方授权）</option>
            </select>
          </div>
          <div>
            <label class="block text-xs font-semibold text-ink-secondary mb-1.5">本机云锦整理地址（可选，留空自动识别）</label>
            <input v-model="linkForm.self_url" placeholder="例如 http://192.168.1.10:5657" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
          </div>
        </div>

        <label v-if="linkForm.on_notify_mode === 'auto_safe'" class="flex items-center gap-2.5 p-3 rounded-xl border border-amber-500/30 bg-amber-500/5 text-xs text-amber-800 dark:text-amber-300 cursor-pointer">
          <ToggleSwitch v-model="linkForm.allow_auto_execute" />
          <span>允许联动通知自动执行安全小批量整理（关闭时仅保存为待确认草稿）</span>
        </label>

        <div class="flex items-center gap-2.5 flex-wrap">
          <button type="button" :disabled="pairing" class="h-10 px-4 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg text-sm font-semibold disabled:opacity-50 cursor-pointer" @click="pairLoomNow">
            {{ pairing ? '正在握手配对...' : '一键配对连接' }}
          </button>
          <button type="button" :disabled="saving" class="h-10 px-4 rounded-xl border border-subtle bg-surface hover:border-strong text-sm font-semibold disabled:opacity-50 cursor-pointer" @click="saveLoomLink">
            {{ saving ? '保存中...' : '仅保存设置' }}
          </button>
          <span v-if="linkForm.last_paired_at" class="text-xs text-ink-muted">上次配对：{{ fmtTime(linkForm.last_paired_at) }}</span>
          <span v-if="linkForm.last_notify_at" class="text-xs text-ink-muted">· 最近通知：{{ fmtTime(linkForm.last_notify_at) }}</span>
        </div>

        <div v-if="pairMsg" class="rounded-xl px-3.5 py-2.5 text-xs border" :class="pairOk ? 'bg-emerald-500/10 border-emerald-500/30 text-emerald-700 dark:text-emerald-300' : 'bg-red-500/10 border-red-500/30 text-red-700 dark:text-red-300'">
          {{ pairMsg }}
        </div>
      </div>

      <!-- Recent 5 Handoff Manifests -->
      <div class="loom-card rounded-2xl p-5 space-y-2.5">
        <div class="text-sm font-semibold text-ink">最近交接清单（最近 5 条）</div>
        <div v-if="!(overview.recent_handoff || []).length" class="text-xs text-ink-muted">暂无交接清单记录。</div>
        <div v-else class="divide-y divide-[var(--border-subtle)] text-xs">
          <div v-for="h in (overview.recent_handoff || []).slice(0, 5)" :key="h.manifest_id" class="py-2 flex items-center justify-between gap-2">
            <span class="font-mono text-ink truncate">{{ h.manifest_id }}</span>
            <span class="text-ink-muted">{{ h.status }} · {{ fmtTime(h.consumed_at) }}</span>
          </div>
        </div>
      </div>
    </div>

    <!-- 2. 115 网盘 -->
    <div v-else-if="activeId === 'p115'" class="space-y-4">
      <div class="loom-card rounded-2xl p-5 space-y-4">
        <div class="space-y-2">
          <div class="text-sm font-semibold text-ink">115 登录来源</div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <label class="flex items-start gap-2.5 p-3 rounded-xl border cursor-pointer transition" :class="settings.app.p115_auth_source === 'loom' ? 'border-accent bg-accent/5' : 'border-subtle'">
              <input v-model="settings.app.p115_auth_source" type="radio" value="loom" class="mt-0.5 accent-[rgb(var(--accent))]" />
              <div class="text-xs">
                <div class="font-semibold text-ink">使用云锦的 115 登录（推荐）</div>
                <div class="text-ink-muted mt-0.5">同机共享数据目录时自动复用云锦的 115 Cookie</div>
              </div>
            </label>
            <label class="flex items-start gap-2.5 p-3 rounded-xl border cursor-pointer transition" :class="settings.app.p115_auth_source === 'manual' ? 'border-accent bg-accent/5' : 'border-subtle'">
              <input v-model="settings.app.p115_auth_source" type="radio" value="manual" class="mt-0.5 accent-[rgb(var(--accent))]" />
              <div class="text-xs">
                <div class="font-semibold text-ink">单独填写 Cookie</div>
                <div class="text-ink-muted mt-0.5">独立保存 115 Cookie，不依赖云锦</div>
              </div>
            </label>
          </div>
        </div>

        <div v-if="settings.app.p115_auth_source === 'manual'" class="space-y-1.5">
          <label class="block text-xs font-semibold text-ink-secondary">115 Cookie（加密存储，只写不读）</label>
          <textarea v-model="settings.app.p115_cookie" rows="3" :placeholder="settings.app.has_p115_cookie ? '已加密保存（留空保持不变，粘贴新值则替换）' : '粘贴 UID=...; CID=...; SEID=...'" class="w-full p-3 rounded-xl font-mono text-xs border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
        </div>

        <div class="space-y-2 pt-2 border-t border-subtle">
          <div class="text-sm font-semibold text-ink">115 访问方式</div>
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-2">
            <label v-for="opt in [{ v: 'auto', l: '自动（推荐）', d: 'CD2 在线优先用 CD2，否则直连' }, { v: 'cd2', l: '仅 CD2', d: '全部经 CloudDrive2 访问' }, { v: 'p115', l: '仅 115 直连', d: '直接使用 115 接口' }]" :key="opt.v" class="flex items-start gap-2 p-3 rounded-xl border cursor-pointer transition" :class="settings.app.p115_access_mode === opt.v ? 'border-accent bg-accent/5' : 'border-subtle'">
              <input v-model="settings.app.p115_access_mode" type="radio" :value="opt.v" class="mt-0.5 accent-[rgb(var(--accent))]" />
              <div class="text-xs">
                <div class="font-semibold text-ink">{{ opt.l }}</div>
                <div class="text-ink-muted mt-0.5">{{ opt.d }}</div>
              </div>
            </label>
          </div>
        </div>

        <div class="space-y-3 pt-2 border-t border-subtle">
          <label class="flex items-center gap-2 text-sm font-semibold text-ink cursor-pointer">
            <ToggleSwitch v-model="settings.cd2.enabled" />
            <span>启用 CloudDrive2（CD2）连接</span>
          </label>
          <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div>
              <label class="block text-xs font-semibold text-ink-secondary mb-1">CD2 地址</label>
              <input v-model="settings.cd2.address" placeholder="http://192.168.1.10:19798" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
            </div>
            <div>
              <label class="block text-xs font-semibold text-ink-secondary mb-1">115 在 CD2 中的根目录</label>
              <input v-model="settings.cd2.root_path" placeholder="/115open" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
            </div>
            <div>
              <label class="block text-xs font-semibold text-ink-secondary mb-1">CD2 用户名</label>
              <input v-model="settings.cd2.username" class="w-full h-10 px-3 rounded-xl text-sm border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
            </div>
            <div>
              <label class="block text-xs font-semibold text-ink-secondary mb-1">CD2 密码</label>
              <input v-model="settings.cd2.password" type="password" :placeholder="settings.cd2.has_password ? '已加密保存（留空保持不变）' : '输入密码'" class="w-full h-10 px-3 rounded-xl text-sm border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
            </div>
          </div>
        </div>

        <div class="flex items-center gap-2.5 flex-wrap pt-1">
          <button type="button" :disabled="saving" class="h-10 px-4 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg text-sm font-semibold disabled:opacity-50 cursor-pointer" @click="saveP115AndCD2">
            {{ saving ? '保存中...' : '保存设置' }}
          </button>
          <button type="button" :disabled="testingCD2" class="h-10 px-4 rounded-xl border border-subtle bg-surface hover:border-strong text-sm font-semibold disabled:opacity-50 cursor-pointer" @click="testCD2">
            {{ testingCD2 ? '测试中...' : '测试 CD2 连接' }}
          </button>
        </div>
      </div>

      <!-- 115 Risk Telemetry -->
      <div class="loom-card rounded-2xl p-4 grid grid-cols-3 gap-3 text-xs">
        <div class="rounded-xl bg-subtle/50 border border-subtle p-3">
          <div class="text-ink-muted">熔断状态</div>
          <div class="font-semibold mt-1" :class="overview.p115_risk?.circuit_open ? 'text-red-600' : 'text-emerald-600'">
            {{ overview.p115_risk?.circuit_open ? '冷却中' : '正常闭合' }}
          </div>
        </div>
        <div class="rounded-xl bg-subtle/50 border border-subtle p-3">
          <div class="text-ink-muted">小时预算</div>
          <div class="font-mono font-semibold text-ink mt-1">{{ overview.p115_risk?.hour_used || 0 }} / {{ overview.p115_risk?.hour_limit || 200 }}</div>
        </div>
        <div class="rounded-xl bg-subtle/50 border border-subtle p-3">
          <div class="text-ink-muted">日预算</div>
          <div class="font-mono font-semibold text-ink mt-1">{{ overview.p115_risk?.day_used || 0 }} / {{ overview.p115_risk?.day_limit || 1200 }}</div>
        </div>
      </div>
    </div>

    <!-- 3. 整理目标库 -->
    <div v-else-if="activeId === 'library'" class="loom-card rounded-2xl p-5 space-y-5">
      <div class="rounded-xl bg-subtle/50 border border-subtle p-3.5 space-y-1.5 text-xs">
        <div class="font-semibold text-ink">当前生效目标库</div>
        <div class="text-ink-secondary">
          115（经 CD2）：<span class="font-mono text-ink font-semibold">{{ overview.effective_library_roots?.cd2?.root || '/' }}</span>
          <span class="text-ink-muted">（{{ overview.effective_library_roots?.cd2?.source || '默认' }}）</span>
        </div>
        <div class="text-ink-secondary">
          115（直连 CID）：<span class="font-mono text-ink font-semibold">{{ overview.effective_library_roots?.p115?.root || '0' }}</span>
          <span class="text-ink-muted">（{{ overview.effective_library_roots?.p115?.source || '默认' }}）</span>
        </div>
        <div class="text-ink-secondary">
          本地存储：<span class="font-mono text-ink font-semibold">{{ overview.effective_library_roots?.local?.root || '/media' }}</span>
          <span class="text-ink-muted">（{{ overview.effective_library_roots?.local?.source || '默认' }}）</span>
        </div>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label class="block text-xs font-semibold text-ink-secondary mb-1.5">115 目标库路径（CD2 路径，留空使用云锦根目录）</label>
          <input v-model="settings.cd2.library_root" placeholder="例如 /115open/影视库" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
        </div>
        <div>
          <label class="block text-xs font-semibold text-ink-secondary mb-1.5">115 目标库 CID（直连模式，留空使用云锦根目录）</label>
          <input v-model="settings.app.p115_library_root_cid" placeholder="0 表示 115 根目录" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
        </div>
        <div class="md:col-span-2">
          <label class="block text-xs font-semibold text-ink-secondary mb-1.5">本地目标库目录</label>
          <input v-model="settings.app.local_library_root" placeholder="/media" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
        </div>
      </div>

      <div class="flex items-center gap-2.5 flex-wrap">
        <button type="button" :disabled="saving" class="h-10 px-4 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg text-sm font-semibold disabled:opacity-50 cursor-pointer" @click="saveLibraryRoots">
          {{ saving ? '保存中...' : '保存目标库' }}
        </button>
        <button type="button" class="h-10 px-4 rounded-xl border border-subtle bg-surface hover:border-strong text-xs font-semibold cursor-pointer" @click="copyLoomCloudRootToSorter">
          使用云锦的云端根目录
        </button>
      </div>
    </div>

    <!-- 4. 回收站设置 -->
    <div v-else-if="activeId === 'trash'" class="loom-card rounded-2xl p-5 space-y-4">
      <div class="max-w-sm">
        <label class="block text-sm font-semibold text-ink-secondary mb-1.5">回收站文件保留天数（7–90 天）</label>
        <input v-model.number="settings.app.trash_retention_days" type="number" min="7" max="90" class="w-full h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60 focus:bg-surface focus:outline-none focus:border-accent" />
      </div>
      <p class="text-xs text-ink-muted">整理过程中判定的垃圾文件会先移入 `.sorter-trash` 回收站，随时可前往「记录 → 回收站」恢复或永久删除。</p>
      <button type="button" :disabled="saving" class="h-10 px-4 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg text-sm font-semibold disabled:opacity-50 cursor-pointer" @click="saveTrashSettings">
        {{ saving ? '保存中...' : '保存设置' }}
      </button>
    </div>

    <!-- 5. 辅助工具 -->
    <div v-else-if="activeId === 'tools'" class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <div class="loom-card rounded-2xl p-5 space-y-3">
        <div class="flex items-center justify-between gap-2">
          <div class="text-sm font-semibold text-ink">日期目录折叠归档</div>
          <ToggleSwitch :model-value="pluginsState.date_folder?.enabled !== false" @update:model-value="(v) => toggleToolPlugin('date_folder', v)" />
        </div>
        <p class="text-xs text-ink-muted leading-relaxed">基于已有扫描快照，将超过指定保留天数的 YYYY-MM-DD 目录按「年/年月」归档整理，生成草稿后确认执行。</p>
        <button type="button" class="h-9 px-3.5 rounded-xl bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="foldDrawerOpen = true">打开日期归档</button>
      </div>
      <div class="loom-card rounded-2xl p-5 space-y-3">
        <div class="flex items-center justify-between gap-2">
          <div class="text-sm font-semibold text-ink">115 目录树离线导入</div>
          <ToggleSwitch :model-value="pluginsState.tree_offline?.enabled !== false" @update:model-value="(v) => toggleToolPlugin('tree_offline', v)" />
        </div>
        <p class="text-xs text-ink-muted leading-relaxed">粘贴 115 导出的目录树文本，零云端接口请求即可生成离线整理预览草稿。</p>
        <button type="button" class="h-9 px-3.5 rounded-xl bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="treeDrawerOpen = true">打开目录树导入</button>
      </div>
    </div>

    <!-- 6. 高级：数据源与全量扫描 -->
    <div v-else-if="activeId === 'sources'" class="space-y-4">
      <div class="loom-card rounded-2xl p-5 space-y-3">
        <div class="text-sm font-semibold text-ink">添加数据源</div>
        <div class="grid grid-cols-1 sm:grid-cols-4 gap-2.5">
          <input v-model="newSource.name" placeholder="名称（如 115 解压目录）" class="h-9 px-3 rounded-xl text-xs border border-subtle bg-subtle/60" />
          <select v-model="newSource.backend" class="h-9 px-3 rounded-xl text-xs border border-subtle bg-subtle/60">
            <option value="local">本地目录</option>
            <option value="cd2">115（经 CD2）</option>
            <option value="p115">115（直连 CID）</option>
          </select>
          <input v-model="newSource.root_ref" placeholder="目录路径或 CID" class="h-9 px-3 rounded-xl text-xs font-mono border border-subtle bg-subtle/60" />
          <button type="button" :disabled="saving" class="h-9 px-3.5 rounded-xl bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="addSource">添加数据源</button>
        </div>
      </div>
      <div class="loom-card rounded-2xl divide-y divide-[var(--border-subtle)] overflow-hidden">
        <div v-if="!sources.length" class="p-6 text-center text-xs text-ink-muted">暂无固定数据源。</div>
        <div v-for="s in sources" :key="s.id" class="p-4 flex items-center justify-between gap-3 flex-wrap text-xs">
          <div>
            <div class="font-semibold text-ink">{{ s.name }} <span class="font-mono text-ink-muted">[{{ s.backend }}]</span></div>
            <div class="font-mono text-ink-muted mt-0.5">{{ s.root_ref }}</div>
          </div>
          <div class="flex items-center gap-2">
            <button type="button" :disabled="scanningId === s.id" class="h-8 px-3 rounded-lg border border-accent/35 bg-accent/10 text-accent font-semibold cursor-pointer" @click="scanSource(s)">
              {{ scanningId === s.id ? '扫描中...' : '立即扫描' }}
            </button>
            <button type="button" class="h-8 px-3 rounded-lg border border-subtle text-red-600 hover:bg-red-500/10 font-medium cursor-pointer" @click="deleteSource(s.id)">删除</button>
          </div>
        </div>
      </div>
    </div>

    <!-- 7. 高级：Git 同步与外部提案 -->
    <div v-else-if="activeId === 'git_external'" class="space-y-4">
      <div class="loom-card rounded-2xl p-5 space-y-4">
        <label class="flex items-center gap-2 text-sm font-semibold text-ink cursor-pointer">
          <ToggleSwitch v-model="settings.git.enabled" />
          <span>启用 Git 目录树与方案同步</span>
        </label>
        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <input v-model="settings.git.repo" placeholder="仓库（owner/repo）" class="h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60" />
          <input v-model="settings.git.branch" placeholder="分支（默认 main）" class="h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60" />
          <input v-model="settings.git.token" type="password" :placeholder="settings.git.has_token ? 'Token 已加密保存（留空不变）' : 'GitHub PAT Token'" class="h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60" />
          <input v-model="settings.git.proxy_url" placeholder="HTTP 代理（可选）" class="h-10 px-3 rounded-xl text-sm font-mono border border-subtle bg-subtle/60" />
        </div>
        <button type="button" :disabled="saving" class="h-9 px-4 rounded-xl bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="saveGitSettings">保存 Git 设置</button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div class="loom-card rounded-2xl p-5 space-y-2.5">
          <div class="text-sm font-semibold text-ink">导入外部整理提案（JSON）</div>
          <textarea v-model="proposalJSON" rows="5" placeholder="粘贴外部生成的整理提案 JSON..." class="w-full p-3 rounded-xl font-mono text-xs border border-subtle bg-subtle/60" />
          <button type="button" :disabled="saving || !proposalJSON.trim()" class="h-9 px-3.5 rounded-xl bg-accent text-accent-fg text-xs font-semibold disabled:opacity-45 cursor-pointer" @click="importProposal">导入为草稿</button>
        </div>
        <div class="loom-card rounded-2xl p-5 space-y-2.5">
          <div class="text-sm font-semibold text-ink">旧版规则迁移解码（LOOM1）</div>
          <textarea v-model="loom1Text" rows="5" placeholder="粘贴旧版编码文本..." class="w-full p-3 rounded-xl font-mono text-xs border border-subtle bg-subtle/60" />
          <button type="button" :disabled="!loom1Text.trim()" class="h-9 px-3.5 rounded-xl border border-subtle bg-surface hover:border-strong text-xs font-semibold cursor-pointer" @click="decodeLoom1">解码预览</button>
          <pre v-if="decodeResult" class="text-[11px] font-mono bg-subtle/60 p-2.5 rounded-lg overflow-auto max-h-36">{{ JSON.stringify(decodeResult, null, 2) }}</pre>
        </div>
      </div>
    </div>

    <!-- 8. 高级：媒体库 SHA1 索引 -->
    <div v-else-if="activeId === 'library_index'" class="loom-card rounded-2xl p-5 space-y-4">
      <div class="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs">
        <div v-for="b in [{ k: 'cd2', l: '115（经 CD2）', n: overview.library_index?.cd2 || 0 }, { k: 'p115', l: '115（直连）', n: overview.library_index?.p115 || 0 }, { k: 'local', l: '本地媒体库', n: overview.library_index?.local || 0 }]" :key="b.k" class="rounded-xl border border-subtle bg-subtle/40 p-4 space-y-2.5">
          <div class="font-semibold text-ink">{{ b.l }}</div>
          <div class="text-2xl font-mono font-semibold text-ink">{{ b.n }}</div>
          <button type="button" :disabled="syncingIdx === b.k" class="h-8 px-3 rounded-lg bg-accent text-accent-fg font-semibold disabled:opacity-50 cursor-pointer" @click="syncLibraryIndex(b.k)">
            {{ syncingIdx === b.k ? '同步中...' : '同步索引' }}
          </button>
        </div>
      </div>
    </div>

    <!-- 9. 高级：API 访问令牌 -->
    <div v-else-if="activeId === 'tokens'" class="loom-card rounded-2xl p-5 space-y-4">
      <div class="flex gap-2">
        <input v-model="newTokenName" placeholder="令牌备注名（如 自动化脚本）" class="flex-1 min-w-0 h-10 px-3 rounded-xl text-sm border border-subtle bg-subtle/60" />
        <button type="button" :disabled="saving" class="shrink-0 h-10 px-4 rounded-xl bg-accent text-accent-fg text-xs font-semibold cursor-pointer" @click="createToken">生成新令牌</button>
      </div>
      <div v-if="createdPlainToken" class="p-3.5 rounded-xl bg-emerald-500/10 border border-emerald-500/30 space-y-2 text-xs">
        <div class="font-semibold text-emerald-700 dark:text-emerald-300">新令牌仅显示这一次，请立即复制保存：</div>
        <div class="flex items-center gap-2">
          <code class="flex-1 min-w-0 font-mono break-all bg-surface px-2.5 py-1.5 rounded-lg border border-subtle">{{ createdPlainToken }}</code>
          <button type="button" class="shrink-0 h-8 px-3 rounded-lg bg-emerald-600 text-white font-semibold cursor-pointer" @click="copyText(createdPlainToken)">复制</button>
        </div>
      </div>
      <div v-if="!tokens.length" class="py-5 text-center text-xs text-ink-muted border border-dashed border-subtle rounded-xl">暂无外部访问令牌（当前局域网免鉴权）</div>
      <div v-else class="space-y-2">
        <div v-for="t in tokens" :key="t.id" class="flex items-center justify-between gap-2 px-3.5 py-2.5 rounded-xl border border-subtle text-xs">
          <div>
            <div class="font-semibold text-ink">{{ t.name }}</div>
            <div class="font-mono text-ink-muted">{{ t.prefix }}</div>
          </div>
          <button type="button" class="text-rose-500 font-semibold cursor-pointer" @click="deleteToken(t.id)">吊销</button>
        </div>
      </div>
    </div>

    <TreeOfflineDrawer :open="treeDrawerOpen" @close="treeDrawerOpen = false" @toast="(m, t) => emit('toast', m, t)" @open-records="emit('open-records')" />
    <DateFoldDrawer :open="foldDrawerOpen" @close="foldDrawerOpen = false" @toast="(m, t) => emit('toast', m, t)" @open-records="emit('open-records')" />
  </div>
</template>
