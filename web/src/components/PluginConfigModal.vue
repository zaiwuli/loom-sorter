<script setup>
import { ref, watch, onMounted, onUnmounted } from 'vue'
import { api, fmtTime } from '../api'
import LoomIcon from './LoomIcon.vue'

const props = defineProps({
  open: { type: Boolean, default: false },
  pluginId: { type: String, default: '' }, // cd2_conn | p115_conn
  overview: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['close', 'toast', 'saved'])

const loading = ref(false)
const saving = ref(false)
const testingCD2 = ref(false)
const cd2TestResult = ref(null)
const syncingBridge = ref(false)
const pairingLoom = ref(false)
const pairResult = ref(null)

const linkForm = ref({
  enabled: false,
  loom_url: '',
  secret: '',
  has_secret: false,
  on_notify_mode: 'queue_only',
  cloud_root_name: '',
  extract_output_name: '',
  last_paired_at: ''
})

const cd2AuthMode = ref('password') // password | token
const cd2Form = ref({
  enabled: true,
  address: 'http://127.0.0.1:19798',
  username: '',
  password: '',
  api_token: '',
  has_password: false,
  has_api_token: false,
  root_path: '/115',
  library_root: '/115',
  p115_mount_prefix: '/115',
  loom_extract_path: '',
  loom_offline_path: '',
  min_interval_ms: 350
})

const bridge = ref({ available: false })
const appForm = ref({
  p115_library_root_cid: '0',
  trash_retention_days: 30,
  has_p115_cookie: false,
  p115_source: 'none',
  p115_cookie: ''
})

async function load() {
  loading.value = true
  cd2TestResult.value = null
  pairResult.value = null
  try {
    const [st, lk] = await Promise.all([api('/api/v1/settings'), api('/api/v1/link')])
    bridge.value = st.loom_bridge || { available: false }
    if (lk) {
      linkForm.value = { ...linkForm.value, ...lk, secret: '' }
    }
    if (st.cd2) {
      cd2Form.value = {
        ...cd2Form.value,
        ...st.cd2,
        password: '',
        api_token: ''
      }
      cd2AuthMode.value = st.cd2.has_api_token && !st.cd2.username ? 'token' : 'password'
    }
    if (st.app) {
      appForm.value = { ...appForm.value, ...st.app, p115_cookie: '' }
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    loading.value = false
  }
}

async function testCD2() {
  testingCD2.value = true
  cd2TestResult.value = null
  try {
    const payload = {
      address: cd2Form.value.address,
      root_path: cd2Form.value.root_path,
      min_interval_ms: cd2Form.value.min_interval_ms
    }
    if (cd2AuthMode.value === 'token') {
      payload.api_token = cd2Form.value.api_token
    } else {
      payload.username = cd2Form.value.username
      payload.password = cd2Form.value.password
    }
    cd2TestResult.value = await api('/api/v1/cd2/test', { method: 'POST', body: payload })
  } catch (e) {
    cd2TestResult.value = { ok: false, error: e.message }
  } finally {
    testingCD2.value = false
  }
}

async function pairLoomNow() {
  pairingLoom.value = true
  pairResult.value = null
  try {
    const res = await api('/api/v1/link/pair', {
      method: 'POST',
      body: {
        loom_url: linkForm.value.loom_url,
        self_url: window.location.origin,
        secret: linkForm.value.secret,
        on_notify_mode: linkForm.value.on_notify_mode
      }
    })
    pairResult.value = res
    if (res.ok) {
      linkForm.value.enabled = true
      emit('toast', `已与 Loom 完成双向配对，同步了 ${res.synced_tasks || 0} 条任务`)
      emit('saved')
    }
  } catch (e) {
    pairResult.value = { ok: false, error: e.message }
  } finally {
    pairingLoom.value = false
  }
}

async function save() {
  saving.value = true
  try {
    if (props.pluginId === 'cd2_conn') {
      await api('/api/v1/settings', {
        method: 'PUT',
        body: {
          cd2: {
            enabled: cd2Form.value.enabled,
            address: cd2Form.value.address,
            username: cd2AuthMode.value === 'password' ? cd2Form.value.username : '',
            password: cd2AuthMode.value === 'password' ? cd2Form.value.password : '',
            api_token: cd2AuthMode.value === 'token' ? cd2Form.value.api_token : '',
            clear_api_token: cd2AuthMode.value === 'password' && cd2Form.value.password !== '',
            root_path: cd2Form.value.root_path,
            library_root: cd2Form.value.library_root,
            p115_mount_prefix: cd2Form.value.p115_mount_prefix || cd2Form.value.root_path,
            loom_extract_path: cd2Form.value.loom_extract_path,
            loom_offline_path: cd2Form.value.loom_offline_path,
            min_interval_ms: Number(cd2Form.value.min_interval_ms) || 350
          }
        }
      })
      emit('toast', 'CloudDrive2 连接设置已保存')
    } else {
      await Promise.all([
        api('/api/v1/settings', { method: 'PUT', body: { app: appForm.value } }),
        api('/api/v1/link', {
          method: 'PUT',
          body: {
            enabled: linkForm.value.enabled,
            loom_url: linkForm.value.loom_url,
            self_url: window.location.origin,
            secret: linkForm.value.secret,
            on_notify_mode: linkForm.value.on_notify_mode
          }
        })
      ])
      emit('toast', 'Loom 联动设置已保存')
    }
    emit('saved')
    emit('close')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function syncBridgeNow() {
  syncingBridge.value = true
  try {
    bridge.value = await api('/api/v1/loom-bridge/sync', { method: 'POST' })
    emit('toast', bridge.value.available ? '已同步 Loom 的 115 登录信息与目录' : '暂未检测到 Loom 数据目录')
    await load()
    emit('saved')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    syncingBridge.value = false
  }
}

watch(
  () => [props.open, props.pluginId],
  ([o]) => {
    if (o) load()
  }
)

function onKeydown(e) {
  if (e.key === 'Escape' && props.open) emit('close')
}
onMounted(() => window.addEventListener('keydown', onKeydown))
onUnmounted(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/50 backdrop-blur-[1px]"
    @click.self="emit('close')"
  >
    <div class="loom-overlay w-full max-w-xl max-h-[88vh] rounded-2xl bg-surface border border-subtle flex flex-col overflow-hidden">
      <!-- Header -->
      <div class="px-5 py-4 border-b border-subtle flex items-start justify-between gap-3">
        <div>
          <h2 class="text-sm font-semibold text-ink">
            {{ pluginId === 'cd2_conn' ? 'CloudDrive2 (CD2) 连接设置' : '115 与 Loom 自动联动' }}
          </h2>
          <p class="text-xs text-ink-muted mt-0.5">
            {{ pluginId === 'cd2_conn' ? '连上 CD2 后，浏览走缓存防风控，整理直接云端秒移' : '默认自动借用 Loom 的 115 登录与目录，无需重复填写' }}
          </p>
        </div>
        <button
          type="button"
          aria-label="关闭弹窗"
          class="h-8 w-8 rounded-lg border border-subtle bg-surface flex items-center justify-center text-ink-muted hover:text-ink cursor-pointer"
          @click="emit('close')"
        >
          <LoomIcon name="close" :size="15" />
        </button>
      </div>

      <!-- Body -->
      <div class="flex-1 overflow-y-auto loom-scroll p-5 space-y-4 text-xs">
        <div v-if="loading" class="py-10 text-center text-ink-muted">正在加载...</div>

        <!-- 1. CD2 Settings (Clean & Minimal) -->
        <template v-else-if="pluginId === 'cd2_conn'">
          <label class="flex items-center justify-between p-3 rounded-xl border border-subtle bg-subtle/25 cursor-pointer">
            <div>
              <div class="font-semibold text-ink">启用 CloudDrive2 浏览与整理</div>
              <div class="text-[11px] text-ink-muted">开启后优先使用 CD2 缓存浏览 115 文件并直接云端移动</div>
            </div>
            <input v-model="cd2Form.enabled" type="checkbox" class="h-4 w-4 rounded" />
          </label>

          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label class="space-y-1 sm:col-span-2">
              <span class="font-medium text-ink-secondary">CD2 访问地址</span>
              <input
                v-model="cd2Form.address"
                placeholder="例如 http://192.168.1.10:19798"
                class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono"
              />
            </label>

            <div class="sm:col-span-2 flex items-center gap-2">
              <span class="text-ink-secondary font-medium">登录方式:</span>
              <div class="inline-flex p-0.5 rounded-lg bg-subtle border border-subtle">
                <button
                  type="button"
                  class="h-7 px-3 rounded-md font-medium cursor-pointer"
                  :class="cd2AuthMode === 'password' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary'"
                  @click="cd2AuthMode = 'password'"
                >
                  账号密码
                </button>
                <button
                  type="button"
                  class="h-7 px-3 rounded-md font-medium cursor-pointer"
                  :class="cd2AuthMode === 'token' ? 'bg-surface text-ink shadow-sm' : 'text-ink-secondary'"
                  @click="cd2AuthMode = 'token'"
                >
                  访问密钥
                </button>
              </div>
            </div>

            <template v-if="cd2AuthMode === 'password'">
              <label class="space-y-1">
                <span class="font-medium text-ink-secondary">CD2 账号</span>
                <input v-model="cd2Form.username" placeholder="登录邮箱或用户名" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface" />
              </label>
              <label class="space-y-1">
                <span class="font-medium text-ink-secondary">CD2 密码 {{ cd2Form.has_password ? '（已保存）' : '' }}</span>
                <input v-model="cd2Form.password" type="password" placeholder="留空保持不变" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface" />
              </label>
            </template>
            <label v-else class="space-y-1 sm:col-span-2">
              <span class="font-medium text-ink-secondary">CD2 访问密钥 {{ cd2Form.has_api_token ? '（已保存）' : '' }}</span>
              <input v-model="cd2Form.api_token" type="password" placeholder="粘贴 CD2 后台生成的密钥" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
            </label>

            <label class="space-y-1">
              <span class="font-medium text-ink-secondary">115 在 CD2 里的挂载根目录</span>
              <input v-model="cd2Form.root_path" placeholder="/open115 或 /115" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
              <span class="block text-[11px] text-ink-muted">你在 CD2 里看到的 115 顶层目录名</span>
            </label>
            <label class="space-y-1">
              <span class="font-medium text-ink-secondary">整理后的成品总目录</span>
              <input v-model="cd2Form.library_root" placeholder="/open115/媒体库" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
              <div class="flex flex-wrap gap-1.5 pt-0.5">
                <button
                  type="button"
                  class="px-2 py-0.5 rounded bg-subtle hover:bg-accent/10 hover:text-accent text-[11px] cursor-pointer"
                  @click="cd2Form.library_root = cd2Form.root_path || '/open115'"
                >
                  直接放在 115 根目录
                </button>
                <button
                  v-if="bridge.available && bridge.cloud_root_name"
                  type="button"
                  class="px-2 py-0.5 rounded bg-accent/10 text-accent hover:bg-accent/15 text-[11px] cursor-pointer"
                  @click="cd2Form.library_root = `${(cd2Form.root_path || '/open115').replace(/\/+$/, '')}/${bridge.cloud_root_name}`"
                >
                  同步用 Loom 根目录 ({{ bridge.cloud_root_name }})
                </button>
              </div>
            </label>
            <div class="sm:col-span-2 rounded-lg bg-subtle/35 border border-subtle px-3 py-2 text-[11px] text-ink-secondary leading-relaxed">
              <strong class="text-ink">举例说明：</strong>
              如果某文件命中规则「归类到 <code class="font-mono text-ink">主题视频/私拍泄密</code>」，整理后它会被移动到：
              <div class="font-mono text-accent mt-0.5 break-all">
                {{ (cd2Form.library_root || cd2Form.root_path || '/open115').replace(/\/+$/, '') }}/主题视频/私拍泄密/文件名.mp4
              </div>
            </div>
          </div>

          <!-- Test Connection -->
          <div class="rounded-xl border border-subtle p-3.5 bg-subtle/20 space-y-2">
            <div class="flex items-center justify-between gap-2">
              <span class="font-medium text-ink">填完先测一下能不能连上</span>
              <button
                type="button"
                :disabled="testingCD2"
                class="h-8 px-3.5 rounded-lg border border-accent text-accent bg-accent/5 hover:bg-accent/10 font-semibold cursor-pointer disabled:opacity-50"
                @click="testCD2"
              >
                {{ testingCD2 ? '测试中...' : '测试连接' }}
              </button>
            </div>
            <div v-if="cd2TestResult" class="p-2.5 rounded-lg border text-xs" :class="cd2TestResult.ok ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300' : 'border-red-500/30 bg-red-500/10 text-red-600'">
              <template v-if="cd2TestResult.ok">
                <div class="font-semibold">连接成功！目录 {{ cd2TestResult.root_path }} 可见 {{ cd2TestResult.entry_count }} 个项目</div>
                <div v-if="cd2TestResult.sample_dirs?.length" class="mt-0.5 opacity-90">
                  子文件夹：{{ cd2TestResult.sample_dirs.join(' / ') }}
                </div>
              </template>
              <template v-else>
                <div class="font-semibold">连接失败：{{ cd2TestResult.error }}</div>
              </template>
            </div>
          </div>

          <!-- Optional collapsed overrides -->
          <details class="rounded-xl border border-subtle p-3 text-xs">
            <summary class="cursor-pointer font-medium text-ink-secondary">更多路径微调（一般不用改，已自动借用 Loom 目录）</summary>
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5 mt-3">
              <label class="space-y-1">
                <span class="text-ink-muted">Loom 解压输出在 CD2 的路径</span>
                <input v-model="cd2Form.loom_extract_path" placeholder="留空自动识别" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
              </label>
              <label class="space-y-1">
                <span class="text-ink-muted">Loom 离线目录在 CD2 的路径</span>
                <input v-model="cd2Form.loom_offline_path" placeholder="留空自动识别" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
              </label>
              <label class="space-y-1 sm:col-span-2">
                <span class="text-ink-muted">云端移动间隔（毫秒，越大越防风控，默认 350）</span>
                <input v-model.number="cd2Form.min_interval_ms" type="number" min="100" max="5000" class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface font-mono" />
              </label>
            </div>
          </details>
        </template>

        <!-- 2. Loom Direct Link + Auto-Borrow -->
        <template v-else>
          <!-- Direct HTTP Pairing with Loom -->
          <div class="rounded-xl border border-accent/25 bg-accent/5 p-4 space-y-3">
            <div class="flex items-center justify-between gap-2">
              <div>
                <div class="font-semibold text-ink">与 Loom 地址双向互连（推荐）</div>
                <div class="text-[11px] text-ink-muted mt-0.5">填 Loom 地址点一键配对，两边立刻打通：解压完实时发指令、任务一键互跳、整理完回传状态</div>
              </div>
              <span v-if="linkForm.enabled && linkForm.loom_url" class="px-2 py-0.5 rounded-full bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 text-[11px] font-medium shrink-0">
                已互连
              </span>
            </div>

            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
              <label class="space-y-1 sm:col-span-2">
                <span class="font-medium text-ink-secondary">Loom 访问地址</span>
                <div class="flex gap-2">
                  <input
                    v-model="linkForm.loom_url"
                    placeholder="例如 http://192.168.1.10:5656"
                    class="flex-1 h-9 px-3 rounded-lg border border-subtle bg-surface font-mono"
                  />
                  <button
                    type="button"
                    :disabled="pairingLoom"
                    class="h-9 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white font-semibold cursor-pointer disabled:opacity-50 shrink-0"
                    @click="pairLoomNow"
                  >
                    {{ pairingLoom ? '配对中...' : '一键配对' }}
                  </button>
                </div>
              </label>

              <label class="space-y-1">
                <span class="font-medium text-ink-secondary">收到 Loom 解压完成指令后</span>
                <select v-model="linkForm.on_notify_mode" class="w-full h-9 px-2.5 rounded-lg border border-subtle bg-surface">
                  <option value="queue_only">仅加入待整理提醒（默认 · 0 请求最防风控）</option>
                  <option value="auto_preview">自动走 CD2 生成预览草稿（不动文件）</option>
                  <option value="auto_safe">安全小批量自动整理（≤50项无冲突）</option>
                </select>
              </label>

              <label class="space-y-1">
                <span class="font-medium text-ink-secondary">配对码 {{ linkForm.has_secret ? '（已设置）' : '（选填，局域网可留空）' }}</span>
                <input v-model="linkForm.secret" type="password" placeholder="两边填一样的或都留空" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface" />
              </label>
            </div>

            <div v-if="pairResult" class="p-2.5 rounded-lg border text-xs" :class="pairResult.ok ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300' : 'border-red-500/30 bg-red-500/10 text-red-600'">
              <template v-if="pairResult.ok">
                配对成功！已同步 {{ pairResult.synced_tasks || 0 }} 条 Loom 任务
                <span v-if="pairResult.extract_output_name"> · 解压目录：{{ pairResult.extract_output_name }}</span>
              </template>
              <template v-else>
                配对失败：{{ pairResult.error }}
              </template>
            </div>
          </div>

          <div class="rounded-xl border p-4 space-y-2.5" :class="bridge.available ? 'border-emerald-500/30 bg-emerald-500/5' : 'border-subtle bg-subtle/25'">
            <div class="flex items-center justify-between gap-2">
              <div class="flex items-center gap-2">
                <span class="font-semibold text-ink">
                  {{ bridge.available ? '已自动借用 Loom 的 115 登录与目录' : '暂未检测到 Loom 共享目录' }}
                </span>
              </div>
              <button type="button" :disabled="syncingBridge" class="h-7 px-2.5 rounded-lg border border-subtle bg-surface hover:border-strong cursor-pointer" @click="syncBridgeNow">
                {{ syncingBridge ? '同步中...' : '立即同步' }}
              </button>
            </div>
            <p class="text-[11px] text-ink-secondary leading-relaxed">
              {{ bridge.available
                ? '115 Cookie、网盘根目录、解压输出目录和正在进行的任务都会自动从 Loom 读取，你不用重复配置任何东西。'
                : '只要把 Loom 的 /data 目录挂载给本容器，115 登录信息与任务列表就会自动借用过来。' }}
            </p>
            <div v-if="bridge.available" class="grid grid-cols-1 sm:grid-cols-2 gap-1.5 text-[11px] text-ink-secondary pt-1">
              <div>115 登录来源：{{ appForm.p115_source === 'loom_bridge' ? '自动借用 Loom' : '手动填写' }}</div>
              <div>最近同步：{{ fmtTime(bridge.last_synced_at) }}</div>
              <div v-if="bridge.cloud_root_name">网盘目录：{{ bridge.cloud_root_name }}</div>
              <div v-if="bridge.extract_output_name">解压目录：{{ bridge.extract_output_name }}</div>
            </div>
          </div>

          <label class="block space-y-1">
            <span class="font-medium text-ink-secondary">回收站保留天数（误移文件会在这里安全保留）</span>
            <input v-model.number="appForm.trash_retention_days" type="number" min="7" max="90" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
          </label>

          <details class="rounded-xl border border-subtle p-3">
            <summary class="cursor-pointer font-medium text-ink-secondary">没装 Loom？点这里手动填 115 Cookie（可选）</summary>
            <div class="space-y-2.5 mt-3">
              <label class="block space-y-1">
                <span class="text-ink-muted">115 Cookie {{ appForm.has_p115_cookie ? '（已手动填写）' : '（留空则自动借用 Loom）' }}</span>
                <input v-model="appForm.p115_cookie" type="password" placeholder="UID=...; CID=...; SEID=..." class="w-full h-8 px-2.5 rounded-lg border border-subtle bg-surface" />
              </label>
            </div>
          </details>
        </template>
      </div>

      <!-- Footer -->
      <div class="px-5 py-3.5 border-t border-subtle bg-subtle/30 flex items-center justify-end gap-2">
        <button
          type="button"
          class="h-9 px-3.5 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink cursor-pointer"
          @click="emit('close')"
        >
          取消
        </button>
        <button
          type="button"
          :disabled="saving || loading"
          class="h-9 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold cursor-pointer disabled:opacity-45"
          @click="save"
        >
          {{ saving ? '保存中...' : '保存' }}
        </button>
      </div>
    </div>
  </div>
</template>
