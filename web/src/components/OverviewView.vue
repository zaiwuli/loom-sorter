<script setup>
import { fmtTime } from '../api'

defineProps({
  overview: { type: Object, default: () => ({}) },
  loading: { type: Boolean, default: false }
})

const emit = defineEmits(['nav', 'open-plan', 'open-run', 'poll-handoff'])
</script>

<template>
  <div class="space-y-5">
    <!-- Top Metric Strip -->
    <div class="grid grid-cols-2 lg:grid-cols-4 gap-3.5">
      <div class="loom-panel rounded-xl p-4 space-y-1">
        <div class="text-xs text-ink-muted">待审阅 / 待执行计划</div>
        <div class="text-2xl font-semibold num-tabular text-ink">{{ overview.pending_plans ?? 0 }}</div>
        <button type="button" class="text-xs text-accent hover:underline" @click="emit('nav', 'plans')">前往计划中心 →</button>
      </div>
      <div class="loom-panel rounded-xl p-4 space-y-1">
        <div class="text-xs text-ink-muted">当前规则集版本</div>
        <div class="text-2xl font-semibold num-tabular text-ink">v{{ overview.ruleset_ver ?? 1 }}</div>
        <button type="button" class="text-xs text-accent hover:underline" @click="emit('nav', 'rules')">编辑声明式规则 →</button>
      </div>
      <div class="loom-panel rounded-xl p-4 space-y-1">
        <div class="text-xs text-ink-muted">Sorter 115 预算 (小时 / 日)</div>
        <div class="text-lg font-semibold num-tabular text-ink">
          {{ overview.p115_risk?.hour_used ?? 0 }}/{{ overview.p115_risk?.hour_limit ?? 200 }}
          <span class="text-xs text-ink-muted font-normal">· {{ overview.p115_risk?.day_used ?? 0 }}/{{ overview.p115_risk?.day_limit ?? 1200 }}</span>
        </div>
        <div class="text-xs" :class="overview.p115_risk?.circuit === 'open' ? 'text-red-600 font-semibold' : 'text-emerald-600'">
          熔断状态：{{ overview.p115_risk?.circuit === 'open' ? '已熔断暂停' : '正常' }}
        </div>
      </div>
      <div class="loom-panel rounded-xl p-4 space-y-1">
        <div class="text-xs text-ink-muted">上游 Loom 联动状态</div>
        <div class="text-lg font-semibold text-ink">
          {{ overview.loom_status ? (overview.loom_status.p115?.circuit === 'open' ? 'Loom 熔断中' : '已联动正常') : '独立运行' }}
        </div>
        <div class="text-xs text-ink-muted">
          成品库指纹：本地 {{ overview.library_index?.local ?? 0 }} · 115 {{ overview.library_index?.p115 ?? 0 }}
        </div>
      </div>
    </div>

    <!-- Two Columns: Pending Plans + Recent Runs -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-4 py-3 border-b border-subtle flex items-center justify-between">
          <h3 class="text-sm font-semibold text-ink">近期整理计划</h3>
          <button type="button" class="text-xs text-accent hover:underline" @click="emit('nav', 'plans')">查看全部</button>
        </div>
        <div v-if="!(overview.recent_plans || []).length" class="p-8 text-center text-xs text-ink-muted">
          暂无整理计划。前往「来源」发起扫描或拉取 Loom 交接清单。
        </div>
        <div v-else class="divide-y divide-[var(--border-subtle)]">
          <div
            v-for="p in overview.recent_plans"
            :key="p.id"
            class="px-4 py-3 flex items-center justify-between gap-3 hover:bg-subtle/40 cursor-pointer"
            @click="emit('open-plan', p.id)"
          >
            <div class="min-w-0">
              <div class="text-sm font-medium text-ink truncate">
                <span class="font-mono text-xs text-ink-muted mr-1.5">{{ p.id.slice(0, 8) }}</span>
                <span>{{ p.kind === 'rollback' ? '回滚计划' : p.kind === 'purge' ? '清空回收站' : '整理计划' }} rev.{{ p.revision }}</span>
              </div>
              <div class="text-xs text-ink-muted mt-0.5">
                {{ p.backend }} · {{ p.stats?.total_ops ?? 0 }} 项操作 · {{ fmtTime(p.created_at) }}
              </div>
            </div>
            <span
              class="px-2 py-0.5 rounded-full text-xs font-medium shrink-0"
              :class="p.status === 'approved' ? 'bg-blue-500/10 text-blue-600' : p.status === 'completed' ? 'bg-emerald-500/10 text-emerald-600' : p.status === 'draft' ? 'bg-amber-500/10 text-amber-600' : 'bg-subtle text-ink-muted'"
            >
              {{ p.status }}
            </span>
          </div>
        </div>
      </section>

      <section class="loom-panel rounded-xl overflow-hidden">
        <div class="px-4 py-3 border-b border-subtle flex items-center justify-between">
          <h3 class="text-sm font-semibold text-ink">近期执行与交接收件箱</h3>
          <button type="button" class="text-xs text-accent hover:underline" @click="emit('poll-handoff')">立即对账交接</button>
        </div>
        <div v-if="!(overview.recent_runs || []).length" class="p-8 text-center text-xs text-ink-muted">
          暂无执行记录。所有写操作均须先经 Dry-run 预览并审批通过。
        </div>
        <div v-else class="divide-y divide-[var(--border-subtle)]">
          <div
            v-for="r in overview.recent_runs"
            :key="r.id"
            class="px-4 py-3 flex items-center justify-between gap-3 hover:bg-subtle/40 cursor-pointer"
            @click="emit('open-run', r.id)"
          >
            <div class="min-w-0">
              <div class="text-sm font-medium text-ink">
                <span class="font-mono text-xs text-ink-muted mr-1.5">{{ r.id.slice(0, 8) }}</span>
                {{ r.kind }} · 成功 {{ r.counters?.applied ?? 0 }} / {{ r.counters?.total ?? 0 }}
              </div>
              <div class="text-xs text-ink-muted mt-0.5">{{ r.backend }} · {{ fmtTime(r.started_at) }}</div>
            </div>
            <span
              class="px-2 py-0.5 rounded-full text-xs font-medium"
              :class="r.status === 'completed' ? 'bg-emerald-500/10 text-emerald-600' : r.status === 'paused' ? 'bg-amber-500/10 text-amber-600' : 'bg-red-500/10 text-red-600'"
            >
              {{ r.status }}
            </span>
          </div>
        </div>
      </section>
    </div>
  </div>
</template>
