<script setup>
import { ref, onMounted } from 'vue'
import { api } from '../api'

const emit = defineEmits(['toast'])

const app = ref({ local_media_root: '', local_library_root: '', p115_library_root_cid: '0', trash_retention_days: 30, ocr_url: '', has_p115_cookie: false, p115_cookie: '' })
const handoff = ref({ enabled: true, handoff_dir: '', loom_url: '', poll_minutes: 10, has_loom_token: false, loom_token: '', has_webhook_secret: false, webhook_secret: '' })
const git = ref({ enabled: false, repo: '', branch: 'main', trees_dir: 'trees', plans_dir: 'plans', proxy_url: '', auto_clean_after_exec: false, has_token: false, token: '' })
const tokens = ref([])
const newTokenName = ref('')
const createdPlaintext = ref('')
const legacyJson = ref('')
const migrationReport = ref(null)
const saving = ref(false)

async function load() {
  try {
    const [st, tk] = await Promise.all([api('/api/v1/settings'), api('/api/v1/tokens')])
    app.value = { ...app.value, ...st.app, p115_cookie: '' }
    handoff.value = { ...handoff.value, ...st.handoff, loom_token: '', webhook_secret: '' }
    git.value = { ...git.value, ...st.git, token: '' }
    tokens.value = tk.items || []
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function saveAll() {
  saving.value = true
  try {
    await api('/api/v1/settings', { method: 'PUT', body: { app: app.value, handoff: handoff.value, git: git.value } })
    emit('toast', '设置已保存（敏感凭据已 AES-256-GCM 密封）')
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function syncIndex(backend) {
  try {
    const res = await api('/api/v1/library-index/sync', { method: 'POST', body: { backend } })
    emit('toast', `成品库 SHA1 索引同步完成：${res.indexed} 项`)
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
  <div class="space-y-5 max-w-4xl">
    <!-- Storage & 115 -->
    <section class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold text-ink">后端存储、115 连接与成品库 SHA1 索引</h3>
        <button type="button" :disabled="saving" class="h-8 px-4 rounded-lg bg-accent text-white text-xs font-semibold" @click="saveAll">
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
          <span class="text-ink-muted">115 媒体库根 CID</span>
          <input v-model="app.p115_library_root_cid" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">回收站保留天数（7–90）</span>
          <input v-model.number="app.trash_retention_days" type="number" min="7" max="90" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
        <label class="space-y-1 md:col-span-2">
          <span class="text-ink-muted">115 Cookie（只写不回显 · {{ app.has_p115_cookie ? '已密封设置' : '未设置' }}）</span>
          <input v-model="app.p115_cookie" type="password" placeholder="粘贴新 Cookie 以替换，留空则保持不变" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
        <label class="space-y-1 md:col-span-2">
          <span class="text-ink-muted">可选 OCR 侧车地址（仅填充 ocr_summary 事实，不触发破坏性动作）</span>
          <input v-model="app.ocr_url" placeholder="http://sorter-ocr:8080" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
      </div>
      <div class="flex gap-2 pt-1 text-xs">
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle" @click="syncIndex('local')">同步本地成品库 SHA1 索引</button>
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle" @click="syncIndex('p115')">同步 115 成品库 SHA1 索引</button>
      </div>
    </section>

    <!-- Loom Handoff -->
    <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
      <h3 class="text-sm font-semibold text-ink">Loom 交接协作（Handoff Protocol v1）</h3>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <label class="space-y-1">
          <span class="text-ink-muted">共享 Manifest 目录</span>
          <input v-model="handoff.handoff_dir" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">Loom Handoff API 地址（跨机 / 熔断联动）</span>
          <input v-model="handoff.loom_url" placeholder="http://loom:5656" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">Loom 只读 Bearer Token（{{ handoff.has_loom_token ? '已设置' : '未设置' }}）</span>
          <input v-model="handoff.loom_token" type="password" placeholder="输入新令牌" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">Webhook 签名密钥（{{ handoff.has_webhook_secret ? '已设置' : '未设置' }}）</span>
          <input v-model="handoff.webhook_secret" type="password" placeholder="X-Webhook-Secret" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
      </div>
    </section>

    <!-- Git Collaboration -->
    <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
      <h3 class="text-sm font-semibold text-ink">外部 AI / Git 协作（代理严格隔离，不影响 115 直连）</h3>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <label class="space-y-1">
          <span class="text-ink-muted">GitHub 仓库（owner/repo）</span>
          <input v-model="git.repo" placeholder="zaiwuli/sorter-plans" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1">
          <span class="text-ink-muted">仅用于 Git 的 HTTP 代理（可选）</span>
          <input v-model="git.proxy_url" placeholder="http://127.0.0.1:7890" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
        </label>
        <label class="space-y-1 md:col-span-2">
          <span class="text-ink-muted">GitHub Token（AES-256-GCM 密封 · {{ git.has_token ? '已设置' : '未设置' }}）</span>
          <input v-model="git.token" type="password" placeholder="ghp_..." class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
        </label>
      </div>
    </section>

    <!-- API Tokens & Legacy Migration -->
    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
      <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
        <h3 class="text-sm font-semibold text-ink">API 访问令牌（仅展示一次明文）</h3>
        <div class="flex gap-2">
          <input v-model="newTokenName" placeholder="令牌名称" class="flex-1 h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
          <button type="button" class="h-8 px-3 rounded-lg bg-accent text-white" @click="createToken">创建</button>
        </div>
        <div v-if="createdPlaintext" class="p-2.5 rounded bg-amber-500/10 border border-amber-500/40 font-mono break-all">
          请立即复制（关闭后不可再看）：{{ createdPlaintext }}
        </div>
        <div class="divide-y divide-[var(--border-subtle)]">
          <div v-for="t in tokens" :key="t.id" class="py-1.5 flex items-center justify-between">
            <span>{{ t.name }} ({{ t.scope }})</span>
            <button type="button" class="text-red-600 hover:underline" @click="deleteToken(t.id)">吊销</button>
          </div>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-2.5 text-xs">
        <h3 class="text-sm font-semibold text-ink">Loom v1 旧整理配置一次性迁移导入（H-09）</h3>
        <textarea v-model="legacyJson" rows="4" placeholder="粘贴从 Loom v2 下载的 legacy-organize-export JSON..." class="w-full p-2 rounded-lg border border-subtle bg-surface font-mono" />
        <button type="button" class="h-8 px-3 rounded-lg bg-accent text-white" @click="importLegacy">导入并生成迁移报告</button>
        <div v-if="migrationReport" class="p-2.5 rounded bg-subtle/60 space-y-1">
          <div class="font-semibold text-emerald-600">已转换 {{ migrationReport.report.converted_count }} 项 · 需人工核对 {{ migrationReport.report.manual_count }} 项</div>
          <div v-for="(it, i) in migrationReport.report.items" :key="i" class="text-[11px] text-ink-secondary">
            [{{ it.status }}] {{ it.source_key }}: {{ it.detail }}
          </div>
        </div>
      </section>
    </div>
  </div>
</template>
