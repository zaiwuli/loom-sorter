<script setup>
import { ref, computed, onMounted } from 'vue'
import { api } from '../api'
import LoomIcon from './LoomIcon.vue'

const emit = defineEmits(['toast'])

const formModel = ref(null)
const previousVer = ref(0)
const saving = ref(false)
const protectedDirsText = ref('')

const sampleName = ref('2026-05-01 酒店测试作品.mp4')
const testResult = ref(null)

const ACTION_CN = {
  move: '移动到分类目录',
  rename: '仅重命名',
  group_series: '按系列归类',
  flatten_shell: '展开外壳目录',
  skip: '保持在原位不动',
  quarantine: '移入待核对区',
  trash: '清理到回收站（保留30天）'
}

function isComplexRule(r) {
  return !!(r.match && ((r.match.all && r.match.all.length) || (r.match.any && r.match.any.length) || (r.match.none && r.match.none.length)))
}

function hydrateFromRuleset(rs) {
  if (!rs) return
  const clone = JSON.parse(JSON.stringify(rs))
  clone.defaults = clone.defaults || {}
  clone.rules = (clone.rules || []).map((r) => ({
    ...r,
    enabled: r.enabled !== false,
    action: r.action || { type: 'move', target: '' },
    _nameContainsText: (r.match?.name_contains_any || []).join(', '),
    _extInText: (r.match?.ext_in || []).join(', '),
    _mediaTypeText: (r.match?.media_type_in || []).join(', '),
    _nameRegex: r.match?.name_regex || '',
    _fact: r.match?.fact || ''
  }))
  formModel.value = clone
  protectedDirsText.value = (clone.protected_dirs || []).join(', ')
}

function buildRulesetPayload() {
  const rs = JSON.parse(JSON.stringify(formModel.value))
  rs.protected_dirs = protectedDirsText.value.split(/[,，\n]+/).map((s) => s.trim()).filter(Boolean)
  rs.rules = (rs.rules || []).map((r) => {
    const out = {
      id: r.id,
      tier: r.tier,
      priority: Number(r.priority) || 100,
      enabled: r.enabled !== false,
      action: {
        type: r.action?.type || 'move',
        target: r.action?.target || undefined,
        subdir: r.action?.subdir || undefined,
        review_required: !!r.action?.review_required || undefined
      },
      keep_name: !!r.keep_name || undefined,
      auto_safe: !!r.auto_safe || undefined
    }
    if (r.scope) out.scope = r.scope
    if (r.unless && r.unless.length) out.unless = r.unless

    if (isComplexRule(r)) {
      out.match = r.match
    } else {
      const m = { ...(r.match || {}) }
      const contains = (r._nameContainsText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
      const exts = (r._extInText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
      const mts = (r._mediaTypeText || '').split(/[,，]+/).map((s) => s.trim()).filter(Boolean)
      if (contains.length) m.name_contains_any = contains
      else delete m.name_contains_any
      if (exts.length) m.ext_in = exts
      else delete m.ext_in
      if (mts.length) m.media_type_in = mts
      else delete m.media_type_in
      if ((r._nameRegex || '').trim()) m.name_regex = r._nameRegex.trim()
      else delete m.name_regex
      if ((r._fact || '').trim()) m.fact = r._fact.trim()
      else delete m.fact
      if (Object.keys(m).length > 0) out.match = m
    }
    return out
  })
  return rs
}

// Toggle all built-in junk/ad trash rules with 1 simple switch
const junkCleanEnabled = computed({
  get() {
    if (!formModel.value?.rules) return true
    const junkRules = formModel.value.rules.filter((r) => r.action?.type === 'trash')
    return junkRules.length === 0 || junkRules.some((r) => r.enabled)
  },
  set(val) {
    if (!formModel.value?.rules) return
    for (const r of formModel.value.rules) {
      if (r.action?.type === 'trash') r.enabled = val
    }
  }
})

// Show ONLY clear keyword -> folder classification rules (hide complex internal regex/system rules)
const simpleKeywordRules = computed(() => {
  if (!formModel.value?.rules) return []
  return formModel.value.rules
    .map((r, idx) => ({ r, idx }))
    .filter(({ r }) => {
      if (isComplexRule(r)) return false
      if (r.action?.type !== 'move' && r.action?.type !== 'group_series') return false
      // Show custom rules or rules with plain keywords + target folder
      return (r._nameContainsText || '').trim() !== '' || String(r.id || '').startsWith('custom-rule-')
    })
})

function addSimpleRule() {
  if (!formModel.value) return
  const n = (formModel.value.rules || []).length + 1
  formModel.value.rules.unshift({
    id: `custom-rule-${n}`,
    tier: 'explicit',
    priority: 250,
    enabled: true,
    action: { type: 'move', target: '我的分类' },
    keep_name: false,
    auto_safe: false,
    _nameContainsText: '',
    _extInText: '',
    _mediaTypeText: '',
    _nameRegex: '',
    _fact: ''
  })
}

function removeRule(idx) {
  formModel.value.rules.splice(idx, 1)
}

async function load() {
  try {
    const [cur, vers] = await Promise.all([api('/api/v1/rules'), api('/api/v1/rules/versions')])
    hydrateFromRuleset(cur.ruleset)
    const list = vers.items || []
    previousVer.value = list.length > 1 ? list[1].version : 0
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function saveRules() {
  saving.value = true
  try {
    const res = await api('/api/v1/rules', {
      method: 'PUT',
      body: { ruleset: buildRulesetPayload(), summary: '更新分类规则' }
    })
    hydrateFromRuleset(res.ruleset)
    emit('toast', '分类规则已保存')
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    saving.value = false
  }
}

async function undoLastChange() {
  if (!previousVer.value) return
  try {
    await api('/api/v1/rules/restore', { method: 'POST', body: { version: previousVer.value } })
    emit('toast', '已恢复到上一次保存的规则')
    await load()
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

async function runLiveTest() {
  if (!formModel.value) return
  try {
    const rendered = await api('/api/v1/rules/render', { method: 'POST', body: { ruleset: buildRulesetPayload() } })
    testResult.value = await api('/api/v1/rules/test', {
      method: 'POST',
      body: {
        body_yaml: rendered.body_yaml,
        sample_name: sampleName.value,
        size: 250000000
      }
    })
  } catch (e) {
    emit('toast', e.message, 'error')
  }
}

onMounted(load)
</script>

<template>
  <div v-if="formModel" class="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_320px] gap-4 items-start">
    <!-- Main Simple Column -->
    <div class="space-y-4">
      <!-- 1. Three Plain Switches -->
      <section class="loom-panel rounded-xl p-4 space-y-3.5 text-xs">
        <div class="flex items-center justify-between gap-2">
          <div>
            <h3 class="text-sm font-semibold text-ink">基础整理开关</h3>
            <p class="text-[11px] text-ink-muted mt-0.5">默认已经选好了最安全的方案，不用改也能直接整理</p>
          </div>
          <div class="flex items-center gap-2">
            <button
              v-if="previousVer > 0"
              type="button"
              class="h-8 px-3 rounded-lg border border-subtle bg-surface text-xs text-ink-secondary hover:text-ink cursor-pointer"
              @click="undoLastChange"
            >
              撤销上次修改
            </button>
            <button
              type="button"
              :disabled="saving"
              class="h-8 px-4 rounded-lg bg-accent hover:bg-accent-hover text-white text-xs font-semibold cursor-pointer disabled:opacity-50"
              @click="saveRules"
            >
              {{ saving ? '保存中...' : '保存修改' }}
            </button>
          </div>
        </div>

        <div class="divide-y divide-subtle border border-subtle rounded-xl overflow-hidden">
          <label class="px-3.5 py-2.5 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">自动清理推广 / 广告垃圾</div>
              <div class="text-[11px] text-ink-muted">遇到网址快捷方式、广告宣传图等，自动放进回收站（保留30天，不直接删除）</div>
            </div>
            <input v-model="junkCleanEnabled" type="checkbox" class="h-4 w-4 rounded shrink-0" />
          </label>
          <label class="px-3.5 py-2.5 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">文件移走后自动删掉空文件夹</div>
              <div class="text-[11px] text-ink-muted">避免网盘里留下一堆空壳文件夹</div>
            </div>
            <input v-model="formModel.defaults.auto_clean_empty_dirs" type="checkbox" class="h-4 w-4 rounded shrink-0" />
          </label>
          <label class="px-3.5 py-2.5 flex items-center justify-between gap-3 bg-surface cursor-pointer">
            <div>
              <div class="font-medium text-ink">多文件合集包默认整包移动</div>
              <div class="text-[11px] text-ink-muted">写真图集、多集视频等打包文件夹直接整个搬走，不拆散</div>
            </div>
            <input
              :checked="formModel.defaults.collection_policy === 'keep_whole'"
              type="checkbox"
              class="h-4 w-4 rounded shrink-0"
              @change="formModel.defaults.collection_policy = $event.target.checked ? 'keep_whole' : 'split'"
            />
          </label>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1">
          <label class="space-y-1">
            <span class="text-ink-secondary font-medium">遇到重名文件怎么处理</span>
            <select v-model="formModel.defaults.conflict" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface">
              <option value="skip">跳过不动（绝不覆盖原文件）</option>
              <option value="rename_suffix">自动在末尾加 (2) 保留两份</option>
            </select>
          </label>
          <label class="space-y-1">
            <span class="text-ink-secondary font-medium">不想被移动的文件夹名称（逗号分隔）</span>
            <input v-model="protectedDirsText" placeholder="例如：原包留存, 个人收藏" class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface" />
          </label>
        </div>
      </section>

      <!-- 2. Simple Keyword -> Folder List -->
      <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 class="text-sm font-semibold text-ink">按关键词自动分文件夹</h3>
            <p class="text-[11px] text-ink-muted mt-0.5">只要文件名里包含你写的词，整理时就自动放到对应的文件夹里</p>
          </div>
          <button
            type="button"
            class="h-8 px-3 rounded-lg bg-accent/10 text-accent hover:bg-accent/15 font-semibold flex items-center gap-1 cursor-pointer"
            @click="addSimpleRule"
          >
            <LoomIcon name="plus" :size="13" />
            <span>加一条分类</span>
          </button>
        </div>

        <div v-if="simpleKeywordRules.length === 0" class="py-8 text-center text-ink-muted">
          还没有自定义关键词分类，点右上角「加一条分类」即可添加
        </div>
        <div v-else class="space-y-2">
          <div
            v-for="{ r, idx } in simpleKeywordRules"
            :key="idx"
            class="p-3 rounded-xl border border-subtle bg-subtle/20 flex flex-col sm:flex-row sm:items-center gap-2.5 transition-opacity"
            :class="!r.enabled ? 'opacity-55' : ''"
          >
            <input v-model="r.enabled" type="checkbox" title="开启或关闭" class="h-4 w-4 rounded shrink-0 cursor-pointer" />
            <div class="flex-1 grid grid-cols-1 sm:grid-cols-2 gap-2">
              <input
                v-model="r._nameContainsText"
                placeholder="文件名包含哪些词（逗号隔开）"
                class="h-8 px-2.5 rounded-lg border border-subtle bg-surface"
              />
              <div class="flex items-center gap-2">
                <LoomIcon name="arrow-right" :size="13" class="text-ink-muted shrink-0 hidden sm:block" />
                <input
                  v-model="r.action.target"
                  placeholder="放到哪个文件夹（如 精品/酒店）"
                  class="h-8 flex-1 px-2.5 rounded-lg border border-subtle bg-surface"
                />
              </div>
            </div>
            <button
              type="button"
              class="text-ink-muted hover:text-red-600 p-1.5 cursor-pointer self-end sm:self-center"
              aria-label="删除这条分类"
              @click="removeRule(idx)"
            >
              <LoomIcon name="trash" :size="14" />
            </button>
          </div>
        </div>
      </section>
    </div>

    <!-- Right Column: 1-Line Live Tester -->
    <section class="loom-panel rounded-xl p-4 space-y-3 text-xs">
      <div>
        <h3 class="text-sm font-semibold text-ink">放个文件名试试</h3>
        <p class="text-[11px] text-ink-muted mt-0.5">看看按现在的规则，它会被分到哪里</p>
      </div>
      <input
        v-model="sampleName"
        placeholder="输入任意文件名..."
        class="w-full h-9 px-3 rounded-lg border border-subtle bg-surface"
        @keyup.enter="runLiveTest"
      />
      <button
        type="button"
        class="w-full h-9 rounded-lg bg-accent hover:bg-accent-hover text-white font-semibold cursor-pointer"
        @click="runLiveTest"
      >
        测试会分到哪
      </button>

      <div v-if="testResult" class="p-3.5 rounded-xl bg-subtle/35 border border-subtle space-y-2">
        <div class="flex items-center justify-between gap-2">
          <span class="text-ink-muted">整理方式</span>
          <span class="font-semibold text-accent">{{ ACTION_CN[testResult.decision.action] || testResult.decision.action }}</span>
        </div>
        <div class="flex items-start justify-between gap-2">
          <span class="text-ink-muted shrink-0">目标位置</span>
          <span class="text-ink font-medium text-right break-all">{{ testResult.decision.target || '留在原文件夹' }}</span>
        </div>
        <div class="flex items-start justify-between gap-2">
          <span class="text-ink-muted shrink-0">整理后名称</span>
          <span class="text-ink text-right break-all">{{ testResult.decision.name_after }}</span>
        </div>
      </div>
    </section>
  </div>
</template>
