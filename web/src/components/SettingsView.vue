<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'
import LoomIcon from './LoomIcon.vue'

const emit = defineEmits(['toast', 'refresh-overview'])

const bridge = ref({ available: false })
const sorterDataDir = ref('')
const app = ref({ local_media_root: '', local_library_root: '', p115_library_root_cid: '0', trash_retention_days: 30, ocr_url: '', has_p115_cookie: false, p115_source: 'none', p115_cookie: '' })
const handoff = ref({ enabled: true, handoff_dir: '', loom_url: '', poll_minutes: 10, has_loom_token: false, loom_token: '', has_webhook_secret: false, webhook_secret: '' })
const git = ref({ enabled: false, repo: '', branch: 'main', trees_dir: 'trees', plans_dir: 'plans', proxy_url: '', auto_clean_after_exec: false, has_token: false, token: '' })
const tokens = ref([])
const newTokenName = ref('')
const createdPlaintext = ref('')
const legacyJson = ref('')
const migrationReport = ref(null)
const saving = ref(false)
const syncingBridge = ref(false)

async function load() {
  try {
    const [st, tk] = await Promise.all([api('/api/v1/settings'), api('/api/v1/tokens')])
    bridge.value = st.loom_bridge || { available: false }
    sorterDataDir.value = st.sorter_data_dir || ''
    app.value = { ...app.value, ...st.app, p115_cookie: '' }
    handoff.value = { ...handoff.value, ...st.handoff, loom_token: '', webhook_secret: '' }
    git.value = { ...git.value, ...st.git, token: '' }
    tokens.value = tk.items || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function syncBridgeNow() {
  syncingBridge.value = true
  try {
    bridge.value = await api('/api/v1/loom-bridge/sync', { method: 'POST' })
    emit('toast', bridge.value.available ? '已从共享 /data/loom.db 完成热同步' : (bridge.value.error || '未检测到 loom.db'))
    await load()
    emit('refresh-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    syncingBridge.value = false
  }
}

async function saveAll() {
  saving.value = true
  try {
    await api('/api/v1/settings', { method: 'PUT', body: { app: app.value, handoff: handoff.value, git: git.value } })
    emit('toast', '设置已保存（敏感凭据已 AES-256-GCM 密封）')
    await load()
    emit('refresh-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function syncIndex(backend) {
  try {
    const res = await api('/api/v1/library-index/sync', { method: 'POST', body: { backend } })
    emit('toast', `成品库 SHA1 索引同步完成: ${res.indexed} 项`)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function createToken() {
  try {
    const res = await api('/api/v1/tokens', { method: 'POST', body: { name: newTokenName.value || 'API 令牌' } })
    createdPlaintext.value = res.plaintext
    newTokenName.value = ''
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function deleteToken(id) {
  await api(`/api/v1/tokens/${id}`, { method: 'DELETE' })
  await load()
}

async function importLegacy() {
  if (!legacyJson.value.trim()) return
  try {
    const res = await api('/api/v1/migration/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: legacyJson.value
    })
    migrationReport.value = res
    emit('toast', `旧整理配置迁移完成，已生成规则集 v${res.ruleset_version}`)
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div class="space-y-4 max-w-4xl">
    <!-- 1. Loom Shared /data Bridge Panel -->
    <section class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex items-center gap-2">
          <LoomIcon name="link" :size="16" class="text-accent" />
          <h3 class="text-sm font-semibold text-ink">Loom 共享 /data 只读桥接</h3>
          <span
            class="px-2 py-0.5 rounded-full text-[11px] font-medium"
            :class="bridge.available ? 'bg-emerald-500/10 text-emerald-600' : 'bg-subtle text-ink-muted'"
          >
            {{ bridge.available ? '已自动热同步' : '未检测到 loom.db' }}
          </span>
        </div>
        <button
          type="button"
          :disabled="syncingBridge"
          class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs hover:border-strong flex items-center gap-1.5"
          @click="syncBridgeNow"
        >
          <LoomIcon name="refresh" :size="13" :class="syncingBridge ? 'animate-spin' : ''" />
          <span>立即同步</span>
        </button>
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-2.5 text-xs font-mono bg-subtle/40 rounded-lg p-3">
        <div><span class="text-ink-muted">Loom DB:</span> {{ bridge.db_path || '--' }}</div>
        <div><span class="text-ink-muted">Sorter 隔离目录:</span> {{ sorterDataDir || '--' }}</div>
        <div>
          <span class="text-ink-muted">115 Cookie 来源:</span>
          {{ app.p115_source === 'loom_bridge' ? 'Loom 自动热同步' : app.p115_source === 'manual' ? 'Sorter 手动覆盖' : '未配置' }}
        </div>
        <div><span class="text-ink-muted">最近同步:</span> {{ fmtTime(bridge.last_synced_at) }}</div>
        <div v-if="bridge.available"><span class="text-ink-muted">115 根 CID:</span> {{ bridge.cloud_root_cid || '0' }} ({{ bridge.cloud_root_name || '根目录' }})</div>
        <div v-if="bridge.available"><span class="text-ink-muted">解压输出 CID:</span> {{ bridge.extract_output_cid || '--' }} ({{ bridge.extract_output_name || '--' }})</div>
        <div v-if="bridge.available"><span class="text-ink-muted">原包留存 CID:</span> {{ bridge.original_archive_cid || '--' }}</div>
        <div v-if="bridge.available"><span class="text-ink-muted">活跃任务锁:</span> {{ bridge.active_task_count || 0 }} 个 ({{ (bridge.active_locked_cids || []).join(', ') || '无' }})</div>
        <div v-if="bridge.cookie_decrypt_error" class="md:col-span-2 text-red-600">{{ bridge.cookie_decrypt_error }}</div>
        <div v-if="!bridge.available && bridge.error" class="md:col-span-2 text-ink-muted">{{ bridge.error }}</div>
      </div>
    </section>

    <!-- 2. Storage & 115 Settings -->
    <section class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold text-ink">后端存储、115 连接与成品库 SHA1 索引</h3>
        <button type="button" :disabled="saving" class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold" @click="saveAll">
          {{ saving ? '保存中...' : '保存全部设置' }}
        </button>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
        <label class="space-y-1">
          <span class="text-ink-muted">本地允许硬根 (MEDIA_ROOT)</span>
          <input v-model="app.local_media_root" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">本地媒体库输出根</span>
          <input v-model="app.local_library_root" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">115 媒体库根 CID（留 0 则自动继承 Loom 根 CID）</span>
          <input v-model="app.p115_library_root_cid" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">回收站保留天数 (7 到 90)</span>
          <input v-model.number="app.trash_retention_days" type="number" min="7" max="90" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono num-tabular" />
        </label>
        <label class="space-y-1 md:col-span-2">
          <span class="text-ink-muted">115 手动 Cookie 覆盖（只写不回显 · {{ app.has_p115_cookie ? '已手动设置' : '使用 Loom 热同步或未设置' }}）</span>
          <input v-model="app.p115_cookie" type="password" placeholder="留空则自动使用 Loom 热同步 Cookie，粘贴新 Cookie 可手动覆盖" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
        <label class="space-y-1 md:col-span-2">
          <span class="text-ink-muted">可选 OCR 侧车地址</span>
          <input v-model="app.ocr_url" placeholder="http://sorter-ocr:8080" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
      </div>
      <div class="flex flex-wrap gap-2 pt-1">
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle text-xs hover:border-strong" @click="syncIndex('local')">同步本地成品库 SHA1 索引</button>
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle text-xs hover:border-strong" @click="syncIndex('p115')">同步 115 成品库 SHA1 索引</button>
      </div>
    </section>

    <!-- 3. Handoff & Git Sync -->
    <section class="loom-panel rounded-xl p-4 space-y-3">
      <h3 class="text-sm font-semibold text-ink">Handoff 通道与 Git 外部协作</h3>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3 text-xs">
        <label class="space-y-1">
          <span class="text-ink-muted">Loom Handoff 目录</span>
          <input v-model="handoff.handoff_dir" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">Loom HTTP 地址（跨主机可选）</span>
          <input v-model="handoff.loom_url" placeholder="http://loom:5656" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">Git 仓库 (owner/repo)</span>
          <input v-model="git.repo" placeholder="user/loom-plans" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">Git 代理地址</span>
          <input v-model="git.proxy_url" placeholder="http://proxy:7890" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1 md:col-span-2">
          <span class="text-ink-muted">Git Token（{{ git.has_token ? '已密封设置' : '未设置' }}）</span>
          <input v-model="git.token" type="password" placeholder="留空保持不变" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
      </div>
    </section>

    <!-- 4. API Tokens & Legacy Migration -->
    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <section class="loom-panel rounded-xl p-4 space-y-3">
        <h3 class="text-sm font-semibold text-ink">API 令牌</h3>
        <div class="flex gap-2">
          <input v-model="newTokenName" placeholder="令牌备注名" class="flex-1 h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
          <button type="button" class="h-8 px-3 rounded-lg bg-accent text-white text-xs font-medium" @click="createToken">生成</button>
        </div>
        <div v-if="createdPlaintext" class="p-2.5 rounded-lg bg-emerald-500/10 border border-emerald-500/30 text-xs font-mono break-all">
          新令牌（仅显示一次）: {{ createdPlaintext }}
        </div>
        <div class="divide-y divide-subtle text-xs">
          <div v-for="t in tokens" :key="t.id" class="py-2 flex items-center justify-between">
            <span>{{ t.name }}</span>
            <button type="button" class="text-red-600 hover:underline" @click="deleteToken(t.id)">吊销</button>
          </div>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-3">
        <h3 class="text-sm font-semibold text-ink">导入旧整理配置 (Legacy Migration)</h3>
        <textarea v-model="legacyJson" rows="3" placeholder="粘贴 Loom v2 导出的 legacy-organize-export JSON" class="w-full p-2.5 rounded-lg border border-subtle bg-surface font-mono text-xs" />
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle hover:border-strong text-xs" @click="importLegacy">导入并生成规则集</button>
        <div v-if="migrationReport" class="text-xs text-emerald-600 font-mono">已导入至规则集 v{{ migrationReport.ruleset_version }}</div>
      </section>
    </div>
  </div>
</template>
