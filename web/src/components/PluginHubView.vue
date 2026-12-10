<script setup>
import { ref, computed } from 'vue'
import { api } from '../api'
import LoomIcon from './LoomIcon.vue'
import PluginCard from './PluginCard.vue'
import TreeOfflineDrawer from './TreeOfflineDrawer.vue'
import DateFoldDrawer from './DateFoldDrawer.vue'
import PluginConfigModal from './PluginConfigModal.vue'
import RulesView from './RulesView.vue'

const props = defineProps({
  overview: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['toast', 'refresh-overview', 'open-records'])

const activeSubView = ref('')
const togglingId = ref('')
const treeDrawerOpen = ref(false)
const dateFoldDrawerOpen = ref(false)
const configModalOpen = ref(false)
const configPluginId = ref('')

const pluginStates = computed(() => props.overview?.plugins || {})

function isPluginEnabled(id, fallback = true) {
  const st = pluginStates.value[id]
  return st ? st.enabled !== false : fallback
}

const p115QuotaText = computed(() => {
  const r = props.overview?.p115_risk
  if (!r) return '安全限速已开启'
  if (r.circuit === 'open') return '风控保护冷却中'
  return `今日安全余量：每小时 ${r.hour_used || 0}/${r.hour_limit || 200} · 每日 ${r.day_used || 0}/${r.day_limit || 1200}`
})

const groups = computed(() => {
  const ov = props.overview || {}
  const br = ov.loom_bridge || {}
  const cd2On = !!ov.cd2_connected
  const p115On = !!ov.p115_connected
  const circuitOpen = ov.p115_risk?.circuit === 'open' || !!br.circuit_open

  return [
    {
      key: 'rules_ext',
      title: '整理规则与玩法',
      subtitle: '默认已经配好常用规则，直接就能用；想加自己的分类随时点开改',
      items: [
        {
          id: 'rules_engine',
          icon: 'rules',
          title: '自动分类规则',
          tag: '已就绪',
          desc: '设置“文件名含什么词就放进哪个文件夹”、自动清广告和不想动的文件夹。',
          statusText: '默认规则已生效',
          statusTone: 'ok',
          meta: '开箱即用 · 随时可以添加或关闭单条分类',
          enabled: true,
          toggleable: false,
          primaryLabel: '查看 / 编辑',
          primaryIcon: 'sliders',
          secondaryLabel: ''
        },
        {
          id: 'tree_offline',
          icon: 'tree',
          title: '115 目录树离线整理',
          tag: '0 风险',
          desc: '导入 115 导出的目录树文本，不发任何网盘请求就能先看全部分类效果。',
          statusText: '离线预览',
          statusTone: 'ok',
          meta: '适合存量几千上万个旧文件，完全不触发风控',
          enabled: isPluginEnabled('tree_offline', true),
          toggleable: true,
          primaryLabel: '导入预览',
          primaryIcon: 'upload',
          secondaryLabel: ''
        },
        {
          id: 'date_folder',
          icon: 'calendar',
          title: '日期目录按月整理',
          tag: '归档',
          desc: '把每天新建的散落日期文件夹自动收进「年/年月」目录，保留最近几天不动。',
          statusText: '按需使用',
          statusTone: 'neutral',
          meta: '不重复扫描网盘 · 生成后确认再执行',
          enabled: isPluginEnabled('date_folder', true),
          toggleable: true,
          primaryLabel: '打开归档',
          primaryIcon: 'play',
          secondaryLabel: ''
        }
      ]
    },
    {
      key: 'storage',
      title: '网盘与 Loom 联动',
      subtitle: '115 登录信息默认自动借用 Loom，接入 CD2 后浏览走缓存更防风控',
      items: [
        {
          id: 'cd2_conn',
          icon: 'server',
          title: 'CloudDrive2 (CD2)',
          tag: '防风控推荐',
          desc: '填地址和账号即可接入，浏览 115 读本地缓存，整理时直接云端秒移。',
          statusText: cd2On ? '已连接' : '未连接',
          statusTone: cd2On ? 'ok' : 'warn',
          meta: ov.cd2_address ? `${ov.cd2_address} · 默认目录 ${ov.cd2_root_path || '/115'}` : '只需填写 CD2 地址与账号即可使用',
          enabled: cd2On,
          toggleable: true,
          primaryLabel: '连接设置',
          primaryIcon: 'settings',
          secondaryLabel: ''
        },
        {
          id: 'p115_conn',
          icon: 'cloud',
          title: '115 与 Loom 双向联动',
          tag: ov.loom_link?.enabled ? '已互连' : br.available ? '共享目录' : '待配对',
          desc: '输入 Loom 地址一键双向配对（或共享数据目录），解压完实时发指令到这边，点任务互跳。',
          statusText: circuitOpen
            ? '风控保护中'
            : ov.loom_link?.enabled
              ? `已互连 Loom`
              : p115On
                ? ov.p115_source === 'loom_bridge'
                  ? '已自动借用 Loom'
                  : '已连接 115'
                : '点此输入地址配对',
          statusTone: circuitOpen ? 'danger' : ov.loom_link?.enabled || p115On ? 'ok' : 'warn',
          meta: ov.loom_link?.enabled && ov.loom_link?.loom_url ? `${ov.loom_link.loom_url} · ${p115QuotaText.value}` : p115QuotaText.value,
          enabled: ov.loom_link?.enabled || p115On,
          toggleable: false,
          primaryLabel: '联动配对',
          primaryIcon: 'link',
          secondaryLabel: ''
        }
      ]
    }
  ]
})

async function handleToggle(card, nextVal) {
  if (card.id === 'cd2_conn' && nextVal && !props.overview?.cd2_address) {
    openConfig('cd2_conn')
    return
  }
  togglingId.value = card.id
  try {
    await api(`/api/v1/plugins/${card.id}`, {
      method: 'PUT',
      body: { enabled: nextVal }
    })
    emit('toast', `${card.title}已${nextVal ? '开启' : '关闭'}`)
    emit('refresh-overview')
  } catch (e) {
    emit('toast', e.message, 'error')
  } finally {
    togglingId.value = ''
  }
}

function openConfig(pluginId) {
  configPluginId.value = pluginId
  configModalOpen.value = true
}

function handleRun(card) {
  if (card.toggleable && !card.enabled && card.id !== 'cd2_conn') {
    emit('toast', `请先打开「${card.title}」右上角开关`, 'error')
    return
  }
  switch (card.id) {
    case 'rules_engine':
      activeSubView.value = 'rules'
      break
    case 'tree_offline':
      treeDrawerOpen.value = true
      break
    case 'date_folder':
      dateFoldDrawerOpen.value = true
      break
    case 'cd2_conn':
    case 'p115_conn':
      openConfig(card.id)
      break
  }
}

function resetSubView() {
  activeSubView.value = ''
}

defineExpose({ openConfig, resetSubView })
</script>

<template>
  <!-- Inline Simple Rules Sub-View inside Plugin Center -->
  <div v-if="activeSubView === 'rules'" class="space-y-4">
    <div class="loom-panel rounded-xl px-4 py-3 flex flex-wrap items-center justify-between gap-3">
      <div class="flex items-center gap-3 min-w-0">
        <button
          type="button"
          class="h-8 px-3 rounded-lg border border-subtle bg-surface hover:border-strong text-xs font-medium text-ink-secondary hover:text-ink inline-flex items-center gap-1.5 cursor-pointer shrink-0"
          @click="activeSubView = ''"
        >
          <LoomIcon name="arrow-left" :size="14" />
          <span>返回插件中心</span>
        </button>
        <div class="min-w-0">
          <div class="text-sm font-semibold text-ink truncate">自动分类规则</div>
          <div class="text-[11px] text-ink-muted truncate">默认已配好常用规则，不改也能直接用</div>
        </div>
      </div>
    </div>

    <RulesView @toast="(m, t) => emit('toast', m, t)" />
  </div>

  <!-- Clean 2-Group Plugin Hub (5 focused cards) -->
  <div v-else class="space-y-6">
    <section v-for="grp in groups" :key="grp.key" class="space-y-3">
      <div class="px-0.5">
        <h2 class="text-sm font-semibold text-ink tracking-tight">{{ grp.title }}</h2>
        <p class="text-xs text-ink-muted mt-0.5">{{ grp.subtitle }}</p>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3.5">
        <PluginCard
          v-for="card in grp.items"
          :key="card.id"
          :icon="card.icon"
          :title="card.title"
          :tag="card.tag"
          :desc="card.desc"
          :status-text="card.statusText"
          :status-tone="card.statusTone"
          :meta="card.meta"
          :enabled="card.enabled"
          :toggleable="card.toggleable"
          :toggle-busy="togglingId === card.id"
          :primary-label="card.primaryLabel"
          :primary-icon="card.primaryIcon"
          :secondary-label="card.secondaryLabel"
          @run="handleRun(card)"
          @config="openConfig(card.id)"
          @toggle="handleToggle(card, $event)"
        />
      </div>
    </section>

    <TreeOfflineDrawer
      :open="treeDrawerOpen"
      @close="treeDrawerOpen = false"
      @toast="(m, t) => emit('toast', m, t)"
      @open-records="emit('open-records')"
    />

    <DateFoldDrawer
      :open="dateFoldDrawerOpen"
      @close="dateFoldDrawerOpen = false"
      @toast="(m, t) => emit('toast', m, t)"
      @open-records="emit('open-records')"
    />

    <PluginConfigModal
      :open="configModalOpen"
      :plugin-id="configPluginId"
      :overview="overview"
      @close="configModalOpen = false"
      @toast="(m, t) => emit('toast', m, t)"
      @saved="emit('refresh-overview')"
    />
  </div>
</template>
