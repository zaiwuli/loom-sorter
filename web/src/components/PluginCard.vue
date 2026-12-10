<script setup>
import LoomIcon from './LoomIcon.vue'

defineProps({
  icon: { type: String, required: true },
  title: { type: String, required: true },
  tag: { type: String, default: '' },
  desc: { type: String, required: true },
  statusText: { type: String, default: '' },
  statusTone: { type: String, default: 'neutral' }, // ok | accent | warn | danger | neutral
  meta: { type: String, default: '' },
  enabled: { type: Boolean, default: true },
  toggleable: { type: Boolean, default: false },
  toggleBusy: { type: Boolean, default: false },
  primaryLabel: { type: String, default: '运行' },
  primaryIcon: { type: String, default: 'play' },
  primaryDisabled: { type: Boolean, default: false },
  secondaryLabel: { type: String, default: '' }
})

const emit = defineEmits(['run', 'config', 'toggle'])

const TONE_CLS = {
  ok: 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300 ring-emerald-500/30',
  accent: 'bg-accent/10 text-accent ring-accent/25',
  warn: 'bg-amber-500/12 text-amber-700 dark:text-amber-300 ring-amber-500/30',
  danger: 'bg-red-500/12 text-red-600 dark:text-red-400 ring-red-500/30',
  neutral: 'bg-subtle text-ink-muted ring-slate-500/20'
}

const DOT_CLS = {
  ok: 'bg-emerald-500',
  accent: 'bg-accent',
  warn: 'bg-amber-500',
  danger: 'bg-red-500',
  neutral: 'bg-slate-400'
}
</script>

<template>
  <article
    class="loom-card loom-card-hover rounded-xl flex flex-col justify-between transition-colors"
    :class="!enabled && toggleable ? 'opacity-70' : ''"
  >
    <!-- Top & Body -->
    <div class="p-4 space-y-3">
      <div class="flex items-start justify-between gap-3">
        <div class="flex items-start gap-3 min-w-0">
          <div
            class="w-10 h-10 rounded-xl flex items-center justify-center shrink-0 border transition-colors"
            :class="enabled || !toggleable ? 'bg-accent/10 border-accent/20 text-accent' : 'bg-subtle border-subtle text-ink-muted'"
          >
            <LoomIcon :name="icon" :size="20" />
          </div>
          <div class="min-w-0">
            <div class="flex items-center gap-1.5 flex-wrap">
              <h3 class="text-[14px] font-semibold text-ink tracking-tight truncate">{{ title }}</h3>
              <span
                v-if="tag"
                class="px-1.5 py-0.5 rounded-md bg-subtle text-ink-muted text-[10px] font-medium shrink-0"
              >
                {{ tag }}
              </span>
            </div>
            <div v-if="statusText" class="mt-1">
              <span
                class="inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-[11px] font-medium ring-1 ring-inset"
                :class="TONE_CLS[statusTone] || TONE_CLS.neutral"
              >
                <span class="w-1.5 h-1.5 rounded-full" :class="DOT_CLS[statusTone] || DOT_CLS.neutral" />
                <span>{{ statusText }}</span>
              </span>
            </div>
          </div>
        </div>

        <!-- MoviePilot-style plugin toggle switch -->
        <button
          v-if="toggleable"
          type="button"
          role="switch"
          :aria-checked="enabled"
          :aria-label="`切换 ${title} 开关`"
          :disabled="toggleBusy"
          class="relative inline-flex h-5 w-9 shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors disabled:opacity-50 mt-0.5"
          :class="enabled ? 'bg-accent' : 'bg-slate-300 dark:bg-slate-600'"
          @click="emit('toggle', !enabled)"
        >
          <span
            class="pointer-events-none inline-block h-4 w-4 rounded-full bg-white shadow transform transition-transform"
            :class="enabled ? 'translate-x-4' : 'translate-x-0'"
          />
        </button>
      </div>

      <p class="text-xs text-ink-secondary leading-relaxed min-h-[36px]">
        {{ desc }}
      </p>

      <div v-if="meta" class="text-[11px] font-mono text-ink-muted bg-subtle/50 rounded-lg px-2.5 py-1.5 truncate" :title="meta">
        {{ meta }}
      </div>
    </div>

    <!-- Action Bar -->
    <div class="px-4 py-2.5 border-t border-subtle bg-subtle/25 rounded-b-xl flex items-center justify-between gap-2">
      <button
        v-if="secondaryLabel"
        type="button"
        class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs font-medium text-ink-secondary hover:text-ink hover:border-strong transition-colors cursor-pointer flex items-center gap-1.5"
        @click="emit('config')"
      >
        <LoomIcon name="settings" :size="13" />
        <span>{{ secondaryLabel }}</span>
      </button>
      <div v-else />

      <button
        type="button"
        :disabled="primaryDisabled"
        class="h-8 px-3.5 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold transition-colors cursor-pointer flex items-center gap-1.5 disabled:opacity-45 disabled:cursor-not-allowed"
        @click="emit('run')"
      >
        <LoomIcon :name="primaryIcon" :size="13" />
        <span>{{ primaryLabel }}</span>
      </button>
    </div>
  </article>
</template>
