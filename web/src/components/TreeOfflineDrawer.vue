<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { api } from '../api'
import PluginIcon from './PluginIcon.vue'

const props = defineProps({
  open: { type: Boolean, default: false }
})

const emit = defineEmits(['close', 'toast', 'open-records'])

const treeText = ref('')
const rootRef = ref('0')
const loading = ref(false)
const result = ref(null)
const expanded = ref({})
const fileName = ref('')

const planOpsCount = computed(() => (result.value?.plan?.operations || []).length)
const targetTree = computed(() => result.value?.target_tree || [])

function onPickFile(e) {
  const file = e.target?.files?.[0]
  if (!file) return
  fileName.value = file.name
  const reader = new FileReader()
  reader.onload = () => {
    treeText.value = String(reader.result || '')
  }
  reader.readAsText(file)
}

async function runOfflinePreview() {
  if (!treeText.value.trim()) {
    emit('toast', '请先上传或粘贴 115 导出的目录树文本', 'error')
    return
  }
  loading.value = true
  try {
    const res = await api('/api/v1/external/preview-tree', {
      method: 'POST',
      body: {
        tree_text: treeText.value,
        root_ref: rootRef.value.trim() || '0'
      }
    })
    result.value = res
    const nextExp = {}
    for (const [idx, node] of (res.target_tree || []).entries()) {
      nextExp[node.target_dir] = idx < 4
    }
    expanded.value = nextExp
    emit('toast', `零请求离线分析完成：共解析 ${res.item_count} 项`)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    loading.value = false
  }
}

async function saveAsDraftPlan() {
  if (!result.value?.snapshot_id) return
  try {
    const res = await api('/api/v1/plans/preview', {
      method: 'POST',
      body: { snapshot_id: result.value.snapshot_id }
    })
    emit('toast', `已保存整理计划草稿 #${res.plan?.id?.slice(0, 8)}，可在「记录与撤销 → 历史计划」中审阅`)
    emit('open-records')
    emit('close')
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

function toggleNode(dir) {
  expanded.value = { ...expanded.value, [dir]: !expanded.value[dir] }
}

function onKeydown(e) {
  if (e.key === 'Escape' && props.open) emit('close')
}
onMounted(() => window.addEventListener('keydown', onKeydown))
onUnmounted(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div
    v-if="open"
    class="fixed inset-0 z-40 flex justify-end bg-black/45 backdrop-blur-[1px]"
    @click.self="emit('close')"
  >
    <aside class="loom-drawer w-full max-w-3xl h-full bg-surface border-l border-subtle flex flex-col">
      <!-- Header -->
      <div class="px-5 py-3.5 border-b border-subtle flex items-center justify-between gap-3">
        <div>
          <div class="flex items-center gap-2">
            <h2 class="text-sm font-semibold text-ink">115 目录树离线整理</h2>
            <span class="px-2 py-0.5 rounded-full bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 text-[11px] font-medium">
              0 次 115 请求 · 零风控
            </span>
          </div>
          <p class="text-[11px] text-ink-muted mt-0.5">在 115 客户端或网页导出目录树 .txt，导入这里本地离线试跑全部规则</p>
        </div>
        <button
          type="button"
          aria-label="关闭抽屉"
          class="h-8 w-8 rounded-lg border border-subtle bg-surface flex items-center justify-center text-ink-muted hover:text-ink cursor-pointer"
          @click="emit('close')"
        >
          <PluginIcon icon="x" class="w-4 h-4" />
        </button>
      </div>

      <!-- Body -->
      <div class="flex-1 overflow-y-auto loom-scroll p-5 space-y-4">
        <div class="rounded-xl border border-subtle p-4 space-y-3 bg-subtle/20">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <label class="inline-flex items-center gap-2 h-8 px-3 rounded-lg border border-subtle bg-surface text-xs font-medium text-ink hover:border-strong cursor-pointer">
              <PluginIcon icon="upload" class="w-3.5 h-3.5" />
              <span>{{ fileName ? `已选: ${fileName}` : '选择 115 导出的 .txt 目录树文件' }}</span>
              <input type="file" accept=".txt,.log,.text" class="hidden" @change="onPickFile" />
            </label>
          </div>
          <textarea
            v-model="treeText"
            rows="6"
            placeholder="或直接粘贴目录树内容，例如：&#10;|-- 待整理&#10;|   |-- 2026-05-01 酒店测试作品.mp4&#10;|   |-- 宣传广告.url"
            class="w-full p-3 rounded-lg border border-subtle bg-surface font-mono text-xs"
          />
          <div class="flex justify-end">
            <button
              type="button"
              :disabled="loading"
              class="h-9 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold flex items-center gap-1.5 cursor-pointer disabled:opacity-50"
              @click="runOfflinePreview"
            >
              <PluginIcon icon="eye" class="w-3.5 h-3.5" />
              <span>{{ loading ? '正在离线分析...' : '零请求离线预览' }}</span>
            </button>
          </div>
        </div>

        <!-- Preview Result -->
        <template v-if="result">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="text-xs font-semibold text-ink">
              离线分类预览（解析 {{ result.item_count }} 项 · 预计移动 {{ planOpsCount }} 项）
            </div>
            <button
              type="button"
              class="h-8 px-3 rounded-lg border border-accent text-accent bg-accent/5 hover:bg-accent/10 text-xs font-semibold cursor-pointer"
              @click="saveAsDraftPlan"
            >
              保存为草稿计划
            </button>
          </div>

          <div class="rounded-xl border border-subtle overflow-hidden divide-y divide-subtle">
            <div v-for="node in targetTree" :key="node.target_dir">
              <button
                type="button"
                class="w-full px-3.5 py-2 flex items-center justify-between gap-2 bg-subtle/30 hover:bg-subtle/60 text-left cursor-pointer"
                @click="toggleNode(node.target_dir)"
              >
                <div class="flex items-center gap-2 min-w-0">
                  <PluginIcon :icon="expanded[node.target_dir] ? 'chevronDown' : 'chevronRight'" class="w-3.5 h-3.5 text-ink-muted" />
                  <PluginIcon icon="folder" class="w-3.5 h-3.5 text-accent" />
                  <span class="text-xs font-semibold font-mono text-ink truncate">{{ node.target_dir }}</span>
                </div>
                <span class="text-[11px] font-mono text-ink-muted num-tabular">{{ node.count }} 项</span>
              </button>
              <div v-if="expanded[node.target_dir]" class="divide-y divide-subtle/60">
                <div v-for="it in node.items" :key="it.unit_id" class="pl-9 pr-3.5 py-2 text-xs space-y-0.5">
                  <div class="font-medium text-ink truncate">{{ it.name_after || it.name_before }}</div>
                  <div class="text-[11px] text-ink-muted font-mono truncate">{{ it.rel_path }}</div>
                </div>
              </div>
            </div>
          </div>
        </template>
      </div>
    </aside>
  </div>
</template>
