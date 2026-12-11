<script setup>
import { ref, watch, onMounted, onUnmounted } from 'vue'
import { api, fmtTime } from '../api'
import PluginIcon from './PluginIcon.vue'

const props = defineProps({
  open: { type: Boolean, default: false }
})

const emit = defineEmits(['close', 'toast', 'open-records'])

const snapshots = ref([])
const loading = ref(false)
const selectedSnapshotId = ref('')
const keepDays = ref(30)
const archiveTitle = ref('归档日期')
const foldMode = ref('local')
const building = ref(false)
const createdPlan = ref(null)

async function loadSnapshots() {
  loading.value = true
  try {
    const res = await api('/api/v1/snapshots')
    snapshots.value = res.items || []
    if (!selectedSnapshotId.value && snapshots.value.length > 0) {
      selectedSnapshotId.value = snapshots.value[0].id
    }
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    loading.value = false
  }
}

async function buildFoldPlan() {
  if (!selectedSnapshotId.value) {
    emit('toast', '请先选择一个快照（可先在「目录整理助手」或「目录树离线整理」中生成）', 'error')
    return
  }
  building.value = true
  try {
    const res = await api('/api/v1/plans/fold-date-dirs', {
      method: 'POST',
      body: {
        snapshot_id: selectedSnapshotId.value,
        config: {
          mode: foldMode.value,
          keep_days: Number(keepDays.value) || 30,
          archive_title: archiveTitle.value.trim() || '归档日期'
        }
      }
    })
    createdPlan.value = res.plan
    emit('toast', `已生成日期归档草稿，共 ${res.plan?.operations?.length || 0} 项操作`)
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    building.value = false
  }
}

watch(
  () => props.open,
  (val) => {
    if (val) {
      createdPlan.value = null
      loadSnapshots()
    }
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
    class="fixed inset-0 z-40 flex justify-end bg-black/45 backdrop-blur-[1px]"
    @click.self="emit('close')"
  >
    <aside class="loom-drawer w-full max-w-xl h-full bg-surface border-l border-subtle flex flex-col">
      <div class="px-5 py-3.5 border-b border-subtle flex items-center justify-between gap-3">
        <div>
          <h2 class="text-sm font-semibold text-ink">日期目录折叠归档</h2>
          <p class="text-[11px] text-ink-muted mt-0.5">基于已有扫描快照生成折叠计划（0 额外扫描请求），把散落日期目录收进「年/年月」</p>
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

      <div class="flex-1 overflow-y-auto loom-scroll p-5 space-y-4 text-xs">
        <div class="space-y-1.5">
          <label class="font-semibold text-ink">选择要折叠的历史快照</label>
          <div v-if="loading" class="text-ink-muted">正在加载快照...</div>
          <div v-else-if="snapshots.length === 0" class="p-3.5 rounded-xl border border-subtle bg-subtle/30 text-ink-secondary">
            暂无可用快照。请先在「目录整理助手」执行一次整理，或在「115 目录树离线整理」导入目录树生成快照。
          </div>
          <select
            v-else
            v-model="selectedSnapshotId"
            class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono text-xs"
          >
            <option v-for="sn in snapshots" :key="sn.id" :value="sn.id">
              [{{ sn.backend }}] {{ sn.root_ref }} · {{ sn.item_count }} 项 ({{ fmtTime(sn.created_at) }})
            </option>
          </select>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">保留最近天数不动</span>
            <input v-model.number="keepDays" type="number" min="1" max="365" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
          </label>
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">归档目录名</span>
            <input v-model="archiveTitle" placeholder="归档日期" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface font-mono" />
          </label>
          <label class="space-y-1">
            <span class="font-medium text-ink-secondary">归档模式</span>
            <select v-model="foldMode" class="w-full h-9 px-2.5 rounded-lg border border-subtle bg-surface text-xs">
              <option value="local">原目录内归档</option>
              <option value="unified">统一归档根目录</option>
            </select>
          </label>
        </div>

        <button
          type="button"
          :disabled="building || !selectedSnapshotId"
          class="h-9 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white font-semibold cursor-pointer disabled:opacity-45"
          @click="buildFoldPlan"
        >
          {{ building ? '生成中...' : '生成日期归档草稿' }}
        </button>

        <div v-if="createdPlan" class="p-4 rounded-xl border border-emerald-500/30 bg-emerald-500/5 space-y-2">
          <div class="font-semibold text-emerald-700 dark:text-emerald-300">
            日期归档草稿已创建 (#{{ createdPlan.id?.slice(0, 8) }})
          </div>
          <div class="text-ink-secondary">
            包含 <span class="font-mono font-semibold text-ink">{{ createdPlan.operations?.length || 0 }}</span> 项操作。前往「记录 → 草稿」确认并执行。
          </div>
          <button
            type="button"
            class="h-8 px-3 rounded-lg bg-accent text-white font-semibold cursor-pointer"
            @click="emit('open-records'); emit('close')"
          >
            去审阅并执行
          </button>
        </div>
      </div>
    </aside>
  </div>
</template>
