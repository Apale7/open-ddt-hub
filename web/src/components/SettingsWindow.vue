<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { StreamerSettingsSection } from '../edition/streamer'
import ModulesSettingsTab from './ModulesSettingsTab.vue'
import ThemeSettingsTab from './ThemeSettingsTab.vue'
import { api } from '../api'
import { edition } from '../edition'
import { syncAppTheme } from '../theme/engine'
import type { AppState, BackgroundSyncMode, FlashQuality } from '../types'
import { DEFAULT_POWER_METHODS, POWER_METHODS } from '../utils/powerTable'
import { DEFAULT_SPEED_PRESETS, getSpeedPresetHotkeyConflicts } from '../utils/speed'

type SettingsTab = string

type NavItem = { key: SettingsTab; label: string; icon: 'monitor' | 'grid' | 'palette' | 'ruler' | 'keyboard' | 'crown' | 'folder-open' }

const NAV_ITEMS = computed<NavItem[]>(() => {
  const base: NavItem[] = [
    { key: 'general', label: '常规与画面', icon: 'monitor' },
    { key: 'modules', label: '功能模块', icon: 'grid' },
    { key: 'appearance', label: '外观与主题', icon: 'palette' },
    { key: 'measure', label: '测量辅助', icon: 'ruler' },
    { key: 'hotkeys', label: '快捷键', icon: 'keyboard' },
    { key: 'runtime', label: '存储与运维', icon: 'folder-open' },
  ]
  for (const extra of edition.extraSettingsTabs) {
    const idx = extra.insertBefore ? base.findIndex((i) => i.key === extra.insertBefore) : -1
    const item: NavItem = { key: extra.key, label: extra.label, icon: extra.icon }
    if (idx >= 0) {
      base.splice(idx, 0, item)
    } else {
      base.push(item)
    }
  }
  return base
})

const VALID_TABS = computed(() => NAV_ITEMS.value.map((i) => i.key))

const FLASH_QUALITIES: { key: FlashQuality; label: string; desc: string }[] = [
  { key: 'low', label: '低', desc: '关闭矢量抗锯齿，CPU 占用最低' },
  { key: 'medium', label: '中', desc: '2×2 矢量抗锯齿' },
  { key: 'high', label: '高', desc: '4×4 矢量抗锯齿' },
  { key: 'best', label: '极高', desc: '4×4 抗锯齿 + 全程位图平滑（默认）' },
]

const BG_SYNC_MODES: { key: BackgroundSyncMode; label: string; sub: string; desc: string }[] = [
  {
    key: 'off',
    label: '关闭',
    sub: '仅过图期防卡',
    desc: '仅在登录、刷新与进主城加载期间保持流畅防卡死，进服稳定后自动降耗，挂机最省资源。',
  },
  {
    key: 'smart',
    label: '智能同步',
    sub: '房间与战斗同步',
    desc: '多开刷本推荐：过图、房间及战斗期间保持满帧同步（后台自动降画质省电），回主城后自动降耗休眠。',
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
let es: EventSource | null = null

const fontChangedWhileOnline = ref(false)
const runtimeChangedWhileOnline = ref(false)
const localOpacity = ref(65)
const showManualOCX = ref(false)
const manualOCXPath = ref('')
const busyOCX = ref(false)
const busyRefreshRuntime = ref(false)
const busyDiag = ref(false)
const busyExportLog = ref(false)
const copiedDiag = ref(false)
const showDiagPreview = ref(false)
const diagText = ref('')
let copiedDiagTimer: number | undefined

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
  const t = raw.trim()
  if (VALID_TABS.value.includes(t)) {
    activeTab.value = t
  }
}

function connectEvents() {
  es?.close()
  es = new EventSource('/api/events?lite=1')
  es.addEventListener('state', (ev) => {
    try {
      const next = JSON.parse((ev as MessageEvent).data) as AppState
      state.value = next
      localOpacity.value = next.preferences.guides_opacity || 65
    } catch {
      // ignore
    }
  })
}

onMounted(async () => {
  const initTab = new URLSearchParams(window.location.search).get('tab') || ''
  if (initTab) selectTab(initTab)

  ;(window as unknown as { __ddtSelectSettingsTab?: (t: string) => void }).__ddtSelectSettingsTab = (t: string) => {
    selectTab(t)
  }

  window.addEventListener('keydown', onGlobalKeyDown, true)

  try {
    const s = await api.getState()
    state.value = s
    localOpacity.value = s.preferences.guides_opacity || 65
  } catch {
    // wait for SSE
  }
  connectEvents()
  edition.trackPV(`settings_${activeTab.value}`)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onGlobalKeyDown, true)
  window.clearTimeout(copiedDiagTimer)
  es?.close()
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
const activeBgSyncMode = computed<BackgroundSyncMode>(() => prefs.value?.background_sync_mode || 'off')
const activeBgSyncDesc = computed(() => BG_SYNC_MODES.find((m) => m.key === activeBgSyncMode.value)?.desc || BG_SYNC_MODES[0].desc)
const activeSessionId = computed(() => state.value?.active_session_id || '')
const activeSession = computed(() => state.value?.sessions.find((s) => s.id === activeSessionId.value) || null)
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
})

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
    notify(enabled ? '已切换为优化字体（新开或重启生效）' : '已切换为原生宋体（新开或重启生效）')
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
  if (!recordingTarget.value) return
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
    notify(`已清理 Flash 本地缓存（${res.removed} 项）`)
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
  if (!rt?.ocx_ready) return '未就绪'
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
    <!-- Left Category Rail -->
    <aside class="w-[164px] bg-[var(--ddt-bg-app)] border-r border-[var(--ddt-border)] py-2.5 px-2 flex flex-col justify-between shrink-0">
      <div class="space-y-0.5">
        <button
          v-for="item in NAV_ITEMS"
          :key="item.key"
          type="button"
          class="w-full h-[32px] px-2.5 rounded-[var(--ddt-radius-md)] flex items-center gap-2 text-left transition cursor-pointer"
          :class="
            activeTab === item.key
              ? 'bg-[var(--ddt-bg-active)] text-[var(--ddt-text-on-active)] font-semibold'
              : 'text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
          "
          @click="selectTab(item.key)"
        >
          <Icon :name="item.icon" :size="14" :class="activeTab === item.key ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-muted)]'" />
          <span>{{ item.label }}</span>
        </button>
      </div>

      <div class="px-2 pt-2 border-t border-[var(--ddt-border)] text-[11px] text-[var(--ddt-text-muted)]">
        {{ edition.appName }} 设置中心
      </div>
    </aside>

    <!-- Right Configuration Content -->
    <main class="flex-1 min-w-0 h-full overflow-y-auto thin-scroll p-5">
      <!-- ==================== 1. 常规与画面 ==================== -->
      <div v-if="activeTab === 'general'" class="max-w-[480px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">常规与画面</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">调整游戏渲染画质、字体清晰度与默认窗口布局</p>
        </div>

        <!-- Flash Quality -->
        <section class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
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
                (prefs?.flash_quality || 'best') === q.key
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              :title="q.desc"
              @click="patchPref({ flash_quality: q.key })"
            >
              {{ q.label }}
            </button>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)]">
            <template v-if="prefs?.background_capture">
              当前已开启「后台画面保活」，后台账号将保持当前画质并持续渲染。
            </template>
            <template v-else>
              多开挂机在后台的非活跃账号会自动降为「低画质」以节省 CPU 资源，切回前台瞬间恢复。
            </template>
          </p>
        </section>

        <!-- Background Sync Mode -->
        <section class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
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
        </section>

        <!-- Background Capture / Keep-Alive (Live Hot-Switch) -->
        <section class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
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

        <!-- Live Stream Window Capture (Douyin Live Companion / OBS) -->
        <section class="space-y-2.5 pb-4 border-b border-[var(--ddt-border)]">
          <label
            class="flex items-center justify-between gap-3"
            :class="liveCapture && !liveCapture.supported ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer'"
          >
            <div>
              <div class="flex items-center gap-1.5 flex-wrap">
                <span class="font-medium text-[var(--ddt-text-primary)]">直播 / 录屏窗口采集（抖音伴侣 / OBS）</span>
                <span
                  v-if="liveCapture && !liveCapture.supported"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-muted)]"
                >
                  系统不支持
                </span>
                <span
                  v-else-if="prefs?.live_capture_enabled && liveCapture?.running"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                >
                  实时输出中
                </span>
                <span
                  v-else-if="prefs?.live_capture_enabled"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  画布就绪
                </span>
                <span v-else class="text-[11px] text-[var(--ddt-accent)] font-normal">贴背隐身 · 固定画幅 · 带鼠标</span>
              </div>
              <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                在后台独立进程维护固定 5:3 纯净窗口「直播画布」（自动藏在主窗口正后方不打扰），缩放主窗口不影响采集大小，自带鼠标且不介入游戏输入。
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
                  ($event.target as HTMLInputElement).checked ? '已开启直播窗口采集画布' : '已关闭直播窗口采集'
                )
              "
            />
          </label>

          <p
            v-if="liveCapture && !liveCapture.supported"
            class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-md)] px-2.5 py-1.5"
          >
            当前 Windows 版本不支持 Windows Graphics Capture，需升级至 Windows 10 1903 及以上版本。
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
              v-if="liveCapture && !liveCapture.borderless"
              class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2 py-1"
            >
              当前 Win10 版本低于 21H1，采集时系统可能在游戏窗周围显示黄色边框（Win10 21H1+ / Win11 自动隐藏）。
            </p>
            <p
              v-if="liveCapture?.last_error"
              class="text-[11px] text-[var(--ddt-danger-text)] bg-[var(--ddt-danger-bg)] border border-[var(--ddt-danger-border)] rounded-[var(--ddt-radius-sm)] px-2 py-1 break-all"
            >
              {{ liveCapture.last_error }}
            </p>

            <!-- Usage Guide for Douyin Live Companion & OBS -->
            <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] p-2.5 space-y-1 text-[11px]">
              <div class="font-medium text-[var(--ddt-text-primary)]">抖音直播伴侣 / OBS 窗口采集说明</div>
              <ol class="list-decimal pl-4 space-y-1 text-[var(--ddt-text-secondary)] leading-relaxed">
                <li>
                  打开抖音直播伴侣「添加素材 → 窗口」或 OBS「来源 → 窗口采集」，选择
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
                  class="flex-1 min-w-0 h-7 px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-input)] text-[12px] text-[var(--ddt-text-primary)] outline-none focus:border-[var(--ddt-accent)]"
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

            <!-- Cursor & Main-Window Fallback Options -->
            <div class="pt-2 border-t border-[var(--ddt-border)] space-y-2.5">
              <label class="flex items-center justify-between gap-3 cursor-pointer">
                <div>
                  <div class="text-[12px] font-medium text-[var(--ddt-text-primary)]">
                    在直播画布中绘制鼠标指针
                  </div>
                  <p class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                    以 60Hz 同步绘制游戏内鼠标指针（自动跟随缩放坐标，锁定大号切去玩小号时自动隐藏防止串光）。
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

              <label class="flex items-center justify-between gap-3 cursor-pointer">
                <div>
                  <div class="text-[12px] font-medium text-[var(--ddt-text-primary)]">
                    同时同步到主窗口底板（备用）
                  </div>
                  <p class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                    额外向 DDT Hub 主窗口底板同步画面；使用「直播画布」时建议保持关闭以省资源。
                  </p>
                </div>
                <input
                  type="checkbox"
                  class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
                  :checked="prefs?.live_capture_backdrop ?? false"
                  @change="
                    patchPref(
                      { live_capture_backdrop: ($event.target as HTMLInputElement).checked },
                      ($event.target as HTMLInputElement).checked ? '已开启主窗口底板备用同步' : '已关闭主窗口底板备用同步'
                    )
                  "
                />
              </label>
            </div>
          </div>
        </section>

        <!-- Font Enhance -->
        <section class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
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
              <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">微软雅黑 UI 平滑抗锯齿，文字清晰</div>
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
              <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">保持原始点阵宋体，兼容图色脚本</div>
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
        <section class="space-y-3">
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

          <div class="pt-3 border-t border-[var(--ddt-border)] space-y-2">
            <div class="flex items-center justify-between">
              <div>
                <div class="font-medium text-[var(--ddt-text-primary)]">未登录账号时的主页样式</div>
                <div class="text-[11px] text-[var(--ddt-text-muted)]">决定启动软件或关闭全部已登录账号后主窗口的展示形态</div>
              </div>
              <span class="text-[11px] text-[var(--ddt-accent)] shrink-0">实时热切生效</span>
            </div>
            <div class="grid grid-cols-2 gap-2">
              <button
                type="button"
                class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
                :class="
                  (prefs?.home_layout || 'launchpad') === 'launchpad'
                    ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                    : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                "
                @click="patchPref({ home_layout: 'launchpad' }, '已切换为「网格主页」')"
              >
                <div class="font-medium flex items-center justify-between">
                  <span>网格主页（默认）</span>
                  <Icon v-if="(prefs?.home_layout || 'launchpad') === 'launchpad'" name="check" :size="13" class="text-[var(--ddt-accent)]" />
                </div>
                <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">全窗口卡片网格展示全部分组，便于多号检索与批量操作</div>
              </button>

              <button
                type="button"
                class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
                :class="
                  prefs?.home_layout === 'sidebar'
                    ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                    : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                "
                @click="patchPref({ home_layout: 'sidebar' }, '已切换为「经典侧栏列表」')"
              >
                <div class="font-medium flex items-center justify-between">
                  <span>经典侧栏列表</span>
                  <Icon v-if="prefs?.home_layout === 'sidebar'" name="check" :size="13" class="text-[var(--ddt-accent)]" />
                </div>
                <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">始终保持左侧账号列表，未登录时右侧为空白画布（无 Flash 窗口）</div>
              </button>
            </div>
          </div>

          <div class="pt-2 border-t border-[var(--ddt-border)] space-y-3">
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
        <section class="space-y-3 pt-4 border-t border-[var(--ddt-border)]">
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
      </div>

      <!-- ==================== 1a. 功能模块 ==================== -->
      <ModulesSettingsTab
        v-else-if="activeTab === 'modules'"
        :state="state"
        @notify="notify"
        @select-tab="selectTab"
      />

      <!-- ==================== 1b. 外观与主题 ==================== -->
      <ThemeSettingsTab v-else-if="activeTab === 'appearance'" :state="state" @notify="notify" />

      <!-- ==================== 2. 测量辅助 ==================== -->
      <div v-else-if="activeTab === 'measure'" class="max-w-[480px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">测量辅助（屏距标尺与辅助线）</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">严格对齐游戏实际 5:3 渲染区域，辅助高抛/半抛/65度精确测距与高差判定</p>
        </div>

        <section class="space-y-3.5 pb-4 border-b border-[var(--ddt-border)]">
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

          <component :is="edition.MeasureExtra" v-if="edition.MeasureExtra" :state="state" @notify="notify" />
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
        <section class="space-y-3.5 pt-4 border-t border-[var(--ddt-border)]">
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

        <section class="space-y-3 pt-4 border-t border-[var(--ddt-border)]">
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

        <StreamerSettingsSection :state="state" @patch="patchPref" />
      </div>

      <!-- ==================== 3. 快捷键 ==================== -->
      <div v-else-if="activeTab === 'hotkeys'" class="max-w-[490px] space-y-5">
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
          </div>
        </div>
      </div>

      <!-- ==================== Extra Settings Tab ==================== -->
      <component
        :is="edition.SettingsExtraTab"
        v-else-if="edition.SettingsExtraTab && edition.extraSettingsTabs.some((t) => t.key === activeTab)"
        :state="state"
        :active="true"
        @notify="notify"
      />

      <!-- ==================== 存储与运维 ==================== -->
      <div v-else-if="activeTab === 'runtime'" class="max-w-[480px] space-y-5">
        <div>
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">存储与运维</h2>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">{{ edition.runtimeSubtitle }}</p>
        </div>

        <!-- Troubleshooting & Environment Diagnostics -->
        <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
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
        </section>

        <!-- Version Card -->
        <component :is="edition.SettingsVersionCard" v-if="edition.SettingsVersionCard" :state="state" @notify="notify" />
        <section v-else class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <span class="font-medium text-[var(--ddt-text-primary)]">客户端版本</span>
            <span class="px-1.5 py-0.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[11px] text-[var(--ddt-accent)]">
              v{{ state?.app_version || '0.7.2' }}
            </span>
            <span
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
          <span class="text-[11px] text-[var(--ddt-text-muted)]">开源本地版</span>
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
          <div class="text-[10px] text-[var(--ddt-text-muted)]">
            提示：在程序同级目录新建 <span class="font-mono">ddthub-data</span> 文件夹或 <span class="font-mono">.portable</span> 文件即可启用便携模式。
          </div>
        </section>

        <!-- Flash Cache -->
        <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)]">清理 Flash 本地缓存</div>
            <div class="text-[11px] text-[var(--ddt-text-muted)]">安全清理本机 Flash 本地存储缓存（解决白屏或资源卡加载）</div>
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
                      ? 'bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] border-[var(--ddt-info-border)]'
                      : 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                    : 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border-[var(--ddt-warn-border)]'
                "
              >
                {{ ocxSourceBadge }}
              </span>
              <button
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

          <div v-if="(state?.runtime.candidates?.length || 0) > 0" class="space-y-1">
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
          <div v-else class="text-[11px] text-[var(--ddt-warn-text)] leading-relaxed">
            未检测到可用的 64 位 Flash 控件。可先在本机安装系统级 Flash 后点击「重新检测」，或手动导入本地 64 位 *.ocx 文件。
          </div>

          <div
            v-if="state?.runtime.ocx_source === 'system'"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-info-bg)] border border-[var(--ddt-info-border)] text-[var(--ddt-info-text)] text-[11px] leading-relaxed"
          >
            当前正在使用本机系统级 Flash。若进服画面只显示感叹号图标，说明系统安装的是已停更的海外旧版，请更换国内维护版或导入其他本地 Flash 控件。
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

          <div class="flex items-center flex-wrap gap-2 pt-1">
            <component
              :is="edition.RuntimeSetupAction"
              v-if="edition.RuntimeSetupAction && !state?.runtime.has_builtin_ocx"
              v-model:busy="busyOCX"
              :has-system="state?.runtime.has_system_ocx"
              @notify="notify"
            />
            <button
              type="button"
              :disabled="busyOCX"
              class="px-3 py-1.5 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] disabled:opacity-50 cursor-pointer"
              @click="onPickOCXDialog"
            >
              选择本地 Flash 控件 (.ocx)...
            </button>
            <button
              type="button"
              class="px-2.5 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] cursor-pointer"
              @click="showManualOCX = !showManualOCX"
            >
              手动输入路径
            </button>
          </div>

          <form v-if="showManualOCX" class="flex gap-1.5 pt-1" @submit.prevent="onManualImportOCX">
            <input
              v-model="manualOCXPath"
              type="text"
              required
              placeholder="C:\...\Flash64_*.ocx"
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
