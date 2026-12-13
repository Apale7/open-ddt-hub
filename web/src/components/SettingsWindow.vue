<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import {
  STREAMER_ENABLED,
  StreamerPlaymodSettingsTab,
  StreamerSettingsSection,
  streamerSettingsSearchEntries,
} from '../edition/streamer'
import ModulesSettingsTab from './ModulesSettingsTab.vue'
import ThemeSettingsTab from './ThemeSettingsTab.vue'
import { api } from '../api'
import { edition } from '../edition'
import { syncAppTheme } from '../theme/engine'
import { STYLE_TAG_OPTIONS, buildAIChatBubblePrompt, type PromptBaseMode } from '../theme/prompt'
import type {
  AppState,
  BackgroundSyncMode,
  ChatAlertClickMode,
  ChatAlertDirection,
  ChatAlertStyle,
  FlashQuality,
  LoadingAccelMode,
  PerfOverview,
  Preferences,
} from '../types'
import { DEFAULT_POWER_METHODS, POWER_METHODS } from '../utils/powerTable'
import { buildSettingsSearchIndex, filterSettingsSearch, type SettingsSearchEntry } from '../utils/settingsSearch'
import { DEFAULT_SPEED_PRESETS, getSpeedPresetHotkeyConflicts } from '../utils/speed'
import { useStateStream } from '../composables/useStateStream'

type SettingsTab = string
type StreamingSubTab = 'playmod' | 'capture' | 'pvp'
type NavIcon = 'monitor' | 'grid' | 'palette' | 'ruler' | 'keyboard' | 'crown' | 'folder-open' | 'video'

interface NavItem {
  key: SettingsTab
  label: string
  icon: NavIcon
  badge?: string
}

interface NavGroup {
  title: string
  items: NavItem[]
}

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')

const NAV_GROUPS = computed<NavGroup[]>(() => {
  const streamingItem: NavItem = {
    key: 'streaming',
    label: STREAMER_ENABLED ? '直播与玩法' : '直播与录屏',
    icon: 'video',
    badge: STREAMER_ENABLED ? '主播' : undefined,
  }
  const extraItems: NavItem[] = edition.extraSettingsTabs.map((t) => ({
    key: t.key,
    label: t.label,
    icon: t.icon,
  }))
  const extGroupItems = isMacOS ? extraItems : [streamingItem, ...extraItems]
  const uiGroupItems: NavItem[] = [
    { key: 'modules', label: '界面与模块', icon: 'grid' },
    { key: 'appearance', label: '外观与主题', icon: 'palette' },
  ]
  if (!isMacOS) {
    uiGroupItems.push({ key: 'hotkeys', label: '快捷键', icon: 'keyboard' })
  }
  const groups: NavGroup[] = [
    {
      title: '游戏与实战',
      items: [
        { key: 'general', label: '画面与多开', icon: 'monitor' },
        { key: 'measure', label: '实战辅助', icon: 'ruler' },
      ],
    },
  ]
  if (extGroupItems.length > 0) {
    groups.push({
      title: isMacOS ? '扩展服务' : '直播与扩展',
      items: extGroupItems,
    })
  }
  groups.push(
    {
      title: '界面与操作',
      items: uiGroupItems,
    },
    {
      title: '系统',
      items: [{ key: 'runtime', label: '系统与运维', icon: 'folder-open' }],
    }
  )
  return groups
})

const VALID_TABS = computed(() => NAV_GROUPS.value.flatMap((g) => g.items.map((i) => i.key)))

const searchQuery = ref('')
const searchInputRef = ref<HTMLInputElement | null>(null)
const mainScrollRef = ref<HTMLElement | null>(null)
const streamingSubTab = ref<StreamingSubTab>(STREAMER_ENABLED ? 'playmod' : 'capture')
let highlightTimer: number | undefined
const showChatAlerts = computed(() => isMacOS || prefs.value?.home_layout === 'sidebar')
const chatDetailsOpen = ref(false)

const SEARCH_INDEX = computed(() =>
  buildSettingsSearchIndex({
    streamer: STREAMER_ENABLED,
    hasProCapture: !isMacOS && Boolean(edition.MeasureExtra),
    isMacOS,
    hideChatAlerts: !showChatAlerts.value,
    streamerEntries: isMacOS ? [] : streamerSettingsSearchEntries,
    extraEntries: edition.extraSettingsSearchEntries,
  })
)

const searchResults = computed(() => filterSettingsSearch(SEARCH_INDEX.value, searchQuery.value))

async function jumpToSearchEntry(entry: SettingsSearchEntry) {
  searchQuery.value = ''
  activeTab.value = entry.tab
  if (entry.id === 'sec-chat-alert') chatDetailsOpen.value = true
  if (entry.tab === 'streaming' && entry.subTab) {
    streamingSubTab.value = entry.subTab as StreamingSubTab
  }
  await nextTick()
  const targetEl = document.getElementById(entry.id)
  if (targetEl) {
    targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' })
    targetEl.classList.remove('settings-search-hit')
    // Force reflow so rapid repeat clicks replay animation cleanly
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

function onSearchKeyDown(ev: KeyboardEvent) {
  if (ev.key === 'Escape') {
    searchQuery.value = ''
    searchInputRef.value?.blur()
  } else if (ev.key === 'Enter' && searchResults.value.length > 0) {
    ev.preventDefault()
    void jumpToSearchEntry(searchResults.value[0])
  }
}

const FLASH_QUALITIES: { key: FlashQuality; label: string; desc: string }[] = [
  { key: 'low', label: '低', desc: '关闭矢量抗锯齿，CPU 占用最低' },
  { key: 'medium', label: '中', desc: '2×2 矢量抗锯齿，兼顾清晰度与轻量开销' },
  { key: 'high', label: '高', desc: '4×4 矢量抗锯齿 + 静态位图平滑（推荐：画质与 CPU 占用最均衡）' },
  { key: 'best', label: '极高', desc: '4×4 抗锯齿 + 强制逐帧动态位图重采样（CPU 占用显著增高，对位图画面提升极小）' },
]

const LOADING_ACCEL_MODES: { key: LoadingAccelMode; label: string; sub: string; desc: string }[] = [
  {
    key: 'standard',
    label: '标准',
    sub: '原生基线',
    desc: '沿用原服加载器和游戏缓存，关闭自动提速、共享资源缓存与预取。保留房间识别、提醒和手动变速等辅助功能。',
  },
  {
    key: 'fast',
    label: '高速',
    sub: '仅加速登录',
    desc: '预载组件，复用登录配置与静态 XML，加载期间临时提速。进服后恢复所选速度，人物、背包和战斗资源由原服加载器管理。',
  },
  {
    key: 'turbo',
    label: '极速',
    sub: '预解析与共享缓存',
    desc: '尝试并发加载、资源预解析和内存图标包。进服后仍会接管部分资源。若感觉卡顿，可切回高速或标准。',
  },
]

const BG_SYNC_MODES: { key: BackgroundSyncMode; label: string; sub: string; desc: string }[] = [
  {
    key: 'off',
    label: '关闭',
    sub: '后台节能',
    desc: '后台账号可自然降帧。高速和极速档在登录及刷新期间会短暂保持同步。',
  },
  {
    key: 'smart',
    label: '智能同步',
    sub: '房间与战斗同步',
    desc: '房间及战斗期间保持后台同步，回主城后允许自然降帧，适合多开刷副本。',
  },
  {
    key: 'always',
    label: '始终同步',
    sub: '全程后台同步',
    desc: '所有后台账号全程维持满帧不降帧（含主城站街与活动动画），适合需要主城动画持续推进的场景。',
  },
]

const WINDOW_PRESETS: { key: string; label: string; sub: string }[] = [
  { key: 'compact', label: '1000 × 600', sub: '1.0× 标准' },
  { key: 'medium', label: '1250 × 750', sub: '1.25× 适中' },
  { key: 'large', label: '1500 × 900', sub: '1.5× 大屏' },
  { key: 'maximized', label: '最大化', sub: '全屏等比居中' },
]

const GUIDE_COLOR_SWATCHES = [
  { hex: '#00E5FF', label: '青色' },
  { hex: '#FFD600', label: '明黄' },
  { hex: '#FF5252', label: '珊瑚红' },
  { hex: '#4ADE80', label: '翠绿' },
  { hex: '#FFFFFF', label: '纯白' },
]

const HEIGHT_GUIDE_MODES: { divisions: 3 | 4 | 5 | 6; label: string; sub: string }[] = [
  { divisions: 3, label: '三等分', sub: '2 条水平线' },
  { divisions: 4, label: '四等分', sub: '3 条水平线' },
  { divisions: 5, label: '五等分', sub: '4 条水平线' },
  { divisions: 6, label: '六等分', sub: '5 条水平线' },
]

const state = ref<AppState | null>(null)
const activeTab = ref<SettingsTab>('general')
const toastText = ref('')
const toastErr = ref(false)
let toastTimer: number | undefined

const fontChangedWhileOnline = ref(false)
const runtimeChangedWhileOnline = ref(false)
const localOpacity = ref(65)
const localChatWidth = ref(236)
const localChatOpacity = ref(92)
const localChatBlur = ref(12)
const localChatContrast = ref(100)
const showChatSkinStudio = ref(false)
const chatSkinTags = ref<string[]>(['glass'])
const chatSkinBaseMode = ref<PromptBaseMode>('custom')
const chatSkinPromptNote = ref('')
const chatSkinCSSDraft = ref('')
const busyChatSkin = ref(false)
const copiedChatPrompt = ref(false)
let copiedChatPromptTimer: number | undefined

const CHAT_ALERT_DIRECTIONS: { key: ChatAlertDirection; label: string; sub: string }[] = [
  { key: 'auto', label: '自动 (D→A)', sub: '左侧有空向外弹，贴边切向右' },
  { key: 'right', label: '固定向右 (A)', sub: '贴侧栏半透覆盖左上角' },
  { key: 'left', label: '固定向左 (D)', sub: '始终向主窗左侧桌面弹出' },
]

const CHAT_ALERT_STYLES: { key: ChatAlertStyle; label: string; sub: string }[] = [
  { key: 'native', label: '原生侧条', sub: '跟随主题 + 3px 红条' },
  { key: 'graphite', label: '智能石墨', sub: '浅壳暗泡 · 暗壳亮泡' },
  { key: 'slim', label: '单行极简', sub: '34px 轻薄条，悬停展开' },
  { key: 'fluent', label: '首字微卡', sub: '首字徽章 + 顶部倒计时' },
]

const CHAT_WIDTH_PRESETS = [
  { px: 200, label: '紧凑 200px' },
  { px: 236, label: '标准 236px' },
  { px: 290, label: '宽敞 290px' },
]

const CHAT_DURATION_OPTIONS = [
  { sec: 4, label: '4 秒' },
  { sec: 7, label: '7 秒' },
  { sec: 12, label: '12 秒' },
  { sec: 0, label: '常驻' },
]

function syncChatAlertLocalRefs(p?: Preferences | null) {
  if (!p) return
  if (typeof p.chat_alert_width === 'number' && p.chat_alert_width > 0) {
    localChatWidth.value = p.chat_alert_width
  }
  if (typeof p.chat_alert_opacity === 'number' && p.chat_alert_opacity > 0) {
    localChatOpacity.value = p.chat_alert_opacity
  }
  if (typeof p.chat_alert_blur === 'number') {
    localChatBlur.value = p.chat_alert_blur
  }
  if (typeof p.chat_alert_contrast === 'number' && p.chat_alert_contrast > 0) {
    localChatContrast.value = p.chat_alert_contrast
  }
  if (typeof p.chat_alert_custom_css === 'string' && !busyChatSkin.value) {
    chatSkinCSSDraft.value = p.chat_alert_custom_css
  }
}

function toggleChatSkinTag(id: string) {
  const idx = chatSkinTags.value.indexOf(id)
  if (idx >= 0) chatSkinTags.value.splice(idx, 1)
  else chatSkinTags.value.push(id)
}

async function onTestChatBubble() {
  try {
    await api.testChatAlert('')
    notify('已弹出测试气泡，可直接点击或悬停体验')
  } catch (e: unknown) {
    notify(e instanceof Error ? e.message : '测试气泡弹出失败', true)
  }
}

async function onCopyChatBubblePrompt() {
  const promptText = buildAIChatBubblePrompt({
    stylePresets: chatSkinTags.value,
    customStyles: [],
    baseMode: chatSkinBaseMode.value,
    opacity: localChatOpacity.value,
    blur: localChatBlur.value,
    widthDIP: localChatWidth.value,
    customRequest: chatSkinPromptNote.value,
  })
  try {
    await navigator.clipboard.writeText(promptText)
    copiedChatPrompt.value = true
    window.clearTimeout(copiedChatPromptTimer)
    copiedChatPromptTimer = window.setTimeout(() => {
      copiedChatPrompt.value = false
    }, 2200)
    notify('已复制 AI 气泡皮肤指令，粘贴给 DeepSeek / 豆包 / ChatGPT 即可生成')
  } catch {
    notify('复制失败，请检查剪贴板权限', true)
  }
}

async function onApplyChatBubbleCSS() {
  busyChatSkin.value = true
  try {
    await api.setChatAlertCustomCSS(chatSkinCSSDraft.value)
    notify(chatSkinCSSDraft.value.trim() ? '已应用自定义气泡皮肤' : '已恢复默认气泡样式')
  } catch (e: unknown) {
    notify(e instanceof Error ? e.message : 'CSS 校验未通过', true)
  } finally {
    busyChatSkin.value = false
  }
}

async function onResetChatBubbleCSS() {
  chatSkinCSSDraft.value = ''
  await onApplyChatBubbleCSS()
}
const showManualOCX = ref(false)
const manualOCXPath = ref('')
const busyOCX = ref(false)
const busyRefreshRuntime = ref(false)
const busyDiag = ref(false)
const busyExportLog = ref(false)
const busyResetPerf = ref(false)
const copiedDiag = ref(false)
const showDiagPreview = ref(false)
const diagText = ref('')
const perfOverview = ref<PerfOverview | null>(null)
let copiedDiagTimer: number | undefined
let perfPollTimer: number | undefined

const LIVE_RESOLUTION_PRESETS: { key: '1000x600' | '1250x750' | '1500x900'; label: string; sub: string }[] = [
  { key: '1000x600', label: '1000 × 600', sub: '标准 · 推荐' },
  { key: '1250x750', label: '1250 × 750', sub: '高清 1.25×' },
  { key: '1500x900', label: '1500 × 900', sub: '超清 1.5×' },
]

// Hotkey recorder state
type HotkeyTarget = 'speed' | 'guides' | 'power_table' | 'prev_session' | 'next_session'
const recordingTarget = ref<HotkeyTarget | null>(null)

function notify(msg: string, isErr = false) {
  toastText.value = msg
  toastErr.value = isErr
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastText.value = ''
  }, isErr ? 3200 : 2000)
}

function selectTab(raw: string) {
  const trimmed = raw.trim()
  if (!trimmed) return
  const [tabPart, subPart] = trimmed.split(':')
  if (VALID_TABS.value.includes(tabPart)) {
    searchQuery.value = ''
    activeTab.value = tabPart
    if (tabPart === 'streaming' && subPart) {
      if (subPart === 'playmod' || subPart === 'capture' || subPart === 'pvp') {
        streamingSubTab.value = STREAMER_ENABLED ? subPart : 'capture'
      }
    }
  }
}

const stateStream = useStateStream({
  url: '/api/events?lite=1',
  disconnectWhenHidden: true,
  onState: (next) => {
    state.value = next
    localOpacity.value = next.preferences.guides_opacity || 65
    syncChatAlertLocalRefs(next.preferences)
  },
})

onMounted(async () => {
  const initTab = new URLSearchParams(window.location.search).get('tab') || ''
  if (initTab) selectTab(initTab)

  ;(window as unknown as { __ddtSelectSettingsTab?: (t: string) => void }).__ddtSelectSettingsTab = (t: string) => {
    selectTab(t)
  }

  window.addEventListener('keydown', onGlobalKeyDown, true)
  document.addEventListener('visibilitychange', syncPerfPolling)
  await stateStream.start()
  syncPerfPolling()
  edition.trackPV(`settings_${activeTab.value}`)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onGlobalKeyDown, true)
  document.removeEventListener('visibilitychange', syncPerfPolling)
  stopPerfPolling()
  window.clearTimeout(copiedDiagTimer)
  window.clearTimeout(highlightTimer)
  stateStream.stop()
})

const prefs = computed(() => state.value?.preferences)
const speedPresetsCount = computed(() => {
  const list = prefs.value?.speed_presets
  return list && list.length > 0 ? Math.min(9, list.length) : DEFAULT_SPEED_PRESETS.length
})
const speedPresetConflictHints = computed(() => {
  if (!(prefs.value?.speed_preset_hotkeys ?? true)) return []
  const conflicts = getSpeedPresetHotkeyConflicts(prefs.value)
  const hints: string[] = []
  for (let i = 0; i < speedPresetsCount.value; i++) {
    const label = conflicts[i]
    if (label) {
      hints.push(`Alt+${i + 1} 已绑定给「${label}」`)
    }
  }
  return hints
})
const activeFlashQuality = computed<FlashQuality>(() => prefs.value?.flash_quality || 'high')
const activeFlashQualityDesc = computed(
  () => FLASH_QUALITIES.find((q) => q.key === activeFlashQuality.value)?.desc || FLASH_QUALITIES[2].desc
)
const activeLoadingAccelMode = computed<LoadingAccelMode>(() => prefs.value?.loading_accel_mode || 'fast')
const activeLoadingAccelDesc = computed(
  () => LOADING_ACCEL_MODES.find((m) => m.key === activeLoadingAccelMode.value)?.desc || LOADING_ACCEL_MODES[1].desc
)
const activeBgSyncMode = computed<BackgroundSyncMode>(() => prefs.value?.background_sync_mode || 'off')
const activeBgSyncDesc = computed(() => BG_SYNC_MODES.find((m) => m.key === activeBgSyncMode.value)?.desc || BG_SYNC_MODES[0].desc)
const activeSessionId = computed(() => state.value?.active_session_id || '')
const activeSession = computed(() => state.value?.sessions.find((s) => s.id === activeSessionId.value) || null)
const loadingModeLabel = (mode?: LoadingAccelMode) => LOADING_ACCEL_MODES.find((m) => m.key === mode)?.label
const runningModeLabel = computed(() => loadingModeLabel(activeSession.value?.loading_accel_mode))
const activeInBattle = computed(() => Boolean(activeSession.value?.stage === 'online' && activeSession.value?.in_battle))
const liveCapture = computed(() => state.value?.live_capture)
const lockableSessions = computed(() =>
  (state.value?.sessions || []).filter((s) => s.stage !== 'browser_login' && s.stage !== 'error')
)

function sessionDisplayLabel(s: { remark?: string; username: string; server_short?: string }) {
  const name = (s.remark || '').trim() || s.username
  return s.server_short ? `${name} [${s.server_short}]` : name
}

async function onSetLiveCaptureLock(sessionID: string) {
  try {
    await api.setLiveCaptureLock(sessionID)
    if (sessionID) {
      const found = lockableSessions.value.find((s) => s.id === sessionID)
      notify(`已锁定直播画面：${found ? sessionDisplayLabel(found) : '指定账号'}`)
    } else {
      notify('已切回「跟随当前账号」直播视角')
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

watch(activeTab, (tab) => {
  edition.trackPV(`settings_${tab}`)
  syncPerfPolling()
})

watch(
  () => prefs.value?.perf_telemetry_enabled,
  () => {
    syncPerfPolling()
  }
)

// SettingsWindow stays immune to arbitrary user layout CSS; it only follows light/dark polarity.
watch(
  () => state.value,
  (next) => {
    void syncAppTheme(next, { allowCustomCSS: false, allowWallpaper: false })
  },
  { immediate: true }
)

async function patchPref(patch: Parameters<typeof api.updatePreferences>[0], okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) notify(okMsg)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function setFontEnhance(enabled: boolean) {
  if (prefs.value?.font_enhance === enabled) return
  try {
    await api.updatePreferences({ font_enhance: enabled })
    if ((state.value?.sessions.length || 0) > 0) {
      fontChangedWhileOnline.value = true
    }
    notify(
      enabled
        ? isMacOS
          ? '已切换为苹方高清字体（新开或重启生效）'
          : '已切换为优化字体（新开或重启生效）'
        : isMacOS
          ? '已切换为原生默认字体（新开或重启生效）'
          : '已切换为原生宋体（新开或重启生效）'
    )
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onRestartActiveSession() {
  if (!activeSessionId.value) return
  try {
    await api.restartSession(activeSessionId.value)
    fontChangedWhileOnline.value = false
    runtimeChangedWhileOnline.value = false
    notify('正在重启当前活跃账号...')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onApplyPreset(preset: string) {
  try {
    await api.applyWindowPreset(preset)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onTestTurnSound() {
  try {
    const res = await api.testTurnSound()
    const vol = typeof res.volume === 'number' ? res.volume : 50
    const volLabel = res.volume_source === 'game' ? `游戏内音效音量 ${vol}%` : `默认音量 ${vol}%`
    if (vol <= 0) {
      notify('当前游戏内音效音量为 0%，请在游戏设置中调高音效音量', true)
    } else if (res.source === 'fallback') {
      notify(`原版音效缓存中，已按${volLabel}播放内置提示音`)
    } else {
      notify(`已按${volLabel}试听原版提示音`)
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

function onOpacityCommit() {
  patchPref({ guides_opacity: Number(localOpacity.value) })
}

// --- Interactive Hotkey Capture ---
function extractKeyToken(ev: KeyboardEvent): string {
  if (/^F([1-9]|1[0-2])$/i.test(ev.key)) return ev.key.toUpperCase()
  if (/^[a-zA-Z0-9]$/.test(ev.key)) return ev.key.toUpperCase()
  if (ev.code.startsWith('Key') && ev.code.length === 4) return ev.code.slice(3).toUpperCase()
  if (ev.code.startsWith('Digit') && ev.code.length === 6) return ev.code.slice(5)
  switch (ev.key) {
    case 'Tab':
      return 'Tab'
    case 'PageUp':
      return 'PageUp'
    case 'PageDown':
      return 'PageDown'
    case 'ArrowLeft':
      return 'Left'
    case 'ArrowRight':
      return 'Right'
    case 'ArrowUp':
      return 'Up'
    case 'ArrowDown':
      return 'Down'
    case '[':
    case '{':
      return '['
    case ']':
    case '}':
      return ']'
    case '-':
    case '_':
      return '-'
    case '=':
    case '+':
      return '='
    case '`':
    case '~':
      return '`'
    default:
      return ''
  }
}

function onGlobalKeyDown(ev: KeyboardEvent) {
  if (!recordingTarget.value) {
    if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'k') {
      ev.preventDefault()
      searchInputRef.value?.focus()
      searchInputRef.value?.select()
    }
    return
  }
  ev.preventDefault()
  ev.stopPropagation()

  if (ev.key === 'Escape') {
    recordingTarget.value = null
    return
  }
  if (['Control', 'Alt', 'Shift', 'Meta'].includes(ev.key)) {
    return
  }

  const keyToken = extractKeyToken(ev)
  if (!keyToken) {
    notify('支持 A-Z、0-9、F1-F12、方向键、PageUp/Down、[ ] 等按键组合', true)
    return
  }

  const parts: string[] = []
  if (ev.ctrlKey) parts.push('Ctrl')
  if (ev.altKey) parts.push('Alt')
  if (ev.shiftKey) parts.push('Shift')
  parts.push(keyToken)
  const combo = parts.join('+')

  const target = recordingTarget.value
  recordingTarget.value = null

  if (target === 'speed') {
    patchPref({ hotkey_toggle_speed: combo }, `已设置变速开关快捷键：${combo}`)
  } else if (target === 'guides') {
    patchPref({ hotkey_toggle_guides: combo }, `已设置辅助线开关快捷键：${combo}`)
  } else if (target === 'power_table') {
    patchPref({ hotkey_toggle_power_table: combo }, `已设置力度表开关快捷键：${combo}`)
  } else if (target === 'prev_session') {
    patchPref({ hotkey_prev_session: combo }, `已设置上一个账号快捷键：${combo}`)
  } else if (target === 'next_session') {
    patchPref({ hotkey_next_session: combo }, `已设置下一个账号快捷键：${combo}`)
  }
}

function toggleSettingPowerMethod(id: string) {
  const cur = new Set(prefs.value?.power_table_methods ?? DEFAULT_POWER_METHODS)
  if (cur.has(id)) {
    cur.delete(id)
  } else {
    cur.add(id)
  }
  const ordered = POWER_METHODS.filter((m) => cur.has(m.id)).map((m) => m.id)
  patchPref({ power_table_methods: ordered })
}

// --- Runtime & Maintenance ---
async function onClearCache() {
  try {
    const res = await api.clearCache()
    notify(`已清理游戏资源缓存（${res.removed} 项，音量设置已保留）`)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onPickOCXDialog() {
  busyOCX.value = true
  try {
    const res = await api.pickOCX()
    if (!res.cancelled) {
      if ((state.value?.sessions.length || 0) > 0) {
        runtimeChangedWhileOnline.value = true
      }
      notify('Flash 控件已导入并切换就绪')
    }
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyOCX.value = false
  }
}

async function onManualImportOCX() {
  if (!manualOCXPath.value.trim()) return
  busyOCX.value = true
  try {
    await api.importOCX(manualOCXPath.value.trim())
    manualOCXPath.value = ''
    showManualOCX.value = false
    if ((state.value?.sessions.length || 0) > 0) {
      runtimeChangedWhileOnline.value = true
    }
    notify('Flash 控件已导入并切换就绪')
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyOCX.value = false
  }
}

async function onSelectFlashOCX(val: string) {
  busyOCX.value = true
  try {
    await api.updatePreferences({ flash_ocx_path: val || 'auto' })
    if ((state.value?.sessions.length || 0) > 0) {
      runtimeChangedWhileOnline.value = true
    }
    notify(val ? '已切换 Flash 运行时（新开或重启生效）' : '已切换为自动选择运行时')
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyOCX.value = false
  }
}

async function onRefreshRuntime() {
  busyRefreshRuntime.value = true
  try {
    const rt = await api.refreshRuntime()
    if (rt.ocx_ready) {
      notify(`已检测到 ${rt.candidates?.length || 1} 个可用 Flash 运行时`)
    } else {
      notify('暂未检测到可用的 64 位 Flash 运行时', true)
    }
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyRefreshRuntime.value = false
  }
}

const ocxSourceBadge = computed(() => {
  const rt = state.value?.runtime
  if (!rt?.ocx_ready) {
    return edition.isRuntimeSyncing(state.value) ? '正在同步 19.0.0.162...' : '未就绪'
  }
  const verSuffix = rt.ocx_version ? ` · ${rt.ocx_version}` : ''
  switch (rt.ocx_source) {
    case 'builtin':
      return `已就绪 · 内置纯净版${verSuffix}`
    case 'system':
      return `已就绪 · 系统级 Flash${verSuffix}`
    default:
      return `已就绪 · 本地导入版${verSuffix}`
  }
})

const runtimeNotice = computed(() => edition.getRuntimeNotice(state.value))

function onRuntimeSwitched() {
  if ((state.value?.sessions.length || 0) > 0) {
    runtimeChangedWhileOnline.value = true
  }
}

async function onOpenDataDir() {
  try {
    await api.openDataDir()
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function copyTextWithFallback(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    try {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.setAttribute('readonly', '')
      ta.style.position = 'fixed'
      ta.style.left = '-9999px'
      document.body.appendChild(ta)
      ta.select()
      const ok = document.execCommand('copy')
      document.body.removeChild(ta)
      return ok
    } catch {
      return false
    }
  }
}

async function onCopyDiagnostics() {
  busyDiag.value = true
  try {
    const res = await api.getDiagnostics()
    diagText.value = res.text || ''
    if (!diagText.value) {
      notify('未获取到诊断信息', true)
      return
    }
    const ok = await copyTextWithFallback(diagText.value)
    if (ok) {
      copiedDiag.value = true
      window.clearTimeout(copiedDiagTimer)
      copiedDiagTimer = window.setTimeout(() => {
        copiedDiag.value = false
      }, 2500)
      notify('环境与诊断信息已复制，可直接粘贴发送')
    } else {
      showDiagPreview.value = true
      notify('自动写入剪贴板受限，请在下方展开框中全选复制', true)
    }
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyDiag.value = false
  }
}

async function onToggleDiagPreview() {
  if (showDiagPreview.value) {
    showDiagPreview.value = false
    return
  }
  busyDiag.value = true
  try {
    const res = await api.getDiagnostics()
    diagText.value = res.text || ''
    showDiagPreview.value = true
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyDiag.value = false
  }
}

async function refreshPerfOverview() {
  if (!prefs.value?.perf_telemetry_enabled) {
    perfOverview.value = null
    return
  }
  try {
    perfOverview.value = await api.getPerfOverview()
  } catch {
    // Ignore transient polling errors while switching tabs or restarting sessions
  }
}

function stopPerfPolling() {
  if (perfPollTimer !== undefined) {
    window.clearInterval(perfPollTimer)
    perfPollTimer = undefined
  }
}

function syncPerfPolling() {
  const shouldPoll = Boolean(prefs.value?.perf_telemetry_enabled) && activeTab.value === 'runtime' && !document.hidden
  if (!shouldPoll) {
    stopPerfPolling()
    if (!prefs.value?.perf_telemetry_enabled) {
      perfOverview.value = null
    }
    return
  }
  void refreshPerfOverview()
  if (perfPollTimer === undefined) {
    perfPollTimer = window.setInterval(() => {
      if (document.hidden || activeTab.value !== 'runtime' || !prefs.value?.perf_telemetry_enabled) {
        stopPerfPolling()
        return
      }
      void refreshPerfOverview()
    }, 3000)
  }
}

async function onResetPerfTelemetry() {
  if (busyResetPerf.value) return
  busyResetPerf.value = true
  try {
    perfOverview.value = await api.resetPerfTelemetry()
    notify('已清空本次采样统计、卡顿明细与慢请求记录')
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyResetPerf.value = false
  }
}

function formatPerfTime(tsMs?: number) {
  if (!tsMs) return '--:--:--'
  const d = new Date(tsMs)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

async function onExportErrorLog() {
  if (busyExportLog.value) return
  busyExportLog.value = true
  try {
    const res = await api.exportErrorLog()
    if (res.cancelled) return
    const fileName = (res.path || '').split(/[\\/]/).pop() || '错误日志.txt'
    notify(`错误日志已导出：${fileName}`)
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    busyExportLog.value = false
  }
}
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
                class="px-1 py-0.2 rounded text-[9.5px] font-medium bg-rose-500/15 text-rose-500 border border-rose-500/30 shrink-0"
              >
                {{ item.badge }}
              </span>
            </button>
          </div>
        </nav>
      </div>

      <div class="px-2 pt-2 border-t border-[var(--ddt-border)] text-[11px] text-[var(--ddt-text-muted)] shrink-0">
        {{ edition.appName }} 设置中心
      </div>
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
                      ? '未找到匹配的设置项，试试搜索：直播、海克斯、上帝视角、防降帧、字体、辅助线、力度、快捷键、日志'
                      : '未找到匹配的设置项，试试搜索：直播、防降帧、字体、辅助线、力度、快捷键、日志'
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

      <!-- ==================== 1. 画面与多开 ==================== -->
      <div v-else-if="activeTab === 'general'" class="max-w-[520px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">画面与多开</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">调整游戏渲染画质、字体清晰度、后台性能、声音与多开出手提醒</p>
        </div>

        <!-- Flash Quality -->
        <section id="sec-flash-quality" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
          <div class="flex items-center justify-between">
            <span class="font-medium text-[var(--ddt-text-primary)]">Flash 矢量画质</span>
            <span class="text-[11px] text-[var(--ddt-accent)]">实时热切生效</span>
          </div>
          <div class="grid grid-cols-4 gap-1.5">
            <button
              v-for="q in FLASH_QUALITIES"
              :key="q.key"
              type="button"
              class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
              :class="
                activeFlashQuality === q.key
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              :title="q.desc"
              @click="patchPref({ flash_quality: q.key })"
            >
              <span class="inline-flex items-center justify-center gap-1">
                <span>{{ q.label }}</span>
                <span
                  v-if="q.key === 'high'"
                  class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  推荐
                </span>
              </span>
            </button>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
            {{ activeFlashQualityDesc }}
          </p>
          <p class="text-[11px] text-[var(--ddt-text-muted)]">
            <template v-if="prefs?.background_capture">
              当前已开启「后台画面保活」，后台账号将保持当前画质并持续渲染。
            </template>
            <template v-else>
              切换账号时保留所选画质。
            </template>
          </p>
        </section>

        <!-- Login Loading Acceleration Mode -->
        <section id="sec-loading-accel" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
          <div class="flex items-center justify-between">
            <span class="font-medium text-[var(--ddt-text-primary)]">登录加载加速</span>
            <span class="text-[11px] text-[var(--ddt-text-muted)]">
              <template v-if="runningModeLabel">当前账号使用{{ runningModeLabel }}档 · </template>下次登录或刷新生效
            </span>
          </div>
          <div class="grid grid-cols-3 gap-1.5">
            <button
              v-for="m in LOADING_ACCEL_MODES"
              :key="m.key"
              type="button"
              class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
              :class="
                activeLoadingAccelMode === m.key
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              :title="m.desc"
              :aria-pressed="activeLoadingAccelMode === m.key"
              @click="patchPref({ loading_accel_mode: m.key }, `已选择「${m.label}」，下次登录或刷新时生效`)"
            >
              <div class="text-[12px] flex items-center justify-center gap-1">
                <span>{{ m.label }}</span>
                <span
                  v-if="m.key === 'fast'"
                  class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  推荐
                </span>
                <span
                  v-else-if="m.key === 'turbo'"
                  class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-amber-500/15 text-amber-600 dark:text-amber-400"
                >
                  实验
                </span>
              </div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal mt-0.5">{{ m.sub }}</div>
            </button>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
            {{ activeLoadingAccelDesc }}
          </p>
          <p
            v-if="runningModeLabel && activeSession?.loading_accel_mode !== activeLoadingAccelMode"
            class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed"
          >
            当前游戏不受影响。刷新此账号将重新登录并应用新档位。
          </p>
        </section>

        <!-- Background Sync Mode -->
        <section id="sec-bg-sync" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
          <div class="flex items-center justify-between">
            <span class="font-medium text-[var(--ddt-text-primary)]">后台同步（防后台降帧）</span>
            <span class="text-[11px] text-[var(--ddt-accent)]">
              {{ prefs?.background_capture ? '已由后台画面保活接管' : '实时热切生效' }}
            </span>
          </div>
          <div class="grid grid-cols-3 gap-1.5" :class="prefs?.background_capture ? 'opacity-65' : ''">
            <button
              v-for="m in BG_SYNC_MODES"
              :key="m.key"
              type="button"
              class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
              :class="
                activeBgSyncMode === m.key
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              :title="m.desc"
              :aria-pressed="activeBgSyncMode === m.key"
              @click="patchPref({ background_sync_mode: m.key })"
            >
              <div class="text-[12px] flex items-center justify-center gap-1">
                <span>{{ m.label }}</span>
                <span
                  v-if="m.key === 'smart'"
                  class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  推荐
                </span>
              </div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal mt-0.5">{{ m.sub }}</div>
            </button>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
            {{ activeBgSyncDesc }}
          </p>
          <label
            v-if="!isMacOS && activeBgSyncMode === 'off' && !prefs?.background_capture"
            class="flex items-center justify-between gap-3 cursor-pointer pt-1"
          >
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">加速时同步房间和战斗</div>
              <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                加速时保持后台战斗进度，可能增加 CPU 占用。恢复原速或离房后可继续降帧。
              </p>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
              aria-label="加速时同步房间和战斗"
              :checked="prefs?.speed_battle_sync ?? true"
              @change="patchPref({ speed_battle_sync: ($event.target as HTMLInputElement).checked })"
            />
          </label>
        </section>

        <!-- Background Capture / Keep-Alive (Live Hot-Switch, Windows only) -->
        <section v-if="!isMacOS" id="sec-bg-capture" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
          <label
            class="flex items-center justify-between gap-3 cursor-pointer"
            title="开启后后台与最小化账号会持续渲染画面，将增加 CPU/GPU 性能损耗与功耗，如无必要请勿开启。"
          >
            <div>
              <div class="flex items-center gap-1.5">
                <span class="font-medium text-[var(--ddt-text-primary)]">后台画面保活</span>
                <span
                  v-if="prefs?.background_capture"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  已开启
                </span>
                <span v-else class="text-[11px] text-[var(--ddt-accent)] font-normal">实时热切</span>
              </div>
              <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
                开启后会增加性能损耗与功耗，如无必要请勿开启
              </p>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
              :checked="prefs?.background_capture ?? false"
              @change="
                patchPref(
                  { background_capture: ($event.target as HTMLInputElement).checked },
                  ($event.target as HTMLInputElement).checked ? '已开启后台画面保活' : '已关闭后台画面保活'
                )
              "
            />
          </label>
        </section>

        <!-- Font Enhance -->
        <section id="sec-font-enhance" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
          <div class="font-medium text-[var(--ddt-text-primary)]">游戏字体渲染</div>
          <div class="grid grid-cols-2 gap-2">
            <button
              type="button"
              class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
              :class="
                (prefs?.font_enhance ?? true)
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              @click="setFontEnhance(true)"
            >
              <div class="font-medium flex items-center justify-between">
                <span>优化字体（推荐）</span>
                <Icon v-if="prefs?.font_enhance ?? true" name="check" :size="13" class="text-[var(--ddt-accent)]" />
              </div>
              <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
                {{ isMacOS ? '苹方-简 (PingFang SC) 平滑抗锯齿，Retina 文字清晰' : '内置高清字体，优化数字间距和多行排版' }}
              </div>
            </button>

            <button
              type="button"
              class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
              :class="
                !(prefs?.font_enhance ?? true)
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              @click="setFontEnhance(false)"
            >
              <div class="font-medium flex items-center justify-between">
                <span>原生字体</span>
                <Icon v-if="!(prefs?.font_enhance ?? true)" name="check" :size="13" class="text-[var(--ddt-accent)]" />
              </div>
              <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
                {{ isMacOS ? '保持 Flash 默认原始字体渲染' : '保持原始点阵宋体，兼容图色脚本' }}
              </div>
            </button>
          </div>
          <div class="flex items-center justify-between gap-2">
            <span class="text-[11px] text-[var(--ddt-text-muted)]">切换字体后对新登录或重启后的账号生效。</span>
            <button
              v-if="fontChangedWhileOnline && activeSessionId"
              type="button"
              class="px-2.5 py-1 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0 cursor-pointer"
              @click="onRestartActiveSession"
            >
              立即重启当前账号
            </button>
          </div>
        </section>

        <!-- Window Preset & Audio Follow -->
        <section id="sec-window-preset" class="space-y-3">
          <div class="flex items-center justify-between">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">窗口尺寸快捷预设</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">支持自由拖拽外框缩放；点击预设可一键吸附消除留白</div>
            </div>
            <span v-if="prefs?.window_preset === 'custom'" class="px-1.5 py-0.5 bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] text-[11px] rounded-[var(--ddt-radius-sm)]">
              当前：自由缩放
            </span>
          </div>
          <div class="grid grid-cols-4 gap-1.5">
            <button
              v-for="wp in WINDOW_PRESETS"
              :key="wp.key"
              type="button"
              class="py-1.5 px-1.5 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
              :class="
                prefs?.window_preset === wp.key
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              @click="onApplyPreset(wp.key)"
            >
              <div class="text-[12px]">{{ wp.label }}</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">{{ wp.sub }}</div>
            </button>
          </div>

          <div id="sec-close-action" class="pt-3 border-t border-[var(--ddt-border)] space-y-2">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">{{ isMacOS ? '点击左上角关闭按钮时' : '点击右上角关闭按钮时' }}</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">
                {{ isMacOS ? '防止误触关闭游戏，可设为每次询问或隐藏到后台（程序坞/菜单栏恢复）' : prefs?.home_layout === 'launchpad' ? '网格模式下，有账号运行时关闭管理器只会隐藏到托盘。以下选项在没有账号运行时生效。' : '防止误触关闭游戏，可设为每次询问或直接最小化到右下角系统托盘' }}
              </div>
            </div>
            <div class="grid grid-cols-3 gap-1.5">
              <button
                v-for="opt in [
                  { key: 'ask', label: '每次询问', sub: '弹窗确认并可勾选不再询问' },
                  { key: 'tray', label: isMacOS ? '隐藏到后台' : '最小化到托盘', sub: '隐藏窗口，账号后台保持在线' },
                  { key: 'exit', label: '直接退出程序', sub: '关闭全部账号并退出' },
                ]"
                :key="opt.key"
                type="button"
                class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
                :class="
                  (prefs?.close_action ?? 'ask') === opt.key
                    ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                    : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                "
                @click="patchPref({ close_action: opt.key as 'ask' | 'tray' | 'exit' }, `关闭行为已设为「${opt.label}」`)"
              >
                <div class="text-[12px]">{{ opt.label }}</div>
                <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">{{ opt.sub }}</div>
              </button>
            </div>
          </div>

          <div id="sec-audio-control" class="pt-3 border-t border-[var(--ddt-border)] space-y-3">
            <label class="flex items-center justify-between cursor-pointer">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
                  <span>全局静音</span>
                  <span
                    v-if="prefs?.global_mute"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] border border-[var(--ddt-danger-border)]"
                  >
                    已生效
                  </span>
                </div>
                <div class="text-[11px] text-[var(--ddt-text-muted)]">
                  最高优先级：静音全部前台与后台游戏画面并暂停出手提示音，解除后自动恢复原声音状态
                </div>
              </div>
              <input
                type="checkbox"
                class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
                :checked="prefs?.global_mute ?? false"
                @change="patchPref({ global_mute: ($event.target as HTMLInputElement).checked })"
              />
            </label>

            <label class="flex items-center justify-between cursor-pointer" :class="prefs?.global_mute ? 'opacity-65' : ''">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
                  <span>声音自动跟随当前账号</span>
                  <span
                    v-if="prefs?.global_mute"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] border border-[var(--ddt-border)]"
                  >
                    被全局静音覆盖
                  </span>
                </div>
                <div class="text-[11px] text-[var(--ddt-text-muted)]">开启后仅前台活跃账号发声，后台多开账号自动静音</div>
              </div>
              <input
                type="checkbox"
                class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
                :checked="prefs?.audio_follow ?? true"
                @change="patchPref({ audio_follow: ($event.target as HTMLInputElement).checked })"
              />
            </label>
          </div>
        </section>

        <!-- Multi-Account Battle Turn Alert -->
        <section id="sec-turn-alert" class="space-y-3 pt-4 border-t border-[var(--ddt-border)]">
          <div class="font-medium text-[var(--ddt-text-primary)]">多开战斗出手提醒</div>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">后台账号轮到出手时高亮脉冲与倒计时</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">侧栏（展开或收起状态）均会同步橙色提示并实时倒数，开炮或跳过后立即消退</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.turn_alert_enabled ?? true"
              @change="patchPref({ turn_alert_enabled: ($event.target as HTMLInputElement).checked })"
            />
          </label>

          <div class="flex items-center justify-between gap-3">
            <label
              class="flex-1 flex items-center justify-between cursor-pointer"
              :class="(prefs?.turn_alert_enabled ?? true) ? '' : 'opacity-50 pointer-events-none'"
            >
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
                  <span>后台轮到出手时播放游戏原版提示音</span>
                  <span
                    v-if="prefs?.global_mute"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] border border-[var(--ddt-danger-border)]"
                  >
                    全局静音已暂停
                  </span>
                  <span
                    v-else-if="!(prefs?.audio_follow ?? true)"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border border-[var(--ddt-warn-border)]"
                  >
                    需开启声音跟随
                  </span>
                </div>
                <div
                  class="text-[11px]"
                  :class="
                    prefs?.global_mute
                      ? 'text-[var(--ddt-danger-text)]'
                      : !(prefs?.audio_follow ?? true)
                        ? 'text-[var(--ddt-warn-text)]'
                        : 'text-[var(--ddt-text-muted)]'
                  "
                >
                  {{
                    prefs?.global_mute
                      ? '当前全局静音已开启，游戏声音与出手提示音均已暂停'
                      : !(prefs?.audio_follow ?? true)
                        ? '当前为独立静音模式，后台账号由游戏自身发声；仅在开启「声音跟随」静音后台时生效，避免声音重复'
                        : '仅在「声音跟随」静音后台游戏时触发，自动复用经典服原版出手音效并同步游戏内音效音量'
                  }}
                </div>
              </div>
              <input
                type="checkbox"
                class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
                :checked="prefs?.turn_alert_sound ?? true"
                @change="patchPref({ turn_alert_sound: ($event.target as HTMLInputElement).checked })"
              />
            </label>
            <button
              type="button"
              class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] text-[11px] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
              title="试听经典服原版轮到出手提示音"
              @click="onTestTurnSound"
            >
              试听
            </button>
          </div>
        </section>

        <!-- Multi-Account Chat Red-Dot & Floating Bubble Alert -->
        <section v-if="showChatAlerts" id="sec-chat-alert" class="space-y-3 pt-4 border-t border-[var(--ddt-border)]">
          <div class="flex items-center justify-between gap-2">
            <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
              <span>{{ isMacOS ? '多开聊天与私聊气泡提示' : '后台账号聊天提醒' }}</span>
              <span
                v-if="prefs?.chat_alert_custom_css"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border border-[var(--ddt-accent-border)]"
              >
                已启用自定义皮肤
              </span>
            </div>
            <button
              v-if="!isMacOS && (prefs?.chat_alert_enabled ?? true)"
              type="button"
              class="h-[24px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] text-[11px] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
              title="在侧栏旁弹出一条模拟私聊气泡，便于实时调参预览"
              @click="onTestChatBubble"
            >
              测试气泡
            </button>
          </div>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">后台账号收到私聊 / 好友消息时显示红点与弹出气泡</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">
                {{ isMacOS ? '气泡锚定在已登录账号行或折叠矩形框旁，收起后保留红点且悬停可回看（默认开启，可随时关闭）' : '仅提醒主窗口中未展示的账号。悬停红点可回看消息，独立窗口不提醒。' }}
              </div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.chat_alert_enabled ?? true"
              @change="patchPref({ chat_alert_enabled: ($event.target as HTMLInputElement).checked })"
            />
          </label>

          <button
            v-if="!isMacOS && (prefs?.chat_alert_enabled ?? true)"
            type="button"
            class="flex items-center gap-1.5 text-[11.5px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
            :aria-expanded="chatDetailsOpen"
            @click="chatDetailsOpen = !chatDetailsOpen"
          >
            <Icon :name="chatDetailsOpen ? 'chev-down' : 'chev-right'" :size="12" />
            气泡外观与行为设置
          </button>
          <div v-if="!isMacOS && chatDetailsOpen && (prefs?.chat_alert_enabled ?? true)" class="space-y-3">
            <!-- Direction (A+D adaptive) -->
            <div class="space-y-1.5">
              <div class="text-[11px] text-[var(--ddt-text-secondary)] font-medium">气泡弹出方向</div>
              <div class="grid grid-cols-3 gap-1.5">
                <button
                  v-for="d in CHAT_ALERT_DIRECTIONS"
                  :key="d.key"
                  type="button"
                  class="px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-left cursor-pointer transition"
                  :class="
                    (prefs?.chat_alert_direction || 'auto') === d.key
                      ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="patchPref({ chat_alert_direction: d.key })"
                >
                  <div class="text-[11.5px] font-medium leading-tight">{{ d.label }}</div>
                  <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5 leading-tight">{{ d.sub }}</div>
                </button>
              </div>
            </div>

            <!-- Built-in Native Styles -->
            <div class="space-y-1.5">
              <div class="text-[11px] text-[var(--ddt-text-secondary)] font-medium">默认气泡风格</div>
              <div class="grid grid-cols-2 sm:grid-cols-4 gap-1.5">
                <button
                  v-for="st in CHAT_ALERT_STYLES"
                  :key="st.key"
                  type="button"
                  class="px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-left cursor-pointer transition"
                  :class="
                    (prefs?.chat_alert_style || 'native') === st.key
                      ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="patchPref({ chat_alert_style: st.key })"
                >
                  <div class="text-[11.5px] font-medium leading-tight">{{ st.label }}</div>
                  <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5 leading-tight">{{ st.sub }}</div>
                </button>
              </div>
            </div>

            <!-- Bubble Width Size -->
            <div class="space-y-1.5">
              <div class="flex items-center justify-between gap-2">
                <span class="text-[11px] text-[var(--ddt-text-secondary)] font-medium">气泡宽度尺寸</span>
                <div class="flex items-center gap-1">
                  <button
                    v-for="wp in CHAT_WIDTH_PRESETS"
                    :key="wp.px"
                    type="button"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[10px] cursor-pointer transition"
                    :class="
                      localChatWidth === wp.px
                        ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                        : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                    "
                    @click="localChatWidth = wp.px; patchPref({ chat_alert_width: wp.px })"
                  >
                    {{ wp.label }}
                  </button>
                  <span class="text-[11px] font-mono text-[var(--ddt-text-primary)] ml-1 w-[40px] text-right">{{ localChatWidth }}px</span>
                </div>
              </div>
              <input
                type="range"
                min="180"
                max="360"
                step="4"
                class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                :value="localChatWidth"
                @input="localChatWidth = Number(($event.target as HTMLInputElement).value)"
                @change="patchPref({ chat_alert_width: localChatWidth })"
              />
            </div>

            <!-- Opacity / Blur / Contrast Sliders -->
            <div class="grid grid-cols-1 sm:grid-cols-3 gap-2.5 p-2.5 rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]">
              <div class="space-y-1">
                <div class="flex justify-between text-[11px]">
                  <span class="text-[var(--ddt-text-secondary)]">不透明度</span>
                  <span class="font-mono text-[var(--ddt-text-primary)]">{{ localChatOpacity }}%</span>
                </div>
                <input
                  type="range"
                  min="45"
                  max="100"
                  step="1"
                  class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                  :value="localChatOpacity"
                  @input="localChatOpacity = Number(($event.target as HTMLInputElement).value)"
                  @change="patchPref({ chat_alert_opacity: localChatOpacity })"
                />
              </div>

              <div class="space-y-1">
                <div class="flex justify-between text-[11px]">
                  <span class="text-[var(--ddt-text-secondary)]">毛玻璃</span>
                  <span class="font-mono text-[var(--ddt-text-primary)]">{{ localChatBlur }}px</span>
                </div>
                <input
                  type="range"
                  min="0"
                  max="18"
                  step="1"
                  class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                  :value="localChatBlur"
                  @input="localChatBlur = Number(($event.target as HTMLInputElement).value)"
                  @change="patchPref({ chat_alert_blur: localChatBlur })"
                />
              </div>

              <div class="space-y-1">
                <div class="flex justify-between text-[11px]">
                  <span class="text-[var(--ddt-text-secondary)]">对比度</span>
                  <span class="font-mono text-[var(--ddt-text-primary)]">{{ localChatContrast }}%</span>
                </div>
                <input
                  type="range"
                  min="90"
                  max="130"
                  step="2"
                  class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                  :value="localChatContrast"
                  @input="localChatContrast = Number(($event.target as HTMLInputElement).value)"
                  @change="patchPref({ chat_alert_contrast: localChatContrast })"
                />
              </div>
            </div>

            <!-- Duration & Click Behavior -->
            <div class="flex flex-wrap items-center justify-between gap-2.5">
              <div class="flex items-center gap-1.5">
                <span class="text-[11px] text-[var(--ddt-text-secondary)]">自动收为红点</span>
                <div class="flex items-center gap-1">
                  <button
                    v-for="opt in CHAT_DURATION_OPTIONS"
                    :key="opt.sec"
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                    :class="
                      (prefs?.chat_alert_duration_sec ?? 7) === opt.sec
                        ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                        : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                    "
                    @click="patchPref({ chat_alert_duration_sec: opt.sec })"
                  >
                    {{ opt.label }}
                  </button>
                </div>
              </div>

              <div class="flex items-center gap-1.5">
                <span class="text-[11px] text-[var(--ddt-text-secondary)]">点击气泡</span>
                <div class="flex items-center gap-1">
                  <button
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                    :class="
                      (prefs?.chat_alert_click_mode || 'switch') === 'switch'
                        ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                        : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                    "
                    @click="patchPref({ chat_alert_click_mode: 'switch' as ChatAlertClickMode })"
                  >
                    秒切该号
                  </button>
                  <button
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                    :class="
                      (prefs?.chat_alert_click_mode || 'switch') === 'passthrough'
                        ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                        : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                    "
                    @click="patchPref({ chat_alert_click_mode: 'passthrough' as ChatAlertClickMode })"
                  >
                    穿透防误触
                  </button>
                </div>
              </div>
            </div>

            <!-- Extra Monitored Channels -->
            <div class="flex flex-wrap items-center gap-4 text-[11px] text-[var(--ddt-text-secondary)]">
              <span class="text-[var(--ddt-text-muted)]">附加监听频道（私聊与好友默认开启）：</span>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input
                  type="checkbox"
                  class="accent-[var(--ddt-accent)] cursor-pointer"
                  :checked="Boolean(prefs?.chat_alert_include_room)"
                  @change="patchPref({ chat_alert_include_room: ($event.target as HTMLInputElement).checked })"
                />
                <span>房间 / 队伍</span>
              </label>
              <label class="flex items-center gap-1.5 cursor-pointer">
                <input
                  type="checkbox"
                  class="accent-[var(--ddt-accent)] cursor-pointer"
                  :checked="Boolean(prefs?.chat_alert_include_guild)"
                  @change="patchPref({ chat_alert_include_guild: ($event.target as HTMLInputElement).checked })"
                />
                <span>公会频道</span>
              </label>
            </div>

            <!-- AI Custom Bubble Skin Studio (Reuses DDT Hub AI Theme Generator) -->
            <div class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] overflow-hidden">
              <button
                type="button"
                class="w-full px-3 py-2 flex items-center justify-between text-left hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
                @click="showChatSkinStudio = !showChatSkinStudio"
              >
                <div class="flex items-center gap-1.5">
                  <Icon :name="showChatSkinStudio ? 'chev-down' : 'chev-right'" :size="12" />
                  <span class="font-medium text-[var(--ddt-text-primary)]">自定义气泡皮肤（AI 生成器）</span>
                </div>
                <span class="text-[10.5px] text-[var(--ddt-text-muted)]">
                  {{ prefs?.chat_alert_custom_css ? '已自定义 CSS' : '复用换肤 CSS 引擎' }}
                </span>
              </button>

              <div v-if="showChatSkinStudio" class="px-3 pb-3 pt-1.5 border-t border-[var(--ddt-border)] space-y-2.5">
                <div class="space-y-1.5">
                  <div class="text-[11px] text-[var(--ddt-text-muted)]">选择想要的气泡风格标签，一键复制指令发给 AI 生成 CSS：</div>
                  <div class="flex flex-wrap gap-1.5">
                    <button
                      v-for="tag in STYLE_TAG_OPTIONS"
                      :key="tag.id"
                      type="button"
                      class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                      :class="
                        chatSkinTags.includes(tag.id)
                          ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                          : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                      "
                      @click="toggleChatSkinTag(tag.id)"
                    >
                      {{ tag.label }}
                    </button>
                  </div>
                  <div class="flex items-center gap-1.5">
                    <input
                      v-model="chatSkinPromptNote"
                      type="text"
                      placeholder="可选补充要求，如：黑金细边、角落微星装饰、字体稍紧凑"
                      class="flex-1 h-[26px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] text-[11px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                    />
                    <button
                      type="button"
                      class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium shrink-0 cursor-pointer transition"
                      @click="onCopyChatBubblePrompt"
                    >
                      {{ copiedChatPrompt ? '已复制指令' : '复制 AI 指令' }}
                    </button>
                  </div>
                </div>

                <div class="space-y-1.5">
                  <textarea
                    v-model="chatSkinCSSDraft"
                    rows="5"
                    spellcheck="false"
                    placeholder="将 AI 返回的 ```css ... ``` 代码直接粘贴到这里（会自动提取并安全校验）"
                    class="w-full p-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] font-mono text-[11px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                  />
                  <div class="flex items-center justify-between gap-2">
                    <button
                      type="button"
                      class="text-[11px] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] underline cursor-pointer"
                      :disabled="busyChatSkin"
                      @click="onResetChatBubbleCSS"
                    >
                      恢复默认样式
                    </button>
                    <button
                      type="button"
                      class="h-[26px] px-3 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium cursor-pointer transition disabled:opacity-50"
                      :disabled="busyChatSkin"
                      @click="onApplyChatBubbleCSS"
                    >
                      应用气泡皮肤
                    </button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </section>

        <component
          :is="edition.GeneralSettingsExtra"
          v-if="edition.GeneralSettingsExtra"
          :state="state"
          @notify="notify"
        />
      </div>

      <!-- ==================== 2. 直播与玩法 / 直播与录屏 ==================== -->
      <div v-else-if="activeTab === 'streaming'" class="max-w-[560px] space-y-4">
        <div class="flex items-start justify-between gap-3 flex-wrap">
          <div>
            <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">
              {{ STREAMER_ENABLED ? '直播与玩法' : '直播与录屏' }}
            </h2>
            <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
              {{
                STREAMER_ENABLED
                  ? '集中管理单机海克斯与 AI 玩法、抖音伴侣 / OBS 直播画布采集及 PVP 赛事战报 HUD'
                  : '在后台维护固定 5:3 纯净「直播画布」窗口，稳定对接抖音直播伴侣与 OBS 采集'
              }}
            </p>
          </div>
        </div>

        <!-- Sub-Tab Bar (Streamer Edition only) -->
        <div
          v-if="STREAMER_ENABLED"
          class="inline-flex p-1 rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] gap-1"
        >
          <button
            type="button"
            class="px-3 py-1 rounded-[var(--ddt-radius-sm)] text-[11.5px] transition cursor-pointer"
            :class="
              streamingSubTab === 'playmod'
                ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-semibold shadow-xs border border-[var(--ddt-border)]'
                : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            @click="streamingSubTab = 'playmod'"
          >
            海克斯与 AI 玩法
          </button>
          <button
            type="button"
            class="px-3 py-1 rounded-[var(--ddt-radius-sm)] text-[11.5px] transition cursor-pointer"
            :class="
              streamingSubTab === 'capture'
                ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-semibold shadow-xs border border-[var(--ddt-border)]'
                : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            @click="streamingSubTab = 'capture'"
          >
            直播画布采集
          </button>
          <button
            type="button"
            class="px-3 py-1 rounded-[var(--ddt-radius-sm)] text-[11.5px] transition cursor-pointer"
            :class="
              streamingSubTab === 'pvp'
                ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-semibold shadow-xs border border-[var(--ddt-border)]'
                : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            @click="streamingSubTab = 'pvp'"
          >
            PVP 战报与画内 HUD
          </button>
        </div>

        <!-- Sub-Tab 1: Hextech & AI Playmod Workshop -->
        <StreamerPlaymodSettingsTab
          v-if="STREAMER_ENABLED && streamingSubTab === 'playmod'"
          :state="state"
          @patch="patchPref"
          @notify="notify"
        />

        <!-- Sub-Tab 2: Douyin Live Companion / OBS Window Capture -->
        <section
          v-else-if="!STREAMER_ENABLED || streamingSubTab === 'capture'"
          id="sec-live-capture"
          class="space-y-3"
        >
          <!-- Dual-Track Live Streaming Guide (Zero-Overhead Region Capture vs Pure-GPU Live Canvas) -->
          <div class="rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] p-3 space-y-2 text-[11px]">
            <div class="flex items-center justify-between gap-2">
              <span class="font-semibold text-[var(--ddt-text-primary)]">两种采集方案说明（按需选择）</span>
              <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 font-medium">
                推荐先用方案 A
              </span>
            </div>
            <div class="grid grid-cols-1 gap-2">
              <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-emerald-500/30 p-2.5 space-y-1">
                <div class="flex items-center gap-1.5 font-medium text-[var(--ddt-text-primary)]">
                  <span class="w-1.5 h-1.5 rounded-full bg-emerald-500 shrink-0" />
                  <span>方案 A · 直接用抖音伴侣 / OBS「区域采集」（零开销模式）</span>
                </div>
                <p class="text-[var(--ddt-text-secondary)] leading-relaxed">
                  <span class="font-medium text-[var(--ddt-text-primary)]">无需开启下方「直播画布」</span>，直接在抖音直播伴侣/OBS 中用显示器/区域采集框选游戏画面即可。<span class="font-medium text-[var(--ddt-text-primary)]">同样自动支持上帝视角 / 第一视角切换与隐藏辅助线（防穿帮）</span>，不启动任何额外采集进程，性能开销为零。
                </p>
              </div>
              <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] p-2.5 space-y-1">
                <div class="flex items-center gap-1.5 font-medium text-[var(--ddt-text-primary)]">
                  <span class="w-1.5 h-1.5 rounded-full bg-sky-500 shrink-0" />
                  <span>方案 B · 开启独立「直播画布」窗口（纯 GPU 零读回 · 按需开启）</span>
                </div>
                <p class="text-[var(--ddt-text-secondary)] leading-relaxed">
                  仅在需要「自由缩放/最大化主窗口而不改变直播画幅」或「锁定单个大号、同时切小号不被观众看到」时开启；采用 WGC + D3D11 显存直出（事件驱动、静止零渲染）。<span class="text-[var(--ddt-text-primary)]">下播后建议在主界面侧栏一键关闭</span>，避免后台空转。
                </p>
              </div>
            </div>
          </div>

          <label
            class="flex items-center justify-between gap-3"
            :class="liveCapture && !liveCapture.supported ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer'"
          >
            <div>
              <div class="flex items-center gap-1.5 flex-wrap">
                <span class="font-medium text-[var(--ddt-text-primary)]">独立「直播画布」采集（抖音伴侣 / OBS）</span>
                <span
                  v-if="liveCapture && !liveCapture.supported"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-muted)]"
                >
                  系统不支持
                </span>
                <span
                  v-else-if="prefs?.live_capture_enabled && liveCapture?.last_error"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]"
                >
                  硬件采集异常
                </span>
                <span
                  v-else-if="prefs?.live_capture_enabled && liveCapture?.running"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                >
                  GPU 显存直出中
                </span>
                <span
                  v-else-if="prefs?.live_capture_enabled"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  画布待命中
                </span>
                <span v-else class="text-[11px] text-[var(--ddt-accent)] font-normal">纯 GPU 零读回 · 固定画幅 · 可锁单号</span>
              </div>
              <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                在后台独立进程维护固定 5:3 纯净窗口「直播画布」（自动藏在主窗口正后方不打扰），缩放主窗口不影响采集大小，支持锁定单账号与独立鼠标层。
              </p>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] shrink-0"
              :class="liveCapture && !liveCapture.supported ? 'cursor-not-allowed' : 'cursor-pointer'"
              :disabled="Boolean(liveCapture && !liveCapture.supported)"
              :checked="prefs?.live_capture_enabled ?? false"
              @change="
                patchPref(
                  { live_capture_enabled: ($event.target as HTMLInputElement).checked },
                  ($event.target as HTMLInputElement).checked ? '已开启直播画布' : '已关闭直播画布'
                )
              "
            />
          </label>

          <p
            v-if="liveCapture && !liveCapture.supported"
            class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-md)] px-2.5 py-1.5 leading-relaxed"
          >
            当前 Windows 版本不支持硬件 Windows Graphics Capture（需 Win10 1903+）。请直接使用上方的「方案 A · 抖音伴侣 / OBS 区域采集」（零开销，同样支持上帝视角/第一视角与隐藏辅助线）。
          </p>

          <div
            v-else-if="prefs?.live_capture_enabled"
            class="p-3 rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] space-y-3"
          >
            <!-- Runtime Status Pill -->
            <div class="flex items-center justify-between gap-2 text-[11px]">
              <div class="flex items-center gap-1.5 min-w-0">
                <span
                  class="w-2 h-2 rounded-full shrink-0"
                  :class="liveCapture?.running ? 'bg-emerald-500' : liveCapture?.canvas_ready ? 'bg-sky-500' : 'bg-amber-500'"
                />
                <span class="truncate text-[var(--ddt-text-primary)]">
                  <template v-if="liveCapture?.running">
                    {{ liveCapture.canvas_title || '直播画布' }}（{{ liveCapture.canvas_width || 1000 }}×{{ liveCapture.canvas_height || 600 }}{{ liveCapture.cursor_active ? ' · 含鼠标' : '' }}）
                  </template>
                  <template v-else-if="liveCapture?.canvas_ready">
                    画布窗口已就绪 · 等待登录游戏账号...
                  </template>
                  <template v-else>正在初始化直播画布窗口...</template>
                </span>
              </div>
              <span class="shrink-0 text-[10px] text-[var(--ddt-text-muted)] max-w-[150px] truncate">
                <template v-if="liveCapture?.locked_session_id">
                  锁定：{{ liveCapture.target_label || '指定账号' }}
                </template>
                <template v-else-if="liveCapture?.target_label">
                  跟随：{{ liveCapture.target_label }}
                </template>
                <template v-else>待命中</template>
              </span>
            </div>

            <p
              v-if="prefs?.background_capture"
              class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2.5 py-1.5 leading-relaxed"
            >
              性能提示：当前同时开启了「后台画面保活」，所有非当前账号也会持续渲染完整画质。若未使用脚本后台抓图，建议关闭「后台画面保活」（直播画布本身已自动保活当前采集账号），可显著降低多开直播 CPU 占用。
            </p>
            <p
              v-if="liveCapture && !liveCapture.borderless"
              class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2 py-1"
            >
              当前 Win10 版本低于 21H1，采集时系统可能在游戏窗周围显示黄色边框（Win10 21H1+ / Win11 自动隐藏）。
            </p>
            <div
              v-if="liveCapture?.last_error"
              class="text-[11px] text-[var(--ddt-danger-text)] bg-[var(--ddt-danger-bg)] border border-[var(--ddt-danger-border)] rounded-[var(--ddt-radius-sm)] px-2.5 py-2 space-y-1.5"
            >
              <div class="leading-relaxed break-all">{{ liveCapture.last_error }}</div>
              <button
                type="button"
                class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-danger-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-danger-text)] font-medium text-[11px] cursor-pointer transition"
                @click="patchPref({ live_capture_enabled: false }, '已关闭直播画布，可直接使用区域采集（零开销）')"
              >
                关闭画布，改用区域采集（零开销）
              </button>
            </div>

            <!-- Usage Guide for Douyin Live Companion & OBS -->
            <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] p-2.5 space-y-1 text-[11px]">
              <div class="font-medium text-[var(--ddt-text-primary)]">抖音直播伴侣 / OBS 采集说明</div>
              <ol class="list-decimal pl-4 space-y-1 text-[var(--ddt-text-secondary)] leading-relaxed">
                <li>
                  抖音直播伴侣请优先使用「添加素材 → 游戏进程」（Windows 10 / WGC 模式），OBS 请使用「窗口采集」并将采集方式设为「Windows 10 (1903 及以上)」，选择
                  <span class="font-semibold text-[var(--ddt-text-primary)]">「直播画布」</span>
                  <span class="text-[var(--ddt-text-muted)]">（若开启本开关前列表已打开，重开一次列表即可看到）</span>；
                </li>
                <li>
                  该画布窗口会自动藏在 DDT Hub 主窗口正后方且不在任务栏占位，<span class="font-medium text-[var(--ddt-text-primary)]">不会遮挡或打扰游玩</span>；
                </li>
                <li>
                  之后无论怎么拉伸/最大化主窗口、收起侧栏或开辅助线，采集到的画面尺寸始终锁死不变，且不暴露账号列表。
                </li>
              </ol>
            </div>

            <!-- Fixed Canvas Output Resolution -->
            <div class="space-y-1.5">
              <div class="flex items-center justify-between text-[11px]">
                <span class="text-[var(--ddt-text-secondary)]">固定画布分辨率（独立于主窗口缩放）</span>
                <span class="text-[10px] text-[var(--ddt-text-muted)]">固定 5:3 比例</span>
              </div>
              <div class="grid grid-cols-3 gap-1.5">
                <button
                  v-for="res in LIVE_RESOLUTION_PRESETS"
                  :key="res.key"
                  type="button"
                  class="py-1.5 px-2 rounded-[var(--ddt-radius-sm)] border text-center transition cursor-pointer"
                  :class="
                    (prefs?.live_capture_resolution || '1000x600') === res.key
                      ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="patchPref({ live_capture_resolution: res.key }, `已将直播画布设为 ${res.label}`)"
                >
                  <div class="text-[11.5px] font-medium">{{ res.label }}</div>
                  <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5">{{ res.sub }}</div>
                </button>
              </div>
              <p v-if="(prefs?.live_capture_resolution || '1000x600') !== '1000x600'" class="text-[10px] text-[var(--ddt-text-muted)]">
                提示：当主窗口小于所选画布尺寸时，画布仍保持在主窗口后方不遮挡游戏，边缘可能轻微露出。
              </p>
            </div>

            <!-- Target Policy: Follow Active vs Lock Single Session -->
            <div class="space-y-1.5 pt-1 border-t border-[var(--ddt-border)]">
              <div class="text-[11px] text-[var(--ddt-text-secondary)]">输出视角策略</div>
              <div class="grid grid-cols-2 gap-1.5">
                <button
                  type="button"
                  class="py-1.5 px-2 rounded-[var(--ddt-radius-sm)] border text-left transition cursor-pointer"
                  :class="
                    !liveCapture?.locked_session_id
                      ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="onSetLiveCaptureLock('')"
                >
                  <div class="text-[12px] font-medium">跟随当前账号</div>
                  <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5">切号自动切换，永不断流</div>
                </button>
                <button
                  type="button"
                  class="py-1.5 px-2 rounded-[var(--ddt-radius-sm)] border text-left transition"
                  :class="
                    liveCapture?.locked_session_id
                      ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] cursor-pointer'
                      : lockableSessions.length === 0
                        ? 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-muted)] opacity-60 cursor-not-allowed'
                        : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer'
                  "
                  :disabled="lockableSessions.length === 0 && !liveCapture?.locked_session_id"
                  @click="
                    !liveCapture?.locked_session_id &&
                      lockableSessions.length > 0 &&
                      onSetLiveCaptureLock(
                        lockableSessions.find((s) => s.id === activeSessionId)?.id || lockableSessions[0].id
                      )
                  "
                >
                  <div class="text-[12px] font-medium">锁定单个账号</div>
                  <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5">切其他小号不改变直播画面</div>
                </button>
              </div>

              <div v-if="liveCapture?.locked_session_id && lockableSessions.length > 0" class="flex items-center gap-2 pt-0.5">
                <span class="text-[11px] text-[var(--ddt-text-muted)] shrink-0">锁定目标</span>
                <select
                  class="flex-1 min-w-0 h-7 px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[12px] text-[var(--ddt-text-primary)] outline-none focus:border-[var(--ddt-accent)]"
                  :value="liveCapture.locked_session_id"
                  @change="onSetLiveCaptureLock(($event.target as HTMLSelectElement).value)"
                >
                  <option v-for="s in lockableSessions" :key="s.id" :value="s.id">
                    {{ sessionDisplayLabel(s) }}
                  </option>
                </select>
              </div>
              <p v-if="liveCapture?.locked_session_id" class="text-[10px] text-[var(--ddt-text-muted)] leading-relaxed">
                已自动仅对锁定账号开启后台保活，其他未锁定小号照常后台降耗；也可直接在侧栏已登录账号右键切换锁定。
              </p>
            </div>

            <!-- Cursor Overlay Option -->
            <div class="pt-2 border-t border-[var(--ddt-border)] space-y-2.5">
              <label class="flex items-center justify-between gap-3 cursor-pointer">
                <div>
                  <div class="text-[12px] font-medium text-[var(--ddt-text-primary)]">
                    在直播画布中绘制鼠标指针
                  </div>
                  <p class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                    以 GPU 精灵层硬件合成游戏内鼠标指针（仅在鼠标移动时更新，锁定大号切去玩小号时自动隐藏防止串光）。
                  </p>
                </div>
                <input
                  type="checkbox"
                  class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
                  :checked="prefs?.live_capture_cursor ?? true"
                  @change="
                    patchPref(
                      { live_capture_cursor: ($event.target as HTMLInputElement).checked },
                      ($event.target as HTMLInputElement).checked ? '已开启直播画布鼠标绘制' : '已隐藏直播画布鼠标'
                    )
                  "
                />
              </label>

              <label
                class="flex items-center justify-between gap-3 pt-2 border-t border-[var(--ddt-border)]"
                :class="liveCapture?.compat_override ? 'opacity-75 cursor-not-allowed' : 'cursor-pointer'"
              >
                <div>
                  <div class="flex items-center gap-1.5 flex-wrap">
                    <span class="text-[12px] font-medium text-[var(--ddt-text-primary)]">
                      直播兼容模式
                    </span>
                    <span
                      v-if="liveCapture?.compat_override"
                      class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                    >
                      启动参数 --compat-capture 已接管
                    </span>
                  </div>
                  <p class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                    默认关闭（保留高性能 DXGI Flip 模型，请优先使用 Windows 10 (WGC) 模式采集）。
                  </p>
                </div>
                <input
                  type="checkbox"
                  class="w-4 h-4 accent-[var(--ddt-accent)] shrink-0"
                  :class="liveCapture?.compat_override ? 'cursor-not-allowed' : 'cursor-pointer'"
                  :disabled="Boolean(liveCapture?.compat_override)"
                  :checked="liveCapture?.compat_mode ?? prefs?.live_capture_compat ?? false"
                  @change="
                    patchPref(
                      { live_capture_compat: ($event.target as HTMLInputElement).checked },
                      ($event.target as HTMLInputElement).checked
                        ? '已开启直播兼容模式（D3D11 DISCARD 单缓冲）'
                        : '已切回高性能 DXGI Flip 模型'
                    )
                  "
                />
              </label>
            </div>
          </div>
        </section>

        <!-- Sub-Tab 3: PVP Match Report & Public HUD (Streamer Edition only) -->
        <StreamerSettingsSection
          v-else-if="STREAMER_ENABLED && streamingSubTab === 'pvp'"
          :state="state"
          @patch="patchPref"
        />
      </div>

      <!-- ==================== 1a. 界面与模块 ==================== -->
      <ModulesSettingsTab
        v-else-if="activeTab === 'modules'"
        :state="state"
        @notify="notify"
        @select-tab="selectTab"
      />

      <!-- ==================== 1b. 外观与主题 ==================== -->
      <ThemeSettingsTab v-else-if="activeTab === 'appearance'" :state="state" @notify="notify" />

      <!-- ==================== 2. 实战辅助 ==================== -->
      <div v-else-if="activeTab === 'measure'" class="max-w-[520px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">实战辅助（标尺、力度表与秘境）</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">严格对齐游戏实际 5:3 渲染区域，辅助高抛/半抛/65度精确测距、力度速查与秘境羁绊追踪</p>
        </div>

        <section id="sec-measure-guides" class="space-y-3.5 pb-4 border-b border-[var(--ddt-border)]">
          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">底部 0–10 屏距刻度尺</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">在游戏正下方渲染 10 等分屏距标尺（含 0.5 / 0.1 细分刻度），不破坏 5:3 画面比例</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.ruler_enabled ?? false"
              @change="patchPref({ ruler_enabled: ($event.target as HTMLInputElement).checked })"
            />
          </label>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-2">
                <span>横向屏距辅助线（9 条竖向虚线）</span>
                <span
                  v-if="prefs?.guides_enabled"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal border"
                  :class="
                    activeInBattle
                      ? 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                      : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border-[var(--ddt-accent-border)]'
                  "
                >
                  {{ activeInBattle ? '对战中 · 正在展示' : '已开启 · 进战自动展示' }}
                </span>
              </div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">
                仅在进入游戏对战（角度/力度条出现时）自动展示，大厅、房间与结算页自动隐藏；全程不抢游戏焦点
              </div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.guides_enabled ?? false"
              @change="patchPref({ guides_enabled: ($event.target as HTMLInputElement).checked })"
            />
          </label>

          <div class="space-y-2">
            <label class="flex items-center justify-between cursor-pointer">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-2">
                  <span>纵向高差辅助线（水平等分虚线）</span>
                  <span
                    v-if="prefs?.height_guides_enabled"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal border"
                    :class="
                      activeInBattle
                        ? 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                        : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border-[var(--ddt-accent-border)]'
                    "
                  >
                    {{ activeInBattle ? '对战中 · 正在展示' : '已开启 · 进战自动展示' }}
                  </span>
                </div>
                <div class="text-[11px] text-[var(--ddt-text-muted)]">
                  沿游戏画面纵向等分绘制水平虚线，辅助判断目标高低差；同样仅在对战中自动展示
                </div>
              </div>
              <input
                type="checkbox"
                class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
                :checked="prefs?.height_guides_enabled ?? false"
                @change="patchPref({ height_guides_enabled: ($event.target as HTMLInputElement).checked })"
              />
            </label>

            <div class="pl-2.5 border-l-2 border-[var(--ddt-border)] space-y-1.5">
              <div class="flex items-center justify-between text-[11px]">
                <span class="font-medium text-[var(--ddt-text-secondary)]">高差分割档位</span>
                <span class="text-[var(--ddt-text-muted)]">支持 3 / 4 / 5 / 6 等分屏幕高度</span>
              </div>
              <div class="grid grid-cols-4 gap-1.5">
                <button
                  v-for="mode in HEIGHT_GUIDE_MODES"
                  :key="mode.divisions"
                  type="button"
                  class="py-1.5 px-1.5 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
                  :class="
                    (prefs?.height_guides_divisions || 3) === mode.divisions
                      ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                      : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                  "
                  @click="patchPref({ height_guides_divisions: mode.divisions })"
                >
                  <div class="text-[12px]">{{ mode.label }}</div>
                  <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">{{ mode.sub }}</div>
                </button>
              </div>
            </div>
          </div>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">显示辅助虚线数字标号</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">在横向屏距线顶端（1–9）与高差辅助线左侧（1–5）显示半透明角标，快速区分格数</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.guides_show_labels ?? true"
              @change="patchPref({ guides_show_labels: ($event.target as HTMLInputElement).checked })"
            />
          </label>

          <component :is="edition.MeasureExtra" v-if="!isMacOS && edition.MeasureExtra" :state="state" @notify="notify" />
        </section>

        <section class="space-y-4">
          <div class="space-y-2">
            <div class="font-medium text-[var(--ddt-text-primary)]">辅助虚线颜色</div>
            <div class="flex items-center gap-2 flex-wrap">
              <button
                v-for="sw in GUIDE_COLOR_SWATCHES"
                :key="sw.hex"
                type="button"
                class="h-[28px] px-2.5 rounded-[var(--ddt-radius-md)] border flex items-center gap-1.5 cursor-pointer transition"
                :class="
                  (prefs?.guides_color || '#00E5FF').toUpperCase() === sw.hex
                    ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
                    : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                "
                @click="patchPref({ guides_color: sw.hex })"
              >
                <span class="w-3 h-3 rounded-full border border-black/20" :style="{ backgroundColor: sw.hex }" />
                <span>{{ sw.label }}</span>
              </button>

              <label class="h-[28px] px-2 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] flex items-center gap-1.5 cursor-pointer">
                <input
                  type="color"
                  class="w-4 h-4 border-0 p-0 bg-transparent cursor-pointer"
                  :value="prefs?.guides_color || '#00E5FF'"
                  @change="patchPref({ guides_color: ($event.target as HTMLInputElement).value })"
                />
                <span class="text-[11px] text-[var(--ddt-text-secondary)]">自定义</span>
              </label>
            </div>
          </div>

          <div class="space-y-1.5">
            <div class="flex items-center justify-between">
              <span class="font-medium text-[var(--ddt-text-primary)]">辅助虚线不透明度</span>
              <span class="font-mono text-[var(--ddt-accent)]">{{ localOpacity }}%</span>
            </div>
            <input
              v-model.number="localOpacity"
              type="range"
              min="15"
              max="95"
              step="5"
              class="w-full accent-[var(--ddt-accent)] cursor-pointer"
              @change="onOpacityCommit"
            />
            <div class="flex justify-between text-[10px] text-[var(--ddt-text-muted)]">
              <span>柔和 15%</span>
              <span>清晰 95%</span>
            </div>
          </div>
        </section>

        <!-- Power Reference Table (Dock + Floating Window) -->
        <section id="sec-power-table" class="space-y-3.5 pt-4 border-t border-[var(--ddt-border)]">
          <div class="flex items-center justify-between">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">平地力度速查表（1–20 距常用打法）</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">支持「底部贴靠栏」与「独立置顶浮窗」双模式随时切换，不挤压 5:3 游戏画面</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.power_table_enabled ?? false"
              @change="patchPref({ power_table_enabled: ($event.target as HTMLInputElement).checked })"
            />
          </div>

          <div class="grid grid-cols-2 gap-2">
            <button
              type="button"
              class="py-1.5 px-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
              :class="
                (prefs?.power_table_mode || 'dock') === 'dock'
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              @click="patchPref({ power_table_mode: 'dock' })"
            >
              <div class="text-[12px]">底部贴靠栏</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">固定在游戏画面正下方，1–20 距横向一字排开</div>
            </button>

            <button
              type="button"
              class="py-1.5 px-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
              :class="
                prefs?.power_table_mode === 'float'
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              @click="patchPref({ power_table_mode: 'float' })"
            >
              <div class="text-[12px]">独立置顶浮窗</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">可自由拖放至屏幕角落或副屏常驻</div>
            </button>
          </div>

          <div class="space-y-1.5">
            <div class="flex items-center justify-between text-[11px]">
              <span class="font-medium text-[var(--ddt-text-secondary)]">自选展示打法</span>
              <div class="flex items-center gap-1.5">
                <button
                  type="button"
                  class="text-[var(--ddt-accent)] hover:underline cursor-pointer"
                  @click="patchPref({ power_table_methods: [...DEFAULT_POWER_METHODS] })"
                >
                  常用6种
                </button>
                <span class="text-[var(--ddt-border-strong)]">|</span>
                <button
                  type="button"
                  class="text-[var(--ddt-accent)] hover:underline cursor-pointer"
                  @click="patchPref({ power_table_methods: POWER_METHODS.map((m) => m.id) })"
                >
                  全选
                </button>
              </div>
            </div>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="m in POWER_METHODS"
                :key="m.id"
                type="button"
                class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border font-mono text-[11px] cursor-pointer transition"
                :class="
                  (prefs?.power_table_methods ?? DEFAULT_POWER_METHODS).includes(m.id)
                    ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] font-semibold'
                    : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                "
                @click="toggleSettingPowerMethod(m.id)"
              >
                {{ m.label }}
              </button>
            </div>
          </div>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">附带精简风力变角备注</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">仅对存在简明对称变角公式的打法展示一行极简口诀，复杂打法自动留白</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.power_table_show_notes ?? true"
              @change="patchPref({ power_table_show_notes: ($event.target as HTMLInputElement).checked })"
            />
          </label>
        </section>

        <section id="sec-labyrinth" class="space-y-3 pt-4 border-t border-[var(--ddt-border)]">
          <div class="flex items-center justify-between">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">开启秘境助手浮窗（60 层 Buff 追踪与羁绊图鉴）</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">实时统计强体 / 狂热 / 血战套组数量、总属性与 16 种单选明细；也可从侧栏底部「力度表」旁的叠层按钮一键呼出</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.labyrinth_enabled ?? false"
              @change="patchPref({ labyrinth_enabled: ($event.target as HTMLInputElement).checked })"
            />
          </div>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">浮窗始终置顶</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">保持秘境助手悬浮在游戏画面上方，方便边打边核对凑羁绊进度</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.labyrinth_float_topmost ?? true"
              @change="patchPref({ labyrinth_float_topmost: ($event.target as HTMLInputElement).checked })"
            />
          </label>

          <label class="flex items-center justify-between cursor-pointer">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">进入秘境或过关选 Buff 时自动弹出</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">默认关闭，避免日常打扰；开启后检测到打开秘境面板或通关三选一时自动唤出浮窗</div>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
              :checked="prefs?.labyrinth_auto_open ?? false"
              @change="patchPref({ labyrinth_auto_open: ($event.target as HTMLInputElement).checked })"
            />
          </label>
        </section>
      </div>

      <!-- ==================== 3. 快捷键 ==================== -->
      <div v-else-if="activeTab === 'hotkeys'" id="sec-hotkeys-custom" class="max-w-[520px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">快捷键与快捷交互</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">在主窗口侧栏或游戏画面内均可直接响应，不会全局劫持其他桌面软件</p>
        </div>

        <div class="space-y-2.5">
          <!-- Toggle Speed Shortcut (Default Alt+S) -->
          <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">开启 / 关闭游戏变速</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">在 1.0× 原速与当前设定倍率（0.01× ~ 256×）之间瞬时切换（默认 Alt+S）</div>
            </div>
            <div class="flex items-center gap-1.5 shrink-0">
              <button
                type="button"
                class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
                :class="
                  recordingTarget === 'speed'
                    ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                    : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
                "
                @click="recordingTarget = recordingTarget === 'speed' ? null : 'speed'"
              >
                {{ recordingTarget === 'speed' ? '请按键...' : prefs?.hotkey_toggle_speed || '未设置' }}
              </button>
              <button
                v-if="prefs?.hotkey_toggle_speed"
                type="button"
                class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                title="清空禁用"
                @click="patchPref({ hotkey_toggle_speed: '' }, '已禁用变速快捷键')"
              >
                清空
              </button>
              <button
                v-else
                type="button"
                class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
                @click="patchPref({ hotkey_toggle_speed: 'Alt+S' }, '已恢复默认 Alt+S')"
              >
                默认
              </button>
            </div>
          </div>

          <!-- Direct Speed Preset Hotkeys (Alt+1 ~ Alt+9) -->
          <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2">
            <label class="flex items-center justify-between gap-3 cursor-pointer">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-2">
                  <span>变速档位直达快捷键</span>
                  <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] font-mono text-[10.5px] font-normal text-[var(--ddt-text-secondary)]">
                    {{ speedPresetsCount > 1 ? `Alt+1 ~ Alt+${speedPresetsCount}` : 'Alt+1' }}
                  </span>
                </div>
                <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
                  按侧栏常用档位顺序一键切档；重复按下当前已激活档位可关闭变速恢复 1.0×，可在侧栏拖拽调整档位顺序
                </div>
              </div>
              <input
                type="checkbox"
                class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-2"
                :checked="prefs?.speed_preset_hotkeys ?? true"
                @change="
                  patchPref(
                    { speed_preset_hotkeys: ($event.target as HTMLInputElement).checked },
                    ($event.target as HTMLInputElement).checked ? '已开启变速档位快捷键（Alt+1~9）' : '已关闭变速档位快捷键'
                  )
                "
              />
            </label>
            <div
              v-if="speedPresetConflictHints.length > 0"
              class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2 py-1"
            >
              冲突自动让位：{{ speedPresetConflictHints.join('、') }}，对应档位热键已自动跳过。
            </div>
          </div>

          <!-- Toggle Guides Shortcut -->
          <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">开启 / 关闭 辅助线</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">战斗中一键开关已在「测量辅助」中启用的横向/纵向辅助线（默认 Alt+G）</div>
            </div>
            <div class="flex items-center gap-1.5 shrink-0">
              <button
                type="button"
                class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
                :class="
                  recordingTarget === 'guides'
                    ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                    : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
                "
                @click="recordingTarget = recordingTarget === 'guides' ? null : 'guides'"
              >
                {{ recordingTarget === 'guides' ? '请按键...' : prefs?.hotkey_toggle_guides || '未设置' }}
              </button>
              <button
                v-if="prefs?.hotkey_toggle_guides"
                type="button"
                class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                title="清空禁用"
                @click="patchPref({ hotkey_toggle_guides: '' }, '已禁用辅助线快捷键')"
              >
                清空
              </button>
              <button
                v-else
                type="button"
                class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
                @click="patchPref({ hotkey_toggle_guides: 'Alt+G' }, '已恢复默认 Alt+G')"
              >
                默认
              </button>
            </div>
          </div>

          <!-- Toggle Power Table Shortcut (Default Alt+T) -->
          <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">开启 / 关闭 力度速查表</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)]">一键显示或隐藏平地力度表（底部贴靠栏或独立置顶浮窗，默认 Alt+T）</div>
            </div>
            <div class="flex items-center gap-1.5 shrink-0">
              <button
                type="button"
                class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
                :class="
                  recordingTarget === 'power_table'
                    ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                    : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
                "
                @click="recordingTarget = recordingTarget === 'power_table' ? null : 'power_table'"
              >
                {{ recordingTarget === 'power_table' ? '请按键...' : prefs?.hotkey_toggle_power_table || '未设置' }}
              </button>
              <button
                v-if="prefs?.hotkey_toggle_power_table"
                type="button"
                class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                title="清空禁用"
                @click="patchPref({ hotkey_toggle_power_table: '' }, '已禁用力度表快捷键')"
              >
                清空
              </button>
              <button
                v-else
                type="button"
                class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
                @click="patchPref({ hotkey_toggle_power_table: 'Alt+T' }, '已恢复默认 Alt+T')"
              >
                默认
              </button>
            </div>
          </div>

          <!-- Optional Custom Prev/Next Session Shortcuts -->
          <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
            <div class="flex items-center justify-between gap-3">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)]">自定义：切换到上一个已登录账号</div>
                <div class="text-[11px] text-[var(--ddt-text-muted)]">除内置 Ctrl+Shift+Tab / Ctrl+PgUp 外，可额外绑定顺手按键（如 Alt+Q）</div>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                <button
                  type="button"
                  class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
                  :class="
                    recordingTarget === 'prev_session'
                      ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                      : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
                  "
                  @click="recordingTarget = recordingTarget === 'prev_session' ? null : 'prev_session'"
                >
                  {{ recordingTarget === 'prev_session' ? '请按键...' : prefs?.hotkey_prev_session || '未设置' }}
                </button>
                <button
                  v-if="prefs?.hotkey_prev_session"
                  type="button"
                  class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                  @click="patchPref({ hotkey_prev_session: '' }, '已清空自定义上一个账号快捷键')"
                >
                  清空
                </button>
              </div>
            </div>

            <div class="pt-2 border-t border-[var(--ddt-border)] flex items-center justify-between gap-3">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)]">自定义：切换到下一个已登录账号</div>
                <div class="text-[11px] text-[var(--ddt-text-muted)]">除内置 Ctrl+Tab / Ctrl+PgDn 外，可额外绑定顺手按键（如 Alt+E）</div>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                <button
                  type="button"
                  class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
                  :class="
                    recordingTarget === 'next_session'
                      ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                      : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
                  "
                  @click="recordingTarget = recordingTarget === 'next_session' ? null : 'next_session'"
                >
                  {{ recordingTarget === 'next_session' ? '请按键...' : prefs?.hotkey_next_session || '未设置' }}
                </button>
                <button
                  v-if="prefs?.hotkey_next_session"
                  type="button"
                  class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                  @click="patchPref({ hotkey_next_session: '' }, '已清空自定义下一个账号快捷键')"
                >
                  清空
                </button>
              </div>
            </div>
          </div>

          <!-- Built-in Browser Tab Operations -->
          <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] space-y-2">
            <div class="text-[12px] font-medium text-[var(--ddt-text-primary)]">常用快捷操作（始终生效）</div>

            <div class="flex items-center justify-between gap-3 text-[11px]">
              <span class="text-[var(--ddt-text-secondary)]">切换到下一个已登录账号（首尾循环）</span>
              <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
                Ctrl+Tab / Ctrl+PgDn
              </span>
            </div>

            <div class="flex items-center justify-between gap-3 text-[11px]">
              <span class="text-[var(--ddt-text-secondary)]">切换到上一个已登录账号（首尾循环）</span>
              <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
                Ctrl+Shift+Tab / Ctrl+PgUp
              </span>
            </div>

            <div class="flex items-center justify-between gap-3 text-[11px]">
              <span class="text-[var(--ddt-text-secondary)]">按列表顺序直达第 1 ~ 9 个已登录账号</span>
              <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
                Ctrl + 1 ~ 9
              </span>
            </div>

            <div class="flex items-center justify-between gap-3 text-[11px]">
              <span class="text-[var(--ddt-text-secondary)]">直接退出关闭已登录账号（展开或收起侧栏均支持）</span>
              <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
                鼠标中键点击
              </span>
            </div>

            <div class="flex items-center justify-between gap-3 text-[11px]">
              <span class="text-[var(--ddt-text-secondary)]">一键重置外观为默认浅色（自定义样式急救）</span>
              <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
                Ctrl+Alt+Shift+R
              </span>
            </div>

            <div v-if="STREAMER_ENABLED" class="flex items-center justify-between gap-3 text-[11px]">
              <span class="text-[var(--ddt-text-secondary)]">一键紧急清空全部海克斯/玩法效果（不可被玩法屏蔽）</span>
              <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
                Ctrl+Shift+F12
              </span>
            </div>
          </div>
        </div>
      </div>

      <!-- ==================== Extra Settings Tab ==================== -->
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

      <!-- ==================== 系统与运维 ==================== -->
      <div v-else-if="activeTab === 'runtime'" class="max-w-[520px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">系统与运维</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            {{ isMacOS ? '问题排查日志、本地数据存储位置、Flash 缓存清理及内置运行时状态' : edition.runtimeSubtitle }}
          </p>
        </div>

        <!-- Troubleshooting & Environment Diagnostics -->
        <section id="sec-diagnostics" class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
          <div class="space-y-2">
            <div>
              <div class="font-medium text-[var(--ddt-text-primary)]">问题排查与错误日志</div>
              <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                遇到进程异常退出或进服失败时，可一键导出完整脱敏错误日志（含主/子进程输出、崩溃堆栈及系统崩溃记录，不含账号密码与 Cookie）
              </div>
            </div>
            <div class="flex items-center flex-wrap gap-1.5">
              <button
                type="button"
                :disabled="busyExportLog"
                class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium flex items-center gap-1 cursor-pointer disabled:opacity-50 transition bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)]"
                @click="onExportErrorLog"
              >
                <Icon name="import" :size="12" />
                <span>{{ busyExportLog ? '正在导出...' : '导出错误日志 (.txt)' }}</span>
              </button>
              <button
                type="button"
                :disabled="busyDiag"
                class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium flex items-center gap-1 cursor-pointer disabled:opacity-50 transition border"
                :class="
                  copiedDiag
                    ? 'bg-emerald-600 text-white border-emerald-600'
                    : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
                "
                @click="onCopyDiagnostics"
              >
                <Icon :name="copiedDiag ? 'check' : 'clipboard'" :size="12" />
                <span>{{ copiedDiag ? '已复制' : busyDiag ? '采集中...' : '复制环境摘要' }}</span>
              </button>
              <button
                type="button"
                :disabled="busyDiag"
                class="px-2 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer disabled:opacity-50"
                @click="onToggleDiagPreview"
              >
                {{ showDiagPreview ? '收起' : '预览' }}
              </button>
            </div>
          </div>

          <pre
            v-if="showDiagPreview"
            class="max-h-[190px] overflow-y-auto thin-scroll p-2.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[10.5px] leading-[1.45] text-[var(--ddt-text-primary)] whitespace-pre-wrap break-all select-all"
          >{{ diagText }}</pre>

          <!-- Opt-in Performance Telemetry (Default OFF) -->
          <div class="pt-2.5 border-t border-[var(--ddt-border)]/70">
            <label
              class="flex items-center justify-between gap-3 cursor-pointer"
              title="默认关闭（零采集开销）。排查卡顿或 CPU/内存异常时临时开启，游玩 1~2 分钟后点击上方「导出错误日志」即可附带详细采样数据，排查完成后建议关闭。"
            >
              <div class="min-w-0">
                <div class="flex items-center gap-1.5">
                  <span class="text-[12px] font-medium text-[var(--ddt-text-primary)]">性能诊断采集</span>
                  <span
                    v-if="prefs?.perf_telemetry_enabled"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                  >
                    采集中 · 导出日志自动附带
                  </span>
                  <span v-else class="text-[10.5px] text-[var(--ddt-text-muted)] font-normal">默认关闭</span>
                </div>
                <div class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                  排查卡顿或 CPU/内存异常时临时开启，游玩片刻后点击上方「导出错误日志」即可附带实时采样，排查后建议关闭
                </div>
              </div>
              <input
                type="checkbox"
                class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
                :checked="prefs?.perf_telemetry_enabled ?? false"
                @change="
                  patchPref(
                    { perf_telemetry_enabled: ($event.target as HTMLInputElement).checked },
                    ($event.target as HTMLInputElement).checked
                      ? '已开启性能诊断采集，游玩 1~2 分钟后导出错误日志即可附带采样数据'
                      : '已关闭性能诊断采集'
                  )
                "
              />
            </label>

            <!-- Compact Live Perf Readout + Sample Reset (visible only when telemetry is enabled) -->
            <div
              v-if="prefs?.perf_telemetry_enabled"
              class="mt-2.5 p-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] space-y-2"
            >
              <div class="flex items-center justify-between gap-2">
                <div class="text-[10.5px] text-[var(--ddt-text-secondary)] font-medium">
                  实时采样摘要
                  <span class="font-mono text-[10px] text-[var(--ddt-text-muted)] ml-1">
                    {{ formatPerfTime(perfOverview?.timestamp_ms) }}
                  </span>
                </div>
                <div class="flex items-center gap-1.5">
                  <button
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-secondary)] cursor-pointer"
                    @click="refreshPerfOverview"
                  >
                    刷新
                  </button>
                  <button
                    type="button"
                    :disabled="busyResetPerf"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-primary)] cursor-pointer disabled:opacity-50"
                    title="清空当前采样周期内的慢请求、卡顿事件与峰值记录（不清除已缓存的游戏静态资源）"
                    @click="onResetPerfTelemetry"
                  >
                    {{ busyResetPerf ? '清空中...' : '清空本次采样' }}
                  </button>
                </div>
              </div>

              <div v-if="perfOverview" class="space-y-1.5 font-mono text-[10px] leading-[1.45] text-[var(--ddt-text-secondary)]">
                <!-- Shell & AssetCache Summary -->
                <div v-if="perfOverview.shell" class="flex flex-wrap gap-x-2.5 gap-y-0.5">
                  <span class="text-[var(--ddt-text-primary)] font-semibold">主进程</span>
                  <span>CPU {{ perfOverview.shell.cpu_pct.toFixed(1) }}%</span>
                  <span>内存 {{ perfOverview.shell.ws_mb.toFixed(0) }}/{{ perfOverview.shell.private_mb.toFixed(0) }}MB</span>
                  <span>Heap {{ perfOverview.shell.heap_alloc_mb.toFixed(1) }}MB</span>
                  <span>GCmax {{ perfOverview.shell.max_gc_pause_ms.toFixed(1) }}ms</span>
                  <span>SSE {{ perfOverview.shell.sse_broadcasts_s.toFixed(1) }}/s</span>
                  <span>上报 {{ perfOverview.shell.worker_reports_s.toFixed(1) }}/s</span>
                </div>

                <div v-if="perfOverview.asset_cache_trace" class="flex flex-wrap gap-x-2.5 gap-y-0.5">
                  <span class="text-[var(--ddt-text-primary)] font-semibold">资源缓存</span>
                  <span>并发 {{ perfOverview.asset_cache_trace.in_flight }}(峰{{ perfOverview.asset_cache_trace.peak_in_flight }})</span>
                  <span>落盘队列 {{ perfOverview.asset_cache_trace.disk_queue_len }}(峰{{ perfOverview.asset_cache_trace.peak_disk_queue_len }})</span>
                  <span :class="(perfOverview.asset_cache_trace.slow_requests?.length || 0) > 0 ? 'text-amber-500 font-semibold' : ''">
                    慢请求 {{ perfOverview.asset_cache_trace.slow_requests?.length || 0 }}条
                  </span>
                  <span v-if="perfOverview.asset_cache">
                    命中 {{ perfOverview.asset_cache.mem_hits }}/{{ perfOverview.asset_cache.disk_hits }}/{{ perfOverview.asset_cache.revalidated_304 }}/{{ perfOverview.asset_cache.misses }}
                  </span>
                </div>

                <!-- Per-Session Live Combat/Frame Telemetry -->
                <div v-if="perfOverview.sessions.length > 0" class="pt-1 border-t border-[var(--ddt-border)]/60 space-y-1">
                  <div
                    v-for="se in perfOverview.sessions"
                    :key="se.session_id"
                    class="px-2 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]/60 space-y-0.5"
                  >
                    <div class="flex items-center justify-between gap-2">
                      <span class="text-[var(--ddt-text-primary)] font-semibold">
                        #{{ se.index }}{{ se.active ? ' ★' : '' }} [{{ se.server_key }}]
                        <span v-if="se.loading_accel_mode" class="ml-1">{{ loadingModeLabel(se.loading_accel_mode) }}档</span>
                        <span v-if="se.in_battle" class="text-rose-500 ml-1">战斗中</span>
                        <span v-else-if="se.in_room" class="text-amber-500 ml-1">房间内</span>
                        <span v-else class="text-[var(--ddt-text-muted)] ml-1">{{ se.stage }}</span>
                      </span>
                      <span v-if="se.perf" class="text-[var(--ddt-text-muted)]">
                        {{ se.perf.present_mode.toUpperCase() }} · {{ se.perf.speed_eff.toFixed(1) }}x · PID {{ se.perf.pid }}
                      </span>
                    </div>

                    <template v-if="se.perf">
                      <div class="flex flex-wrap gap-x-2.5 gap-y-0.5">
                        <span>CPU {{ se.perf.cpu_pct.toFixed(1) }}%</span>
                        <span>私有 {{ se.perf.private_mb.toFixed(0) }}MB</span>
                        <span>帧 {{ (se.perf.msg_tick_s ?? 0).toFixed(1) }}/s</span>
                        <span :class="(se.perf.tick_drop_s ?? 0) >= 0.5 ? 'text-amber-500 font-semibold' : ''">
                          掉帧 {{ (se.perf.tick_drop_s ?? 0).toFixed(1) }}/s(最大{{ (se.perf.tick_gap_max_ms ?? 0).toFixed(0) }}ms)
                        </span>
                        <span :class="se.perf.ui_stalls > 0 || se.perf.ui_max_ms >= 50 ? 'text-rose-500 font-semibold' : ''">
                          卡顿 {{ se.perf.ui_stalls }}次(max {{ se.perf.ui_max_ms.toFixed(0) }}ms / 画{{ se.perf.paint_max_ms.toFixed(0) }}ms)
                        </span>
                      </div>
                      <div class="flex flex-wrap gap-x-2.5 gap-y-0.5 text-[var(--ddt-text-muted)]">
                        <span>IO 读{{ (se.perf.io_r_kb_s ?? 0).toFixed(0) }}/写{{ (se.perf.io_w_kb_s ?? 0).toFixed(0) }}KB/s</span>
                        <span>GDI/U {{ se.perf.gdi_objs ?? 0 }}/{{ se.perf.user_objs ?? 0 }}</span>
                        <span>TCP {{ (se.perf.tcp_rx_p_s ?? 0).toFixed(0) }}/{{ (se.perf.tcp_tx_p_s ?? 0).toFixed(0) }}p/s</span>
                        <span v-if="se.perf.top_threads && se.perf.top_threads.length > 0">
                          热点 {{ se.perf.top_threads.slice(0, 2).map((t) => `${t.label}(${t.u_ms_s.toFixed(0)}/${t.k_ms_s.toFixed(0)})`).join(' ') }}
                        </span>
                      </div>
                      <div
                        v-if="se.perf.recent_stalls && se.perf.recent_stalls.length > 0"
                        class="text-rose-500/90 truncate"
                      >
                        最近卡顿:
                        {{ se.perf.recent_stalls[se.perf.recent_stalls.length - 1].msg_name }}
                        总{{ se.perf.recent_stalls[se.perf.recent_stalls.length - 1].dur_ms.toFixed(0) }}ms
                        (绘制{{ se.perf.recent_stalls[se.perf.recent_stalls.length - 1].paint_ms.toFixed(0) }}ms)
                      </div>
                    </template>
                    <div v-else class="text-[var(--ddt-text-muted)]">等待首个 5 秒采样...</div>
                  </div>
                </div>
                <div v-else class="text-[var(--ddt-text-muted)]">暂无运行中账号会话</div>
              </div>
              <div v-else class="text-[10.5px] text-[var(--ddt-text-muted)]">正在拉取实时性能采样...</div>
            </div>
          </div>
        </section>

        <!-- Version Card -->
        <div id="sec-version-update" class="space-y-5">
        <component :is="edition.SettingsVersionCard" v-if="!isMacOS && edition.SettingsVersionCard" :state="state" @notify="notify" />
        <section v-else class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <span class="font-medium text-[var(--ddt-text-primary)]">客户端版本</span>
            <span class="px-1.5 py-0.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[11px] text-[var(--ddt-accent)]">
              v{{ state?.app_version || '1.0.1' }}
            </span>
            <span
              v-if="!isMacOS"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] border"
              :class="
                state?.runtime.portable
                  ? 'bg-purple-500/15 text-purple-400 border-purple-400/35'
                  : 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-secondary)] border-[var(--ddt-border)]'
              "
            >
              {{ state?.runtime.portable ? '便携模式' : '标准模式' }}
            </span>
          </div>
          <span class="text-[11px] text-[var(--ddt-text-muted)]">{{ isMacOS ? 'macOS 原生轻量版' : '开源本地版' }}</span>
        </section>

        <!-- Active Data Directory -->
        <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2">
          <div class="flex items-center justify-between">
            <span class="font-medium text-[var(--ddt-text-primary)]">本地数据存储目录</span>
            <button
              type="button"
              class="px-2.5 py-1 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] flex items-center gap-1 cursor-pointer"
              @click="onOpenDataDir"
            >
              <Icon name="folder-open" :size="13" />
              <span>打开数据目录</span>
            </button>
          </div>
          <div class="font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all">
            {{ state?.runtime.data_dir || '-' }}
          </div>
          <div v-if="!isMacOS" class="text-[10px] text-[var(--ddt-text-muted)]">
            提示：在程序同级目录新建 <span class="font-mono">ddthub-data</span> 文件夹或 <span class="font-mono">.portable</span> 文件即可启用便携模式。
          </div>
        </section>
        </div>

        <!-- Flash Cache -->
        <div id="sec-flash-runtime" class="space-y-5">
        <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)]">清理本地资源缓存</div>
            <div class="text-[11px] text-[var(--ddt-text-muted)]">清理共享静态资源缓存及旧版 Flash 冗余资源缓存（保留游戏音量设置，不影响在线账号）</div>
          </div>
          <button
            type="button"
            class="px-3 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] flex items-center gap-1 shrink-0 cursor-pointer"
            @click="onClearCache"
          >
            <Icon name="broom" :size="13" />
            <span>立即清理</span>
          </button>
        </section>

        <!-- Flash OCX Runtime -->
        <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
          <div class="flex items-center justify-between gap-2">
            <span class="font-medium text-[var(--ddt-text-primary)]">Flash 运行时组件</span>
            <div class="flex items-center gap-1.5">
              <span
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] border"
                :class="
                  state?.runtime.ocx_ready
                    ? state?.runtime.ocx_source === 'system'
                      ? runtimeNotice?.tone === 'warn'
                        ? 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border-[var(--ddt-warn-border)]'
                        : 'bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] border-[var(--ddt-info-border)]'
                      : 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                    : edition.isRuntimeSyncing(state)
                      ? 'bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] border-[var(--ddt-info-border)]'
                      : 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border-[var(--ddt-warn-border)]'
                "
              >
                {{ ocxSourceBadge }}
              </span>
              <button
                v-if="!isMacOS"
                type="button"
                :disabled="busyRefreshRuntime"
                class="px-2 py-0.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center gap-1 text-[var(--ddt-text-secondary)] disabled:opacity-50 cursor-pointer"
                title="重新扫描本地与系统已安装的 64 位 Flash 运行时"
                @click="onRefreshRuntime"
              >
                <Icon name="refresh" :size="10" />
                <span>{{ busyRefreshRuntime ? '扫描中' : '重新检测' }}</span>
              </button>
            </div>
          </div>

          <div v-if="!isMacOS && (state?.runtime.candidates?.length || 0) > 0" class="space-y-1">
            <div class="text-[11px] text-[var(--ddt-text-secondary)]">选择使用的运行时（共检测到 {{ state?.runtime.candidates.length }} 项）：</div>
            <select
              :disabled="busyOCX"
              :value="prefs?.flash_ocx_path || ''"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[12px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)] disabled:opacity-50 cursor-pointer"
              @change="onSelectFlashOCX(($event.target as HTMLSelectElement).value)"
            >
              <option value="">{{ edition.runtimeAutoOptionLabel }}</option>
              <option
                v-for="cand in state?.runtime.candidates || []"
                :key="cand.path"
                :value="cand.path"
              >
                {{ cand.label }}
              </option>
            </select>
          </div>

          <div v-if="state?.runtime.ocx_path" class="font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all">
            当前路径：{{ state.runtime.ocx_path }}
          </div>
          <div
            v-else-if="!runtimeNotice"
            class="text-[11px] text-[var(--ddt-warn-text)] leading-relaxed"
          >
            {{ edition.getMissingOcxText(state) }}
          </div>

          <div
            v-if="runtimeNotice"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] leading-relaxed"
            :class="
              runtimeNotice.tone === 'warn'
                ? 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
                : 'bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)]'
            "
          >
            {{ runtimeNotice.text }}
          </div>

          <div
            v-if="runtimeChangedWhileOnline && activeSessionId"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] flex items-center justify-between gap-2 text-[11px]"
          >
            <span>切换 Flash 运行时后，已在线的账号需要重启后生效。</span>
            <button
              type="button"
              class="px-2 py-0.5 bg-amber-600 hover:bg-amber-700 text-white rounded-[var(--ddt-radius-sm)] shrink-0 cursor-pointer"
              @click="onRestartActiveSession"
            >
              重启当前账号
            </button>
          </div>

          <div v-if="!isMacOS" class="flex items-center flex-wrap gap-2 pt-1">
            <component
              :is="edition.RuntimeSetupAction"
              v-if="edition.RuntimeSetupAction && (!state?.runtime.has_builtin_ocx || state?.runtime.ocx_source !== 'builtin')"
              v-model:busy="busyOCX"
              :has-system="state?.runtime.has_system_ocx"
              :state="state"
              @switched="onRuntimeSwitched"
              @notify="notify"
            />
            <button
              type="button"
              :disabled="busyOCX"
              class="px-3 py-1.5 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] disabled:opacity-50 cursor-pointer"
              @click="onPickOCXDialog"
            >
              {{ isMacOS ? '选择本地 Flash 插件 (.plugin)...' : '选择本地 Flash 控件 (.ocx)...' }}
            </button>
            <button
              type="button"
              class="px-2.5 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] cursor-pointer"
              @click="showManualOCX = !showManualOCX"
            >
              手动输入路径
            </button>
          </div>

          <form v-if="!isMacOS && showManualOCX" class="flex gap-1.5 pt-1" @submit.prevent="onManualImportOCX">
            <input
              v-model="manualOCXPath"
              type="text"
              required
              :placeholder="isMacOS ? '/Library/Internet Plug-Ins/Flash Player.plugin' : 'C:\\...\\Flash64_*.ocx'"
              class="flex-1 px-2 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
            />
            <button
              type="submit"
              :disabled="busyOCX"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] hover:bg-[var(--ddt-bg-card-hover)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
            >
              导入
            </button>
          </form>
        </section>
        </div>

        <!-- Runtime Footer Extension -->
        <component :is="edition.RuntimeFooterSection" v-if="edition.RuntimeFooterSection" :state="state" @notify="notify" />
      </div>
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
