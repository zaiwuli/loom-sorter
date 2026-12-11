<script setup>
import { ref, computed, watch } from 'vue'
import { api } from '../api'
import PluginIcon from './PluginIcon.vue'

const props = defineProps({
  plan: { type: Object, required: true },
  loomTaskId: { type: Number, default: 0 }
})

const emit = defineEmits(['toast', 'executed', 'back'])

const running = ref(false)
const confirmTrash = ref(false)
const confirmQuarantine = ref(false)
const confirmMerge = ref(false)
const confirmRmdir = ref(false)
const confirmLargeBatch = ref(false)
const confirmStale = ref(false)
const confirmPurgePhrase = ref('')
const addTrashToJunk = ref(false)
const serverMissing = ref([])

const stats = computed(() => props.plan?.stats || {})
const isPurge = computed(() => props.plan?.kind === 'purge')
const needTrash = computed(() => (stats.value.trash_count || 0) > 0)
const needQuarantine = computed(() => (stats.value.quarantine_count || 0) > 0)
const needMerge = computed(() => (stats.value.merge_count || 0) > 0)
const needRmdir = computed(() => (stats.value.rmdir_empty_count || 0) > 0)
const needLargeBatch = computed(() => (stats.value.total_ops || 0) > 500 || (stats.value.trash_count || 0) > 50)
const needStale = computed(() => serverMissing.value.includes('stale_snapshot'))
const hasBlockingConflicts = computed(() => (stats.value.blocking_conflicts || 0) > 0)

watch(
  () => props.plan?.id,
  () => {
    confirmTrash.value = false
    confirmQuarantine.value = false
    confirmMerge.value = false
    confirmRmdir.value = false
    confirmLargeBatch.value = false
    confirmStale.value = false
    confirmPurgePhrase.value = ''
    serverMissing.value = []
  }
)

const canSubmit = computed(() => {
  if (!props.plan?.id || running.value) return false
  if (hasBlockingConflicts.value) return false
  if (needTrash.value && !confirmTrash.value) return false
  if (needQuarantine.value && !confirmQuarantine.value) return false
  if (needMerge.value && !confirmMerge.value) return false
  if (needRmdir.value && !confirmRmdir.value) return false
  if (needLargeBatch.value && !confirmLargeBatch.value) return false
  if (needStale.value && !confirmStale.value) return false
  if (isPurge.value && confirmPurgePhrase.value.trim() !== '永久删除') return false
  return true
})

async function runNow() {
  if (!canSubmit.value) return
  running.value = true
  serverMissing.value = []
  try {
    const destructive = []
    if (confirmTrash.value) destructive.push('trash')
    if (confirmQuarantine.value) destructive.push('quarantine')
    if (confirmMerge.value) destructive.push('merge_into')
    if (confirmRmdir.value) destructive.push('rmdir_empty')

    await api(`/api/v1/plans/${props.plan.id}/run`, {
      method: 'POST',
      body: {
        content_hash: props.plan.content_hash || '',
        confirm_destructive: destructive,
        confirm_large_batch: confirmLargeBatch.value,
        confirm_stale_snapshot: confirmStale.value,
        confirm_purge_phrase: confirmPurgePhrase.value.trim(),
        add_trash_to_junk_blacklist: addTrashToJunk.value,
        loom_task_id: props.loomTaskId || 0
      }
    })
    emit('toast', '已开始执行整理，可在「记录 → 整理批次」查看进度')
    emit('executed', props.plan)
  } catch (e) {
    if (e.data?.missing_confirmations?.length) {
      serverMissing.value = e.data.missing_confirmations
    }
    emit('toast', e.message, 'error')
  } finally {
    running.value = false
  }
}
</script>

<template>
  <div class="loom-card rounded-2xl p-5 space-y-5">
    <div class="flex items-center justify-between gap-2 flex-wrap">
      <div>
        <h3 class="text-base font-semibold text-ink">确认执行整理</h3>
        <p class="text-xs text-ink-muted mt-0.5">
          草稿 #{{ plan.id?.slice(0, 8) }} · 存储：{{ plan.backend === 'cd2' ? '115（经 CD2）' : plan.backend === 'p115' ? '115（直连）' : '本地' }}
        </p>
      </div>
      <span class="px-2.5 py-1 rounded-full text-xs font-mono bg-subtle text-ink-secondary">
        共 {{ stats.total_ops || plan.operations?.length || 0 }} 项操作
      </span>
    </div>

    <!-- Summary Metrics -->
    <div class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2.5 text-xs">
      <div class="rounded-xl border border-subtle bg-subtle/40 p-3">
        <div class="text-ink-muted">移动/归类</div>
        <div class="text-lg font-mono font-semibold text-ink mt-0.5">{{ stats.safe_move_ops || ((stats.by_op_type?.move || 0) + (stats.by_op_type?.move_rename || 0)) }}</div>
      </div>
      <div class="rounded-xl border border-subtle bg-subtle/40 p-3">
        <div class="text-ink-muted">重命名</div>
        <div class="text-lg font-mono font-semibold text-ink mt-0.5">{{ (stats.by_op_type?.rename || 0) + (stats.by_op_type?.move_rename || 0) }}</div>
      </div>
      <div class="rounded-xl border border-subtle bg-subtle/40 p-3">
        <div class="text-ink-muted">移入回收站</div>
        <div class="text-lg font-mono font-semibold mt-0.5" :class="needTrash ? 'text-amber-600' : 'text-ink'">{{ stats.trash_count || 0 }}</div>
      </div>
      <div class="rounded-xl border border-subtle bg-subtle/40 p-3">
        <div class="text-ink-muted">待核对区</div>
        <div class="text-lg font-mono font-semibold mt-0.5" :class="needQuarantine ? 'text-amber-600' : 'text-ink'">{{ stats.quarantine_count || 0 }}</div>
      </div>
      <div class="rounded-xl border border-subtle bg-subtle/40 p-3">
        <div class="text-ink-muted">清理空目录</div>
        <div class="text-lg font-mono font-semibold text-ink mt-0.5">{{ stats.rmdir_empty_count || 0 }}</div>
      </div>
      <div class="rounded-xl border border-subtle bg-subtle/40 p-3">
        <div class="text-ink-muted">阻塞冲突</div>
        <div class="text-lg font-mono font-semibold mt-0.5" :class="hasBlockingConflicts ? 'text-red-600' : 'text-emerald-600'">{{ stats.blocking_conflicts || 0 }}</div>
      </div>
    </div>

    <!-- Blocking Conflicts Warning -->
    <div v-if="hasBlockingConflicts" class="rounded-xl border border-red-500/30 bg-red-500/10 p-3.5 text-xs text-red-700 dark:text-red-300 space-y-1.5">
      <div class="font-semibold">存在 {{ stats.blocking_conflicts }} 项阻塞冲突，必须先返回调整后再执行：</div>
      <ul class="list-disc pl-4 space-y-0.5">
        <li v-for="(c, idx) in (plan.conflicts || []).slice(0, 8)" :key="idx">{{ c.message || c.code || JSON.stringify(c) }}</li>
      </ul>
    </div>

    <!-- Explicit Safety Checkboxes -->
    <div class="space-y-2.5 text-xs">
      <div v-if="!needTrash && !needQuarantine && !needMerge && !needRmdir && !needLargeBatch && !needStale && !isPurge" class="rounded-xl border border-emerald-500/25 bg-emerald-500/5 px-3.5 py-2.5 text-emerald-700 dark:text-emerald-300">
        本次整理均为安全移动或重命名操作，且支持在「记录 → 整理批次」一键撤销。
      </div>

      <label v-if="needTrash" class="flex items-start gap-2.5 p-3 rounded-xl border border-amber-500/30 bg-amber-500/5 cursor-pointer">
        <input v-model="confirmTrash" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span class="text-ink">确认将 <strong>{{ stats.trash_count }}</strong> 个垃圾/广告文件移入回收站（保留期内可随时恢复）</span>
      </label>

      <label v-if="needTrash" class="flex items-start gap-2.5 pl-6 text-ink-secondary cursor-pointer">
        <input v-model="addTrashToJunk" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span>顺便把这些垃圾文件的特征加入黑名单，以后遇到同款文件自动识别</span>
      </label>

      <label v-if="needQuarantine" class="flex items-start gap-2.5 p-3 rounded-xl border border-amber-500/30 bg-amber-500/5 cursor-pointer">
        <input v-model="confirmQuarantine" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span class="text-ink">确认将 <strong>{{ stats.quarantine_count }}</strong> 个重复或疑似冲突文件放入待核对区</span>
      </label>

      <label v-if="needMerge" class="flex items-start gap-2.5 p-3 rounded-xl border border-amber-500/30 bg-amber-500/5 cursor-pointer">
        <input v-model="confirmMerge" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span class="text-ink">确认合并 <strong>{{ stats.merge_count }}</strong> 个同名目标目录</span>
      </label>

      <label v-if="needRmdir" class="flex items-start gap-2.5 p-3 rounded-xl border border-subtle bg-subtle/40 cursor-pointer">
        <input v-model="confirmRmdir" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span class="text-ink">确认清理整理后留下的 <strong>{{ stats.rmdir_empty_count }}</strong> 个空目录</span>
      </label>

      <label v-if="needLargeBatch" class="flex items-start gap-2.5 p-3 rounded-xl border border-red-500/30 bg-red-500/5 cursor-pointer">
        <input v-model="confirmLargeBatch" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span class="text-ink">本次为大批量操作（共 {{ stats.total_ops }} 项），我已核对预览清单并确认执行</span>
      </label>

      <label v-if="needStale" class="flex items-start gap-2.5 p-3 rounded-xl border border-amber-500/30 bg-amber-500/5 cursor-pointer">
        <input v-model="confirmStale" type="checkbox" class="mt-0.5 w-4 h-4 accent-[rgb(var(--accent))]" />
        <span class="text-ink">该草稿快照生成时间较久，我确认继续按此草稿执行</span>
      </label>

      <div v-if="isPurge" class="p-3.5 rounded-xl border border-red-500/35 bg-red-500/5 space-y-2">
        <div class="font-semibold text-red-600 dark:text-red-400">高危操作：永久删除回收站内容不可恢复，请输入「永久删除」以确认</div>
        <input v-model="confirmPurgePhrase" placeholder="请输入：永久删除" class="w-full max-w-xs h-9 px-3 rounded-lg border border-red-500/40 bg-surface text-xs" />
      </div>
    </div>

    <div class="flex items-center justify-between gap-3 pt-2 border-t border-subtle">
      <button type="button" class="h-9 px-4 rounded-xl border border-subtle bg-surface hover:border-strong text-xs font-semibold text-ink-secondary cursor-pointer" @click="emit('back')">
        上一步
      </button>
      <button
        type="button"
        :disabled="!canSubmit"
        class="h-10 px-5 rounded-xl bg-accent hover:bg-accent-hover text-accent-fg text-sm font-semibold inline-flex items-center gap-1.5 disabled:opacity-40 cursor-pointer transition"
        @click="runNow"
      >
        <PluginIcon icon="play" class="w-4 h-4" />
        <span>{{ running ? '正在启动...' : '开始整理' }}</span>
      </button>
    </div>
  </div>
</template>
