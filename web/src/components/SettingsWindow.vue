<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import AboutSettingsTab from './AboutSettingsTab.vue'
import HotkeysSettingsTab from './HotkeysSettingsTab.vue'
import Icon from './Icon.vue'
import LiveCaptureSettingsTab from './LiveCaptureSettingsTab.vue'
import MeasureSettingsTab from './MeasureSettingsTab.vue'
import ModulesSettingsTab from './ModulesSettingsTab.vue'
import MultiboxSettingsTab from './MultiboxSettingsTab.vue'
import PerformanceSettingsTab from './PerformanceSettingsTab.vue'
import RuntimeSettingsTab from './RuntimeSettingsTab.vue'
import ThemeSettingsTab from './ThemeSettingsTab.vue'
import { api } from '../api'
import { useStateStream } from '../composables/useStateStream'
import { edition } from '../edition'
import {
  STREAMER_ENABLED,
  StreamerPlaymodSettingsTab,
  StreamerSettingsSection,
  streamerSettingsSearchEntries,
} from '../edition/streamer'
import { syncAppTheme } from '../theme/engine'
import type { AppState, Preferences } from '../types'
import { buildSettingsSearchIndex, filterSettingsSearch, type SettingsSearchEntry } from '../utils/settingsSearch'

type SettingsTab = string
type NavIcon =
  | 'monitor'
  | 'bell'
  | 'grid'
  | 'palette'
  | 'ruler'
  | 'keyboard'
  | 'crown'
  | 'folder-open'
  | 'video'
  | 'zap'
  | 'swords'
  | 'info'
type BadgeTone = 'streamer' | 'danger' | 'warn' | 'accent'

interface NavItem {
  key: SettingsTab
  label: string
  icon: NavIcon
  badge?: string
  badgeTone?: BadgeTone
}

interface NavGroup {
  title: string
  items: NavItem[]
}

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')

const state = ref<AppState | null>(null)
const activeTab = ref<SettingsTab>('performance')
const searchQuery = ref('')
const searchInputRef = ref<HTMLInputElement | null>(null)
const mainScrollRef = ref<HTMLElement | null>(null)
const multiboxTabRef = ref<InstanceType<typeof MultiboxSettingsTab> | null>(null)

const toastText = ref('')
const toastErr = ref(false)
let toastTimer: number | undefined
let highlightTimer: number | undefined

const NAV_GROUPS = computed<NavGroup[]>(() => {
  const extraItems: NavItem[] = edition.extraSettingsTabs.map((t) => ({
    key: t.key,
    label: t.label,
    icon: t.icon,
  }))

  const gameItems: NavItem[] = [
    { key: 'performance', label: '画面与性能', icon: 'monitor' },
    { key: 'multibox', label: '多开与提醒', icon: 'bell' },
    { key: 'measure', label: '实战辅助', icon: 'ruler' },
    ...extraItems,
  ]

  const groups: NavGroup[] = [
    {
      title: '游戏与实战',
      items: gameItems,
    },
  ]

  if (!isMacOS) {
    const streamingItems: NavItem[] = STREAMER_ENABLED
      ? [
          { key: 'live_capture', label: '直播画布采集', icon: 'video' },
          { key: 'playmod', label: '海克斯与玩法', icon: 'zap', badge: '主播', badgeTone: 'streamer' },
          { key: 'pvp', label: 'PVP 战报与解说', icon: 'swords', badge: '主播', badgeTone: 'streamer' },
        ]
      : [{ key: 'streaming', label: '直播与录屏', icon: 'video' }]

    groups.push({
      title: '直播专区',
      items: streamingItems,
    })
  }

  const uiItems: NavItem[] = [
    { key: 'window', label: '窗口与布局', icon: 'grid' },
    { key: 'appearance', label: '外观与主题', icon: 'palette' },
  ]
  if (!isMacOS) {
    uiItems.push({ key: 'hotkeys', label: '快捷键', icon: 'keyboard' })
  }
  groups.push({
    title: '界面与操控',
    items: uiItems,
  })

  const aboutBadge = edition.getAboutNavBadge(state.value, isMacOS)
  groups.push({
    title: '系统',
    items: [
      { key: 'runtime', label: '存储与维护', icon: 'folder-open' },
      {
        key: 'about',
        label: '关于',
        icon: 'info',
        badge: aboutBadge?.label,
        badgeTone: aboutBadge?.tone,
      },
    ],
  })

  return groups
})

const VALID_TABS = computed(() => NAV_GROUPS.value.flatMap((g) => g.items.map((i) => i.key)))
const footerMeta = computed(() => edition.getSettingsFooterMeta(state.value, isMacOS))

const SEARCH_INDEX = computed(() =>
  buildSettingsSearchIndex({
    streamer: STREAMER_ENABLED,
    hasProCapture: !isMacOS && Boolean(edition.MeasureExtra),
    isMacOS,
    streamerEntries: isMacOS ? [] : streamerSettingsSearchEntries,
    extraEntries: edition.extraSettingsSearchEntries,
  })
)

const searchResults = computed(() => filterSettingsSearch(SEARCH_INDEX.value, searchQuery.value))

function badgeClasses(tone?: BadgeTone): string {
  switch (tone) {
    case 'danger':
      return 'bg-red-600 text-white border-red-600'
    case 'warn':
      return 'bg-amber-500/20 text-amber-600 dark:text-amber-400 border-amber-500/40'
    case 'accent':
      return 'bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] border-transparent'
    default:
      return 'bg-rose-500/15 text-rose-500 border-rose-500/30'
  }
}

function notify(msg: string, isErr = false) {
  toastText.value = msg
  toastErr.value = isErr
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastText.value = ''
  }, isErr ? 3200 : 2000)
}

async function patchArbitraryPref(patch: Record<string, unknown>, okMsg = '') {
  try {
    await api.updatePreferences(patch as Partial<Preferences>)
    if (okMsg) notify(okMsg)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function scrollToSection(sectionId: string) {
  if (!sectionId) return
  await nextTick()
  if (sectionId === 'sec-chat-alert') {
    multiboxTabRef.value?.expandChatDetails()
    await nextTick()
  }
  const targetEl = document.getElementById(sectionId)
  if (targetEl) {
    targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' })
    targetEl.classList.remove('settings-search-hit')
    void targetEl.offsetWidth
    targetEl.classList.add('settings-search-hit')
    window.clearTimeout(highlightTimer)
    highlightTimer = window.setTimeout(() => {
      targetEl.classList.remove('settings-search-hit')
    }, 1800)
  } else if (mainScrollRef.value) {
    mainScrollRef.value.scrollTop = 0
  }
}

function resolveTabAndSection(raw: string): { tab: string; sectionId: string } {
  const [beforeHash, sectionId = ''] = raw.trim().split('#')
  const [tabPart, subPart] = beforeHash.split(':')

  if (tabPart === 'general') {
    if (['sec-audio-control', 'sec-turn-alert', 'sec-chat-alert', 'sec-online-guard'].includes(sectionId)) {
      return { tab: 'multibox', sectionId }
    }
    if (['sec-window-preset', 'sec-close-action'].includes(sectionId)) {
      return { tab: 'window', sectionId }
    }
    return { tab: 'performance', sectionId }
  }
  if (tabPart === 'modules') {
    return { tab: 'window', sectionId }
  }
  if (tabPart === 'streaming') {
    if (STREAMER_ENABLED) {
      if (subPart === 'playmod') return { tab: 'playmod', sectionId }
      if (subPart === 'pvp') return { tab: 'pvp', sectionId }
      return { tab: 'live_capture', sectionId }
    }
    return { tab: 'streaming', sectionId }
  }
  if (tabPart === 'live_capture' && !STREAMER_ENABLED) {
    return { tab: 'streaming', sectionId }
  }
  if (tabPart === 'runtime' && (sectionId === 'sec-version-update' || sectionId === 'sec-community')) {
    return { tab: 'about', sectionId }
  }
  return { tab: tabPart, sectionId }
}

function selectTab(raw: string) {
  if (!raw.trim()) return
  const { tab, sectionId } = resolveTabAndSection(raw)
  if (VALID_TABS.value.includes(tab)) {
    searchQuery.value = ''
    activeTab.value = tab
    if (sectionId) {
      void scrollToSection(sectionId)
    } else if (mainScrollRef.value) {
      mainScrollRef.value.scrollTop = 0
    }
  }
}

async function jumpToSearchEntry(entry: SettingsSearchEntry) {
  searchQuery.value = ''
  activeTab.value = entry.tab
  await scrollToSection(entry.id)
}

function onSearchKeyDown(ev: KeyboardEvent) {
  if (ev.key === 'Escape') {
    searchQuery.value = ''
    searchInputRef.value?.blur()
  } else if (ev.key === 'Enter' && searchResults.value.length > 0) {
    ev.preventDefault()
    void jumpToSearchEntry(searchResults.value[0])
  }
}

function onGlobalKeyDown(ev: KeyboardEvent) {
  if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'k') {
    ev.preventDefault()
    searchInputRef.value?.focus()
    searchInputRef.value?.select()
  }
}

const stateStream = useStateStream({
  url: '/api/events?lite=1',
  disconnectWhenHidden: true,
  onState: (next) => {
    state.value = next
  },
})

watch(activeTab, (tab) => {
  edition.trackPV(`settings_${tab}`)
})

// SettingsWindow stays immune to arbitrary user layout CSS; it only follows light/dark polarity.
watch(
  () => state.value,
  (next) => {
    void syncAppTheme(next, { allowCustomCSS: false, allowWallpaper: false })
  },
  { immediate: true }
)

onMounted(async () => {
  const initTab = new URLSearchParams(window.location.search).get('tab') || ''
  if (initTab) selectTab(initTab)

  ;(window as unknown as { __ddtSelectSettingsTab?: (t: string) => void }).__ddtSelectSettingsTab = (t: string) => {
    selectTab(t)
  }

  window.addEventListener('keydown', onGlobalKeyDown, true)
  await stateStream.start()
  edition.trackPV(`settings_${activeTab.value}`)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onGlobalKeyDown, true)
  window.clearTimeout(highlightTimer)
  window.clearTimeout(toastTimer)
  stateStream.stop()
})
</script>

<template>
  <div class="w-full h-full flex bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] select-none relative overflow-hidden">
    <!-- Left Category Rail + Global Keyword Search -->
    <aside class="w-[188px] bg-[var(--ddt-bg-app)] border-r border-[var(--ddt-border)] py-2.5 px-2 flex flex-col justify-between shrink-0 gap-2">
      <div class="flex flex-col min-h-0 flex-1 gap-2">
        <!-- Keyword Search Box (Ctrl+K) -->
        <div class="relative shrink-0">
          <Icon name="search" :size="12" class="absolute left-2 top-1/2 -translate-y-1/2 text-[var(--ddt-text-muted)] pointer-events-none" />
          <input
            ref="searchInputRef"
            v-model="searchQuery"
            type="text"
            placeholder="搜索设置 (Ctrl+K)"
            class="w-full h-[28px] pl-7 pr-6 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[11.5px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] outline-none focus:border-[var(--ddt-accent)]"
            @keydown="onSearchKeyDown"
          />
          <button
            v-if="searchQuery"
            type="button"
            class="absolute right-1.5 top-1/2 -translate-y-1/2 w-4 h-4 rounded flex items-center justify-center text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
            title="清空搜索"
            @click="searchQuery = ''"
          >
            <Icon name="close" :size="10" />
          </button>
        </div>

        <!-- Grouped Category Rail -->
        <nav class="flex-1 overflow-y-auto thin-scroll space-y-2.5 pr-0.5">
          <div v-for="group in NAV_GROUPS" :key="group.title" class="space-y-0.5">
            <div class="px-2 pb-0.5 text-[10px] font-medium tracking-wider text-[var(--ddt-text-muted)]">
              {{ group.title }}
            </div>
            <button
              v-for="item in group.items"
              :key="item.key"
              type="button"
              class="w-full h-[30px] px-2.5 rounded-[var(--ddt-radius-md)] flex items-center justify-between gap-1.5 text-left transition cursor-pointer"
              :class="
                !searchQuery.trim() && activeTab === item.key
                  ? 'bg-[var(--ddt-bg-active)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
              "
              @click="selectTab(item.key)"
            >
              <span class="flex items-center gap-2 min-w-0">
                <Icon
                  :name="item.icon"
                  :size="14"
                  :class="!searchQuery.trim() && activeTab === item.key ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-muted)]'"
                />
                <span class="truncate">{{ item.label }}</span>
              </span>
              <span
                v-if="item.badge"
                class="px-1 py-0.2 rounded text-[9.5px] font-medium border shrink-0"
                :class="badgeClasses(item.badgeTone)"
              >
                {{ item.badge }}
              </span>
            </button>
          </div>
        </nav>
      </div>

      <!-- Clickable Real-Time Version & Update Status Footer -->
      <button
        type="button"
        class="w-full px-2 py-1.5 border-t border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-left flex items-center justify-between gap-1.5 text-[11px] shrink-0 cursor-pointer transition"
        title="查看版本更新与关于信息"
        @click="selectTab('about')"
      >
        <span class="font-mono text-[var(--ddt-text-muted)] truncate">
          {{ edition.appName }} v{{ footerMeta.version }}
        </span>
        <span
          class="shrink-0 text-[10px]"
          :class="
            footerMeta.highlight
              ? 'px-1.5 py-0.2 rounded bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] font-medium'
              : 'text-[var(--ddt-text-muted)]'
          "
        >
          {{ footerMeta.statusText }}
        </span>
      </button>
    </aside>

    <!-- Right Configuration Content -->
    <main ref="mainScrollRef" class="flex-1 min-w-0 h-full overflow-y-auto thin-scroll p-5">
      <!-- ==================== Keyword Search Results View ==================== -->
      <div v-if="searchQuery.trim()" class="max-w-[540px] space-y-3">
        <div class="flex items-center justify-between gap-2">
          <div>
            <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">
              搜索「{{ searchQuery.trim() }}」
            </h2>
            <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
              {{
                searchResults.length > 0
                  ? `共命中 ${searchResults.length} 项设置，点击直接跳转定位（按 Enter 直达首项）`
                  : isMacOS
                    ? '未找到匹配的设置项，试试搜索：防降帧、字体、辅助线、力度、主题、缓存、日志'
                    : STREAMER_ENABLED
                      ? '未找到匹配的设置项，试试搜索：直播、防穿帮、海克斯、上帝视角、变速、辅助线、力度、日志'
                      : '未找到匹配的设置项，试试搜索：直播、防穿帮、防降帧、变速、辅助线、力度、快捷键、日志'
              }}
            </p>
          </div>
          <button
            type="button"
            class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer shrink-0"
            @click="searchQuery = ''"
          >
            返回设置
          </button>
        </div>

        <div v-if="searchResults.length > 0" class="space-y-2">
          <button
            v-for="entry in searchResults"
            :key="entry.id"
            type="button"
            class="w-full p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] hover:border-[var(--ddt-accent)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-left transition cursor-pointer space-y-1"
            @click="jumpToSearchEntry(entry)"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="font-semibold text-[12.5px] text-[var(--ddt-text-primary)]">{{ entry.title }}</span>
              <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] text-[10px] text-[var(--ddt-accent)] shrink-0">
                {{ entry.tabLabel }}{{ entry.subTabLabel ? ` › ${entry.subTabLabel}` : '' }}
              </span>
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">{{ entry.desc }}</div>
          </button>
        </div>
      </div>

      <!-- ==================== 1. 游戏与实战 ==================== -->
      <PerformanceSettingsTab
        v-else-if="activeTab === 'performance'"
        :state="state"
        @notify="notify"
        @select-tab="selectTab"
      />

      <MultiboxSettingsTab
        v-else-if="activeTab === 'multibox'"
        ref="multiboxTabRef"
        :state="state"
        @notify="notify"
      />

      <MeasureSettingsTab
        v-else-if="activeTab === 'measure'"
        :state="state"
        @notify="notify"
      />

      <div
        v-else-if="edition.SettingsExtraTab && edition.extraSettingsTabs.some((t) => t.key === activeTab)"
        :id="`sec-extra-${activeTab}`"
      >
        <component
          :is="edition.SettingsExtraTab"
          :state="state"
          :active="true"
          @notify="notify"
        />
      </div>

      <!-- ==================== 2. 直播专区 (Windows) ==================== -->
      <LiveCaptureSettingsTab
        v-else-if="!isMacOS && (activeTab === 'streaming' || activeTab === 'live_capture')"
        :state="state"
        @notify="notify"
        @select-tab="selectTab"
      />

      <div v-else-if="!isMacOS && STREAMER_ENABLED && activeTab === 'playmod'" class="max-w-[560px] space-y-4">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">海克斯与 AI 玩法</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            纯桌面外壳安全实现单机随机海克斯、观众上帝视角与 AI 玩法工坊（紧急清空热键 Ctrl+Shift+F12）
          </p>
        </div>
        <StreamerPlaymodSettingsTab
          :state="state"
          @patch="patchArbitraryPref"
          @notify="notify"
        />
      </div>

      <div v-else-if="!isMacOS && STREAMER_ENABLED && activeTab === 'pvp'" class="max-w-[560px] space-y-4">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">PVP 战报与解说</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            配置 1V1~4V4 实时胜率与伤害榜画内 HUD、DeepSeek AI 实时解说及赛事随机抽图浮窗
          </p>
        </div>
        <StreamerSettingsSection
          :state="state"
          @patch="patchArbitraryPref"
        />
      </div>

      <!-- ==================== 3. 界面与操控 ==================== -->
      <ModulesSettingsTab
        v-else-if="activeTab === 'window'"
        :state="state"
        @notify="notify"
        @select-tab="selectTab"
      />

      <ThemeSettingsTab
        v-else-if="activeTab === 'appearance'"
        :state="state"
        @notify="notify"
      />

      <HotkeysSettingsTab
        v-else-if="!isMacOS && activeTab === 'hotkeys'"
        :state="state"
        @notify="notify"
      />

      <!-- ==================== 4. 系统 ==================== -->
      <RuntimeSettingsTab
        v-else-if="activeTab === 'runtime'"
        :state="state"
        @notify="notify"
      />

      <AboutSettingsTab
        v-else-if="activeTab === 'about'"
        :state="state"
        @notify="notify"
        @select-tab="selectTab"
      />
    </main>

    <!-- Toast -->
    <div
      v-if="toastText"
      class="absolute bottom-3 right-4 z-50 px-3 py-1.5 rounded-[var(--ddt-radius-sm)] text-white shadow-md pointer-events-none"
      :class="toastErr ? 'bg-red-700' : 'bg-[var(--ddt-bg-toast)]'"
    >
      {{ toastText }}
    </div>
  </div>
</template>

<style scoped>
:deep(.settings-search-hit),
.settings-search-hit {
  animation: ddtSettingsPulse 1.6s ease-out;
  border-radius: 6px;
}

@keyframes ddtSettingsPulse {
  0% {
    box-shadow: 0 0 0 2px var(--ddt-accent);
    background-color: var(--ddt-accent-soft);
  }
  100% {
    box-shadow: 0 0 0 0 transparent;
  }
}
</style>
