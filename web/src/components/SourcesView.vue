<script setup>
import { ref, onMounted } from 'vue'
import { api, fmtTime } from '../api'

const emit = defineEmits(['toast', 'plan-created', 'open-plan'])

const sources = ref([])
const scans = ref([])
const inbox = ref([])
const loading = ref(false)
const scanning = ref(false)

const newSrc = ref({ name: '', kind: 'manual', backend: 'local', root_ref: '', cron_expr: '', policy: 'plan_only', enabled: true })
const quickScan = ref({ backend: 'local', root_ref: '', compute_local_sha1: true, max_dirs: 80, max_items: 1500 })
const textTreeInput = ref('')
const textTreeRoot = ref('0')

async function refresh() {
  loading.value = true
  try {
    const [s, sc, hb] = await Promise.all([
      api('/api/v1/sources'),
      api('/api/v1/scans'),
      api('/api/v1/handoff/inbox')
    ])
    sources.value = s.items || []
    scans.value = sc.items || []
    inbox.value = hb.items || []
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    loading.value = false
  }
}

async function saveSource() {
  if (!newSrc.value.name || !newSrc.value.root_ref) {
    emit('toast', '请填写来源名称与目录引用', 'error')
    return
  }
  try {
    await api('/api/v1/sources', { method: 'POST', body: newSrc.value })
    emit('toast', '来源已保存')
    newSrc.value = { name: '', kind: 'manual', backend: 'local', root_ref: '', cron_expr: '', policy: 'plan_only', enabled: true }
    await refresh()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function deleteSource(id) {
  try {
    await api(`/api/v1/sources/${id}`, { method: 'DELETE' })
    emit('toast', '来源已删除')
    await refresh()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function runScan(payload) {
  scanning.value = true
  try {
    const res = await api('/api/v1/scans', { method: 'POST', body: payload })
    emit('toast', `扫描完成：${res.snapshot.item_count} 项${res.job.truncated ? '（已截断，可续扫）' : ''}`)
    const preview = await api('/api/v1/plans/preview', { method: 'POST', body: { snapshot_id: res.snapshot.id } })
    emit('plan-created', preview.plan.id)
    await refresh()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    scanning.value = false
  }
}

async function pollHandoff() {
  try {
    const res = await api('/api/v1/handoff/poll', { method: 'POST' })
    emit('toast', `交接对账完成：新处理 ${res.count} 条 Manifest`)
    await refresh()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function importTextTree() {
  if (!textTreeInput.value.trim()) return
  try {
    const res = await api(`/api/v1/external/import-tree?root_ref=${encodeURIComponent(textTreeRoot.value)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'text/plain; charset=utf-8' },
      body: textTreeInput.value
    })
    emit('toast', `文本树解析完成：${res.snapshot.item_count} 项`)
    const preview = await api('/api/v1/plans/preview', { method: 'POST', body: { snapshot_id: res.snapshot.id } })
    emit('plan-created', preview.plan.id)
    textTreeInput.value = ''
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(refresh)
</script>

<template>
  <div class="space-y-5">
    <!-- Quick Scan Card -->
    <section class="loom-panel rounded-xl p-4 space-y-3">
      <div class="flex items-center justify-between">
        <h3 class="text-sm font-semibold text-ink">快速扫描并生成 Dry-run 预览计划</h3>
        <span class="text-xs text-ink-muted">只读遍历 · 支持预算截断与续扫</span>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-[120px_1fr_auto] gap-2.5">
        <select v-model="quickScan.backend" class="h-9 px-2.5 rounded-lg border border-subtle bg-surface text-sm">
          <option value="local">NAS 本地</option>
          <option value="p115">115 网盘</option>
        </select>
        <input
          v-model="quickScan.root_ref"
          :placeholder="quickScan.backend === 'local' ? '输入本地目录路径（如 /media/解压输出）' : '输入 115 目录 CID（如 123456）'"
          class="h-9 px-3 rounded-lg border border-subtle bg-surface text-sm"
        />
        <button
          type="button"
          :disabled="scanning"
          class="h-9 px-4 rounded-lg bg-accent text-white text-sm font-medium hover:opacity-90 disabled:opacity-50"
          @click="runScan(quickScan)"
        >
          {{ scanning ? '扫描中...' : '扫描并预览' }}
        </button>
      </div>
    </section>

    <!-- Handoff Inbox -->
    <section class="loom-panel rounded-xl overflow-hidden">
      <div class="px-4 py-3 border-b border-subtle flex items-center justify-between">
        <div>
          <h3 class="text-sm font-semibold text-ink">Loom 交接收件箱（loom.handoff/v1）</h3>
          <p class="text-xs text-ink-muted">交接仅触发扫描与计划草稿，严格遵守 S-SAF-06 不越权写盘</p>
        </div>
        <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs font-medium hover:border-strong" @click="pollHandoff">
          立即拉取对账
        </button>
      </div>
      <div v-if="!inbox.length" class="p-6 text-center text-xs text-ink-muted">暂无已消费的 Loom Handoff Manifest</div>
      <div v-else class="divide-y divide-[var(--border-subtle)]">
        <div v-for="m in inbox" :key="m.manifest_id" class="px-4 py-2.5 flex items-center justify-between gap-3 text-xs">
          <div class="min-w-0">
            <div class="font-mono text-ink truncate">{{ m.manifest_id }} · {{ m.output_ref }}</div>
            <div class="text-ink-muted">{{ m.detail }} · {{ fmtTime(m.consumed_at) }}</div>
          </div>
          <div class="flex items-center gap-2 shrink-0">
            <span class="px-2 py-0.5 rounded-full font-medium" :class="m.status === 'accepted' ? 'bg-emerald-500/10 text-emerald-600' : 'bg-amber-500/10 text-amber-600'">
              {{ m.status }}
            </span>
            <button v-if="m.plan_id" type="button" class="text-accent hover:underline" @click="emit('open-plan', m.plan_id)">审阅计划</button>
          </div>
        </div>
      </div>
    </section>

    <!-- Managed Sources + Resumable ScanJobs -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <section class="loom-panel rounded-xl p-4 space-y-3">
        <h3 class="text-sm font-semibold text-ink">手动 / 定时整理来源</h3>
        <div class="grid grid-cols-2 gap-2">
          <input v-model="newSrc.name" placeholder="来源名称" class="h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
          <select v-model="newSrc.kind" class="h-8 px-2 rounded-lg border border-subtle bg-surface text-xs">
            <option value="manual">手动来源</option>
            <option value="schedule">定时来源</option>
          </select>
          <select v-model="newSrc.backend" class="h-8 px-2 rounded-lg border border-subtle bg-surface text-xs">
            <option value="local">local</option>
            <option value="p115">p115</option>
          </select>
          <select v-model="newSrc.policy" class="h-8 px-2 rounded-lg border border-subtle bg-surface text-xs">
            <option value="plan_only">仅生成草稿 (plan_only)</option>
            <option value="auto_safe_only">安全自动执行 (auto_safe_only)</option>
          </select>
          <input v-model="newSrc.root_ref" placeholder="目录路径或 115 CID" class="col-span-2 h-8 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
        </div>
        <button type="button" class="h-8 px-3 rounded-lg bg-accent text-white text-xs font-medium" @click="saveSource">添加来源</button>

        <div class="divide-y divide-[var(--border-subtle)] border-t border-subtle pt-2">
          <div v-for="s in sources" :key="s.id" class="py-2 flex items-center justify-between gap-2 text-xs">
            <div class="min-w-0">
              <div class="font-medium text-ink truncate">{{ s.name }} <span class="text-ink-muted">({{ s.kind }}/{{ s.backend }})</span></div>
              <div class="font-mono text-ink-muted truncate">{{ s.root_ref }}</div>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <button type="button" class="text-accent hover:underline" @click="runScan({ source_id: s.id, compute_local_sha1: s.backend === 'local' })">扫描</button>
              <button type="button" class="text-red-600 hover:underline" @click="deleteSource(s.id)">删除</button>
            </div>
          </div>
        </div>
      </section>

      <section class="loom-panel rounded-xl p-4 space-y-3">
        <h3 class="text-sm font-semibold text-ink">可续扫任务 & 导入 115 导出文本树</h3>
        <div class="space-y-2 max-h-40 overflow-y-auto">
          <div v-for="j in scans" :key="j.id" class="p-2 rounded-lg bg-subtle/50 flex items-center justify-between text-xs">
            <div>
              <div class="font-mono text-ink">{{ j.root_ref }}</div>
              <div class="text-ink-muted">{{ j.status }} · {{ j.cursor?.scanned ?? 0 }} 项 · 请求 {{ j.cursor?.requests ?? 0 }} 次</div>
            </div>
            <button
              v-if="j.truncated"
              type="button"
              class="h-7 px-2.5 rounded bg-amber-500 text-white text-xs font-medium"
              @click="runScan({ resume_job_id: j.id })"
            >
              继续扫描
            </button>
          </div>
        </div>
        <div class="border-t border-subtle pt-3 space-y-2">
          <div class="text-xs font-medium text-ink">导入 115 文本目录树（UTF-8 / UTF-16 自动剥离单根外壳）</div>
          <textarea v-model="textTreeInput" rows="3" placeholder="粘贴 115 导出的目录树文本..." class="w-full p-2 rounded-lg border border-subtle bg-surface font-mono text-xs" />
          <div class="flex items-center gap-2">
            <input v-model="textTreeRoot" placeholder="根 CID (默认 0)" class="h-8 w-36 px-2.5 rounded-lg border border-subtle bg-surface text-xs" />
            <button type="button" class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs font-medium hover:border-strong" @click="importTextTree">
              解析并预览
            </button>
          </div>
        </div>
      </section>
    </div>
  </div>
</template>
