<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import Icon from './components/Icon.vue'
import TeamSessionActions from './components/TeamSessionActions.vue'
import TeamEditor from './components/TeamEditor.vue'
import TeamWindowMenu from './components/TeamWindowMenu.vue'
import { accountActions } from './utils/accountActions'
import { STREAMER_ENABLED, StreamerSidebarButton, streamerWorkbenchModules } from './edition/streamer'
import SpeedControl from './components/SpeedControl.vue'
import PowerTable from './components/PowerTable.vue'
import TangoImportPanel from './components/TangoImportPanel.vue'
import ChannelImportPanel from './components/ChannelImportPanel.vue'
import DataDirCleanupModal from './components/DataDirCleanupModal.vue'
import { api } from './api'
import { edition } from './edition'
import { isLaunchpadLayout, syncAppTheme } from './theme/engine'
import type {
  AccountOnlineStatusResult,
  AccountView,
  AppState,
  ChannelOption,
  ClassicServerOption,
  FlashQuality,
  Group,
  NativePopupMenuItem,
  SessionView,
  Team,
  WindowAction,
} from './types'
import { accountLabel, buildFourCharStamp } from './utils/stamp'
import { parseBatchAccounts, parseQuickAccount } from './utils/parseAccount'
import { formatSpeedChip } from './utils/speed'
import {
  buildModuleVisibilityPatch,
  isCoreModuleVisible,
  isWorkbenchModuleVisible,
  resolveAllWorkbenchModules,
  type WorkbenchModuleDef,
} from './utils/workbenchModules'
import { useDragReorder } from './composables/useDragReorder'
import { useStateStream } from './composables/useStateStream'

const SAFE_LAUNCH_GROUP_LIMIT = 8
const LAST_MULTI_LAUNCH_STORAGE_KEY = 'ddt_last_multi_launch'
const EMPTY_ACCOUNTS: AccountView[] = []

function loadLastSquadIds(): string[] {
  try {
    const raw = window.localStorage.getItem(LAST_MULTI_LAUNCH_STORAGE_KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const seen = new Set<string>()
    const out: string[] = []
    for (const item of parsed) {
      if (typeof item === 'string' && item && !seen.has(item)) {
        seen.add(item)
        out.push(item)
        if (out.length >= 16) break
      }
    }
    return out
  } catch {
    return []
  }
}

const state = ref<AppState | null>(null)
const catalogGroups = shallowRef<Group[]>([])
const catalogAccounts = shallowRef<AccountView[]>([])
const teams = shallowRef<Team[]>([])
const catalogRev = ref(0)

const showSearch = ref(false)
const searchQuery = ref('')
const debouncedSearch = ref('')
let searchDebounceTimer: number | undefined

const catalogViews = [{ id: 'all', label: '全部账号' }, { id: 'teams', label: '分组' }] as const
const showingTeams = computed(() => prefs.value?.account_view_mode === 'teams')
const teamEditor = ref<{ editing?: Team; initialIds: string[] } | null>(null)
const windowMenu = ref<{ accountIds: string[]; team?: Team; x: number; y: number; allWindows?: boolean } | null>(null)
const launchpadViewMode = ref<'cards' | 'compact'>(
  (() => {
    try {
      return window.localStorage.getItem('ddt_launchpad_view') === 'compact' ? 'compact' : 'cards'
    } catch {
      return 'cards'
    }
  })()
)
const toastText = ref('')
const toastErr = ref(false)
let toastTimer: number | undefined

// Modal / inline drawer form state (CRUD, unified import & optional extension drawer)
type DrawerMode =
  | 'none'
  | 'group-create'
  | 'group-edit'
  | 'account-create'
  | 'account-edit'
  | 'batch-import'
  | 'ext'
const drawer = ref<DrawerMode>('none')
const batchImportTab = ref<'text' | 'tango' | 'channel'>('text')
const submitting = ref(false)
const tangoBusy = ref(false)
const showPwd = ref(false)
const showSecPwd = ref(false)
const copiedSecKey = ref('')
let copiedSecTimer: number | undefined

// Safe-guard confirmation modal when launching a large group or large multi-select batch (> SAFE_LAUNCH_GROUP_LIMIT accounts)
const launchGroupConfirm = ref<{ group: Group; pendingCount: number } | null>(null)
const launchBatchConfirm = ref<{ accountIds: string[]; pendingCount: number; focusFirst: boolean; teamId?: string } | null>(null)

// Ephemeral in-memory role online status snapshots and pre-login anti-kick confirmation prompt
const roleStatusMap = ref<Record<string, AccountOnlineStatusResult>>({})
const roleStatusCheckingIds = ref<Record<string, boolean>>({})
const guardPassedSessions = ref<
  Record<string, { at: number; checkedAt: string; cached?: boolean; seenSession: boolean }>
>({})
const onlineGuardPrompt = ref<{
  teamId?: string
  account: AccountView
  serverLabel: string
  result: AccountOnlineStatusResult
  focus: boolean
  uncertain: boolean
} | null>(null)

const groupForm = ref({ id: '', name: '', channel: '7road_classic', server_key: 'classic_4' })
const accForm = ref({
  id: '',
  group_id: '',
  channel: '7road_classic',
  server_key: 'classic_4',
  username: '',
  password: '',
  remark: '',
  has_password: false,
  clear_password: false,
  secondary_password: '',
  has_secondary_password: false,
  clear_secondary_password: false,
})
const batchForm = ref({ group_id: '', channel: '7road_classic', server_key: 'classic_4', raw_text: '' })
const quickPasteText = ref('')
const quickParseHint = ref('')
const quickParseErr = ref(false)

// Selected account row in Explorer (single-click highlights only; double-click or ▶ launches)
// Multi-select supports explicit ☑ toggle mode AND invisible Ctrl/Shift Explorer shortcuts.
const selectedAccountId = ref('')
const selectedSectionId = ref('')
const multiSelectMode = ref(false)
const selectedAccountIds = ref<string[]>([])
const selectionAnchorId = ref('')
const anchorSectionId = ref('')
const batchLaunching = ref(false)
const lastSquadIds = ref<string[]>(loadLastSquadIds())
const explorerRef = ref<HTMLElement | null>(null)
const sessionsRef = ref<HTMLElement | null>(null)
const launchpadSearchRef = ref<HTMLInputElement | null>(null)
const sidebarSearchRef = ref<HTMLInputElement | null>(null)

// Virtual scrolling metrics for both Launchpad workbench and Sidebar account tree
const explorerScrollTop = ref(0)
const explorerViewportH = ref(600)
const explorerViewportW = ref(1100)
let explorerResizeObs: ResizeObserver | null = null
let explorerScrollRaf: number | undefined

// Account & Session right-click context menu state
const ctxMenu = ref<{
  visible: boolean
  x: number
  y: number
  account: AccountView | null
  sectionId: string
  isMulti: boolean
  confirmDelete: boolean
}>({
  visible: false,
  x: 0,
  y: 0,
  account: null,
  sectionId: '',
  isMulti: false,
  confirmDelete: false,
})

const sessCtxMenu = ref<{
  visible: boolean
  x: number
  y: number
  compact: boolean
  session: SessionView | null
}>({
  visible: false,
  x: 0,
  y: 0,
  compact: false,
  session: null,
})

const footerCtxMenu = ref<{
  visible: boolean
  x: number
  y: number
  width: number
}>({
  visible: false,
  x: 0,
  y: 0,
  width: 176,
})

// Two-click inline delete confirmation
const confirmDeleteKey = ref('')
let confirmTimer: number | undefined

// Responsive width observer for hiding/showing secondary username hints
const rootWidth = ref(244)
const immediateCollapsed = ref<boolean | null>(null)
let immediateCollapsedTimer: number | undefined
const draggingH = ref(false)
const localPaneHeight = ref(164)

function syncSidebarCollapsedImmediate(collapsed: boolean) {
  immediateCollapsed.value = collapsed
  window.clearTimeout(immediateCollapsedTimer)
  immediateCollapsedTimer = window.setTimeout(() => {
    immediateCollapsed.value = null
    immediateCollapsedTimer = undefined
  }, 400)
}

// On-demand local clock (250ms) active ONLY when a background session is awaiting turn action
const nowMs = ref(Date.now())
let turnClockTimer: number | undefined

// Theme 10s preview countdown & emergency rollback
const previewRemainSec = ref(0)
let previewCountdownTimer: number | undefined
let lastPreviewRev = 0

function notify(msg: string, isErr = false) {
  toastText.value = msg
  toastErr.value = isErr
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastText.value = ''
  }, isErr ? 5000 : 2000)
}

function closeContextMenu() {
  windowMenu.value = null
  if (ctxMenu.value.visible) {
    ctxMenu.value.visible = false
    ctxMenu.value.confirmDelete = false
  }
  if (sessCtxMenu.value.visible) {
    sessCtxMenu.value.visible = false
  }
  if (footerCtxMenu.value.visible) {
    footerCtxMenu.value.visible = false
  }
}

let startupReported = false
function applyIncomingState(next: AppState) {
  if (!next.catalog_unchanged) {
    catalogGroups.value = next.groups || []
    catalogAccounts.value = next.accounts || []
    teams.value = next.teams || []
    catalogRev.value = next.catalog_rev || 0
  }
  if (immediateCollapsed.value !== null && next.preferences?.sidebar_collapsed === immediateCollapsed.value) {
    immediateCollapsed.value = null
    window.clearTimeout(immediateCollapsedTimer)
    immediateCollapsedTimer = undefined
  }
  state.value = next.catalog_unchanged
    ? { ...next, groups: catalogGroups.value, accounts: catalogAccounts.value, teams: teams.value }
    : next
  if (!startupReported && !next.catalog_unchanged && next.preferences) {
    // Let Vue commit the account list first. A hidden WebView may not get animation frames.
    void nextTick(() => {
      if (startupReported || !document.querySelector('#app')?.firstElementChild) return
      const host = window as Window & { chrome?: { webview?: { postMessage: (v: string) => void } } }
      host.chrome?.webview?.postMessage('ddthub:workbench-ready')
      startupReported = true
    })
  }
  if (!draggingH.value && next.preferences?.active_pane_height) {
    localPaneHeight.value = next.preferences.active_pane_height
  }
}

function isSessionNotFoundError(err: unknown): boolean {
  const msg = err instanceof Error ? err.message : String(err || '')
  return msg.includes('会话不存在') || msg.toLowerCase().includes('session not found') || msg.includes('不存在或已退出')
}

let sessionSyncVerifyTimer: number | undefined

function scheduleSessionSyncVerify(isStillStale: () => boolean) {
  window.clearTimeout(sessionSyncVerifyTimer)
  sessionSyncVerifyTimer = window.setTimeout(() => {
    sessionSyncVerifyTimer = undefined
    if (isStillStale()) {
      void stateStream.syncNow({ forceReconnect: true })
    }
  }, 350)
}

const stateStream = useStateStream({
  url: '/api/events?delta=1',
  disconnectWhenHidden: false,
  onState: applyIncomingState,
  onInitialState: (s) => {
    localPaneHeight.value = s.preferences.active_pane_height || 164
    const initLaunchpad = isLaunchpadLayout(s)
    const viewName =
      initLaunchpad
        ? 'launchpad'
        : s.preferences.sidebar_collapsed || rootWidth.value < 100
          ? 'sidebar_collapsed'
          : 'sidebar_expanded'
    edition.trackPV(viewName)
  },
})

function setLaunchpadViewMode(mode: 'cards' | 'compact') {
  launchpadViewMode.value = mode
  try {
    window.localStorage.setItem('ddt_launchpad_view', mode)
  } catch {
    // ignore
  }
}

watch(searchQuery, (val) => {
  window.clearTimeout(searchDebounceTimer)
  const trimmed = val.trim()
  if (!trimmed) {
    debouncedSearch.value = ''
    return
  }
  searchDebounceTimer = window.setTimeout(() => {
    debouncedSearch.value = trimmed
  }, 100)
})

function onExplorerScroll(ev: Event) {
  closeContextMenu()
  const el = ev.target as HTMLElement
  if (explorerScrollRaf !== undefined) return
  explorerScrollRaf = window.requestAnimationFrame(() => {
    explorerScrollRaf = undefined
    explorerScrollTop.value = el.scrollTop
  })
}

watch(
  explorerRef,
  (el) => {
    explorerResizeObs?.disconnect()
    explorerResizeObs = null
    if (!el) return
    explorerViewportH.value = el.clientHeight || 600
    explorerViewportW.value = el.clientWidth || 1100
    explorerScrollTop.value = el.scrollTop || 0
    explorerResizeObs = new ResizeObserver(() => {
      if (!explorerRef.value) return
      explorerViewportH.value = explorerRef.value.clientHeight || 600
      explorerViewportW.value = explorerRef.value.clientWidth || 1100
    })
    explorerResizeObs.observe(el)
  },
  { flush: 'post' }
)

function updateRootWidth() {
  rootWidth.value = window.innerWidth
  closeContextMenu()
}

function focusSidebarSearch(input: HTMLInputElement | null) {
  input?.focus()
  input?.select()
}

// Expanding the account section may arrive via SSE after the click.
watch(sidebarSearchRef, focusSidebarSearch, { flush: 'post' })

function toggleSidebarSearch() {
  if (sidebarSearchRef.value) {
    showSearch.value = false
    return
  }
  void focusAccountSearch()
}

async function focusAccountSearch() {
  if (teamEditor.value) return
  if (drawer.value !== 'none') return
  closeContextMenu()
  if (isLaunchpad.value) {
    await nextTick()
    launchpadSearchRef.value?.focus()
    launchpadSearchRef.value?.select()
    return
  }
  if (isCollapsed.value) {
    try {
      await api.updatePreferences({ sidebar_collapsed: false })
    } catch {
      // ignore
    }
  }
  if (!secExplorerOpen.value) {
    try {
      await api.updatePreferences({ sec_explorer_open: true })
    } catch {
      // ignore
    }
  }
  if (sidebarSearchRef.value) focusSidebarSearch(sidebarSearchRef.value)
  else showSearch.value = true
}

function onGlobalKeydown(ev: KeyboardEvent) {
  if (teamEditor.value || windowMenu.value) {
    if (ev.key === 'Escape') {
      teamEditor.value = null
      closeContextMenu()
    }
    return
  }
  if (ev.ctrlKey && ev.altKey && ev.shiftKey && ev.key.toLowerCase() === 'r') {
    ev.preventDefault()
    void api.resetTheme().then(() => notify('已通过急救快捷键恢复默认浅色主题')).catch(() => {})
    return
  }
  if (ev.ctrlKey && !ev.altKey && !ev.shiftKey && ev.key.toLowerCase() === 'f') {
    ev.preventDefault()
    void focusAccountSearch()
    return
  }
  if (ev.ctrlKey && !ev.altKey && !ev.shiftKey && ev.key.toLowerCase() === 'a') {
    const tag = (ev.target as HTMLElement | null)?.tagName
    const editable = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT'
    if (!editable && drawer.value === 'none' && multiSelectMode.value && flatVisibleAccounts.value.length > 0) {
      ev.preventDefault()
      selectedAccountIds.value = [...new Set(flatVisibleAccounts.value.map((a) => a.id))]
      return
    }
  }
  if (ev.key === 'Escape') {
    if (onlineGuardPrompt.value) {
      onlineGuardPrompt.value = null
      return
    }
    if (launchGroupConfirm.value) {
      launchGroupConfirm.value = null
      return
    }
    if (launchBatchConfirm.value) {
      launchBatchConfirm.value = null
      return
    }
    if (ctxMenu.value.visible || sessCtxMenu.value.visible || footerCtxMenu.value.visible) {
      closeContextMenu()
      return
    }
    if (drawer.value !== 'none' && !submitting.value && !tangoBusy.value) {
      drawer.value = 'none'
      return
    }
    if (multiSelectMode.value || selectedAccountIds.value.length > 0) {
      clearMultiSelect()
      return
    }
    if (!isLaunchpad.value && showSearch.value) {
      searchQuery.value = ''
      showSearch.value = false
      return
    }
    if (isLaunchpad.value && searchQuery.value) {
      searchQuery.value = ''
    }
  }
}

function onMenuOpenCreateAccount() {
  void openCreateAccount().catch(() => {})
}

function onMenuOpenBatchImport() {
  void openBatchImport().catch(() => {})
}

onMounted(async () => {
  updateRootWidth()
  ;(window as Window & { __ddtSyncSidebarCollapsed?: (c: boolean) => void }).__ddtSyncSidebarCollapsed =
    syncSidebarCollapsedImmediate
  window.addEventListener('resize', updateRootWidth)
  window.addEventListener('click', closeContextMenu)
  window.addEventListener('keydown', onGlobalKeydown)
  window.addEventListener('ddt:focus-search', focusAccountSearch)
  window.addEventListener('ddt:open-create-account', onMenuOpenCreateAccount)
  window.addEventListener('ddt:open-batch-import', onMenuOpenBatchImport)
  await stateStream.start()
})

onBeforeUnmount(() => {
  delete (window as Window & { __ddtSyncSidebarCollapsed?: (c: boolean) => void }).__ddtSyncSidebarCollapsed
  window.clearTimeout(immediateCollapsedTimer)
  window.clearTimeout(sessionSyncVerifyTimer)
  window.removeEventListener('resize', updateRootWidth)
  window.removeEventListener('click', closeContextMenu)
  window.removeEventListener('keydown', onGlobalKeydown)
  window.removeEventListener('ddt:focus-search', focusAccountSearch)
  window.removeEventListener('ddt:open-create-account', onMenuOpenCreateAccount)
  window.removeEventListener('ddt:open-batch-import', onMenuOpenBatchImport)
  window.clearInterval(turnClockTimer)
  window.clearInterval(previewCountdownTimer)
  window.clearTimeout(searchDebounceTimer)
  window.clearTimeout(copiedSecTimer)
  explorerResizeObs?.disconnect()
  if (explorerScrollRaf !== undefined) window.cancelAnimationFrame(explorerScrollRaf)
  stateStream.stop()
})

watch(
  () => state.value,
  (next) => {
    void syncAppTheme(next, { allowCustomCSS: true, allowWallpaper: true })
    const th = next?.theme
    if (th?.previewing) {
      if (th.revision !== lastPreviewRev) {
        lastPreviewRev = th.revision
        previewRemainSec.value = 10
        window.clearInterval(previewCountdownTimer)
        previewCountdownTimer = window.setInterval(() => {
          if (previewRemainSec.value > 1) {
            previewRemainSec.value--
          } else {
            previewRemainSec.value = 0
            window.clearInterval(previewCountdownTimer)
            previewCountdownTimer = undefined
            void api.cancelThemePreview().catch(() => {})
          }
        }, 1000)
      }
    } else {
      lastPreviewRev = th?.revision || 0
      previewRemainSec.value = 0
      window.clearInterval(previewCountdownTimer)
      previewCountdownTimer = undefined
    }
  },
  { immediate: true }
)

async function onConfirmThemePreview() {
  try {
    await api.confirmThemePreview()
    notify('已保存当前主题样式')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onCancelThemePreview() {
  try {
    await api.cancelThemePreview()
    notify('已还原回原主题')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')
const prefs = computed(() => state.value?.preferences)
const secActiveOpen = computed(() => prefs.value?.sec_active_open ?? true)
const secExplorerOpen = computed(() => prefs.value?.sec_explorer_open ?? true)
const allWorkbenchModules = computed<WorkbenchModuleDef[]>(() =>
  resolveAllWorkbenchModules(edition.extraWorkbenchModules, streamerWorkbenchModules).filter(
    (m) => !isMacOS || m.id !== 'speed'
  )
)
const showSpeedModule = computed(() => !isMacOS && isCoreModuleVisible(prefs.value, 'speed'))
const showPowerTableModule = computed(() => isCoreModuleVisible(prefs.value, 'power_table'))
const showLabyrinthModule = computed(() => isCoreModuleVisible(prefs.value, 'labyrinth'))
const showFlashQualityModule = computed(() => isCoreModuleVisible(prefs.value, 'flash_quality'))
const showWindowPresetModule = computed(() => isCoreModuleVisible(prefs.value, 'window_preset'))
const hasAnyVisibleSidebarFooterTool = computed(() =>
  allWorkbenchModules.value.some(
    (mod) => mod.group === 'toolbar' && isWorkbenchModuleVisible(prefs.value, mod)
  )
)
const isLaunchpad = computed(() => {
  if (!state.value) return rootWidth.value > 450
  return isLaunchpadLayout(state.value)
})
const isCollapsed = computed(() => {
  if (!state.value || isLaunchpad.value) return false
  if (immediateCollapsed.value !== null) return immediateCollapsed.value
  return state.value.preferences.sidebar_collapsed || rootWidth.value < 100
})

watch([isLaunchpad, isCollapsed], ([launchpad, collapsed], [prevLaunchpad, prevCollapsed]) => {
  if (!state.value) return
  if (launchpad !== prevLaunchpad || collapsed !== prevCollapsed) {
    closeContextMenu()
    edition.trackPV(launchpad ? 'launchpad' : collapsed ? 'sidebar_collapsed' : 'sidebar_expanded')
  }
})

watch(drawer, (next) => {
  if (next !== 'none') {
    edition.trackPV(`drawer_${next.replace(/-/g, '_')}`)
  }
})
const showSubDetail = computed(() => rootWidth.value >= 235)

const FALLBACK_4399_SERVERS: ClassicServerOption[] = [
  {
    key: '4399_s1',
    name: '【1-2服】初心启航',
    short_name: '4399 1-2服',
    endpoint_id: 'S1',
    play_url: 'https://web.4399.com/stat/togame.php?target=ddts&server_id=S1',
  },
  {
    key: '4399_s3',
    name: '【3服】弹王争霸',
    short_name: '4399 3服',
    endpoint_id: 'S3',
    play_url: 'https://web.4399.com/stat/togame.php?target=ddts&server_id=S3',
  },
]

const FALLBACK_CHANNELS: ChannelOption[] = edition.buildFallbackChannels(FALLBACK_4399_SERVERS)

const servers = computed(() => state.value?.servers || [])
const channels = computed<ChannelOption[]>(() =>
  state.value?.channels && state.value.channels.length > 0 ? state.value.channels : FALLBACK_CHANNELS
)
const groups = computed(() => catalogGroups.value)
const accounts = computed(() => catalogAccounts.value)
const sessions = computed(() => state.value?.sessions || [])
const activeSessionId = computed(() => state.value?.active_session_id || '')
const activeSession = computed(() => sessions.value.find((s) => s.id === activeSessionId.value) || null)
const liveCapture = computed(() => state.value?.live_capture || null)
const liveCanvasEnabled = computed(() => Boolean(prefs.value?.live_capture_enabled))
const turnAlertEnabled = computed(() => prefs.value?.turn_alert_enabled ?? true)
const chatAlertEnabled = computed(() => !isLaunchpad.value && (prefs.value?.chat_alert_enabled ?? true))

function sessionUnreadChatCount(s: SessionView): number {
  if (!chatAlertEnabled.value || s.detached || s.active) return 0
  return Math.max(0, s.unread_chat_count || 0)
}

const totalUnreadChats = computed(() => {
  if (!chatAlertEnabled.value) return 0
  return sessions.value.reduce((total, s) => total + sessionUnreadChatCount(s), 0)
})

let chatAnchorTimer: number | undefined
let chatHoverLeaveTimer: number | undefined
let lastChatHoverSent = ''

function reportChatAnchorsNow() {
  if (isMacOS || isLaunchpad.value) return
  const collapsed = isCollapsed.value
  const selector = collapsed ? '[data-rail-session-id]' : '[data-session-id]'
  const nodes = document.querySelectorAll<HTMLElement>(selector)
  const anchors: { session_id: string; top_dip: number; height_dip: number }[] = []
  nodes.forEach((el) => {
    const sid = collapsed ? el.dataset.railSessionId : el.dataset.sessionId
    if (!sid) return
    const r = el.getBoundingClientRect()
    if (r.height <= 0) return
    anchors.push({
      session_id: sid,
      top_dip: Math.max(0, Math.round(r.top)),
      height_dip: Math.round(r.height),
    })
  })
  void api.updateChatAnchors(collapsed, anchors).catch(() => {})
}

function scheduleChatAnchorSync() {
  if (isMacOS || !chatAlertEnabled.value) return
  if (chatAnchorTimer) window.clearTimeout(chatAnchorTimer)
  chatAnchorTimer = window.setTimeout(() => {
    chatAnchorTimer = undefined
    reportChatAnchorsNow()
  }, 60)
}

function onChatRowEnter(s: SessionView) {
  if (isMacOS || sessionUnreadChatCount(s) <= 0) return
  if (chatHoverLeaveTimer) {
    window.clearTimeout(chatHoverLeaveTimer)
    chatHoverLeaveTimer = undefined
  }
  if (lastChatHoverSent !== s.id) {
    lastChatHoverSent = s.id
    void api.setChatHover(s.id, false).catch(() => {})
  }
}

function onChatRowLeave(s: SessionView) {
  if (isMacOS) return
  if (lastChatHoverSent === s.id) {
    if (chatHoverLeaveTimer) window.clearTimeout(chatHoverLeaveTimer)
    chatHoverLeaveTimer = window.setTimeout(() => {
      lastChatHoverSent = ''
      void api.setChatHover('', false).catch(() => {})
    }, 150)
  }
}

async function onClearAllUnreadChats() {
  try {
    await api.clearChatUnread('')
  } catch {
    // Ignore transient failure
  }
}

// O(1) lookup maps to eliminate linear scans across 1,000+ accounts
const groupById = computed(() => {
  const m = new Map<string, Group>()
  for (const g of groups.value) m.set(g.id, g)
  return m
})

const channelCredentialIndex = computed(() => {
  const m = new Map<string, { hasPassword: boolean; count: number }>()
  const gMap = groupById.value
  for (const a of accounts.value) {
    const g = gMap.get(a.group_id)
    const ch = g ? normalizeChannel(g.channel) : normalizeChannel(a.channel)
    const lu = a.username.trim().toLowerCase()
    if (!lu) continue
    const k = `${ch}\0${lu}`
    const cur = m.get(k)
    if (!cur) {
      m.set(k, { hasPassword: a.has_password, count: 1 })
    } else {
      cur.count++
      if (a.has_password) cur.hasPassword = true
    }
  }
  return m
})

const accFormReusesChannelPwd = computed(() => {
  if (drawer.value !== 'account-create') return false
  const u = accForm.value.username.trim().toLowerCase()
  if (!u) return false
  const ch = normalizeChannel(accForm.value.channel)
  return Boolean(channelCredentialIndex.value.get(`${ch}\0${u}`)?.hasPassword)
})

const accFormSharedOtherGroupCount = computed(() => {
  if (drawer.value !== 'account-edit') return 0
  const u = accForm.value.username.trim().toLowerCase()
  if (!u) return 0
  const ch = normalizeChannel(accForm.value.channel)
  const info = channelCredentialIndex.value.get(`${ch}\0${u}`)
  return info && info.count > 1 ? info.count - 1 : 0
})

function normalizeChannel(ch?: string): string {
  const s = (ch || '').trim().toLowerCase()
  return s || '7road_classic'
}

function channelMeta(ch?: string): ChannelOption {
  const id = normalizeChannel(ch)
  return channels.value.find((c) => c.id === id) || channels.value[0] || FALLBACK_CHANNELS[0]
}

function serversForChannel(ch?: string): ClassicServerOption[] {
  const id = normalizeChannel(ch)
  const meta = channelMeta(id)
  if (!meta.requires_server) return []
  if (meta.servers && meta.servers.length > 0) return meta.servers
  if (id === '7road_classic') return servers.value
  if (id === '4399_classic') return FALLBACK_4399_SERVERS
  return []
}

function findChannelServer(ch: string, serverKey: string): ClassicServerOption | undefined {
  const key = (serverKey || '').trim().toLowerCase()
  if (!key) return undefined
  return serversForChannel(ch).find((s) => s.key.toLowerCase() === key)
}

function defaultServerKeyForChannel(ch?: string): string {
  const id = normalizeChannel(ch)
  const meta = channelMeta(id)
  if (!meta.requires_server) return meta.default_server_key
  const list = serversForChannel(id)
  if (list.some((s) => s.key === meta.default_server_key)) {
    return meta.default_server_key
  }
  return list[0]?.key || meta.default_server_key
}

function isBrowserChannel(ch?: string): boolean {
  return channelMeta(ch).auth_mode === 'browser_login'
}

function channelBadgeClass(ch?: string, opts?: { border?: boolean; sidebar?: boolean }): string {
  const id = normalizeChannel(ch)
  if (id === 'qqgame_classic') {
    return opts?.border
      ? 'ddt-no-halo bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)] border border-[var(--ddt-badge-qq-border)]'
      : 'ddt-no-halo bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)]'
  }
  if (id === '4399_classic') {
    return opts?.border
      ? 'ddt-no-halo bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)] border border-[var(--ddt-badge-4399-border)]'
      : 'ddt-no-halo bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)]'
  }
  return opts?.border
    ? 'ddt-no-halo bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)] border border-[var(--ddt-badge-7road-border)]'
    : 'ddt-no-halo bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)]'
}

function channelSelectBtnClass(chId: string, selected: boolean): string {
  if (!selected) {
    return 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
  }
  if (chId === 'qqgame_classic') {
    return 'bg-[var(--ddt-badge-qq-bg)] border-[var(--ddt-badge-qq-border)] text-[var(--ddt-badge-qq-text)] font-medium'
  }
  if (chId === '4399_classic') {
    return 'bg-[var(--ddt-badge-4399-bg)] border-[var(--ddt-badge-4399-border)] text-[var(--ddt-badge-4399-text)] font-medium'
  }
  return 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
}

function browserStageLabel(ch?: string): string {
  const id = normalizeChannel(ch)
  return id === '4399_classic' || id === '7road_classic' ? '等待登录' : '登录/选服'
}

const EXTERNAL_SESSION_ERROR_CODES = new Set([
  'resolve_timeout',
  'login_timeout',
  'dns_failed',
  'connection_refused',
  'network_reset',
  'server_http_error',
  'resolve_http_error',
  'login_network_error',
  'resolve_failed',
  'edgeone_challenge',
  'password_rejected',
  'user_not_found',
  'login_rejected',
  'not_logged_in',
  'empty_credentials',
  'canceled',
  'worker_closed',
])

function shouldShowExportLogForSession(s: SessionView): boolean {
  if (!s.error_code) return true
  return !EXTERNAL_SESSION_ERROR_CODES.has(s.error_code)
}

function browserReloadLabel(ch?: string, stage?: string): string {
  const id = normalizeChannel(ch)
  if (id === '4399_classic' || (id === '7road_classic' && stage === 'browser_login')) return '刷新 / 重新进服'
  if (id === 'qqgame_classic') return '刷新 / 重新选服'
  return '重连刷新'
}

function groupChannel(g: Group): string {
  return normalizeChannel(g.channel)
}

function accountChannel(a: AccountView): string {
  if (a.channel) return normalizeChannel(a.channel)
  const g = groupById.value.get(a.group_id)
  return g ? groupChannel(g) : '7road_classic'
}

function groupBadgeText(g: Group): string {
  const ch = groupChannel(g)
  const meta = channelMeta(ch)
  if (meta.requires_server) {
    const srv = findChannelServer(ch, g.server_key)
    if (srv) return srv.short_name
    if (ch === '7road_classic') return serverShortMap.value[g.server_key] || g.server_key
    return g.server_key || meta.short_name
  }
  return meta.short_name || ch
}

function groupSidebarBadgeText(g: Group): string {
  const ch = groupChannel(g)
  const badge = groupBadgeText(g)
  if (ch === '4399_classic' && g.name.trim() === badge) {
    return '4399'
  }
  return badge
}

function groupFullLabel(g: Group): string {
  const ch = groupChannel(g)
  const meta = channelMeta(ch)
  if (meta.requires_server) {
    const srv = findChannelServer(ch, g.server_key)
    if (srv) return srv.name
    if (ch === '7road_classic') return servers.value.find((s) => s.key === g.server_key)?.name || serverShortMap.value[g.server_key] || g.server_key
    return g.server_key || meta.name
  }
  return meta.name
}

function groupLaunchpadTagText(g: Group): string {
  const ch = groupChannel(g)
  const meta = channelMeta(ch)
  if (ch === '4399_classic') {
    const srv = findChannelServer(ch, g.server_key)
    if (srv) {
      return g.name.includes('4399') ? srv.name : `4399 ${srv.name}`
    }
    return g.server_key || meta.name
  }
  return g.name === meta.name ? groupBadgeText(g) : meta.name
}

const groupChannelMeta = computed(() => channelMeta(groupForm.value.channel))
const accChannelMeta = computed(() => channelMeta(accForm.value.channel))
const batchChannelMeta = computed(() => channelMeta(batchForm.value.channel))

const groupChannelServers = computed(() => {
  const list = serversForChannel(groupForm.value.channel)
  const curKey = (groupForm.value.server_key || '').trim()
  if (drawer.value === 'group-edit' && curKey && !list.some((s) => s.key === curKey)) {
    return [...list, { key: curKey, name: curKey, short_name: curKey, endpoint_id: '', play_url: '' }]
  }
  return list
})
const accChannelServers = computed(() => serversForChannel(accForm.value.channel))
const batchChannelServers = computed(() => serversForChannel(batchForm.value.channel))

const accChannelGroups = computed(() =>
  groups.value.filter((g) => groupChannel(g) === normalizeChannel(accForm.value.channel))
)
const batchChannelGroups = computed(() =>
  groups.value.filter((g) => groupChannel(g) === normalizeChannel(batchForm.value.channel))
)

function sessionTurnRemaining(s: SessionView): number {
  if (s.attention !== 'my_turn') return 0
  if (s.turn_deadline_ms && s.turn_deadline_ms > 0) {
    return Math.max(0, Math.ceil((s.turn_deadline_ms - nowMs.value) / 1000))
  }
  return Math.max(0, s.turn_countdown || 0)
}

function isTurnAlert(s: SessionView): boolean {
  return turnAlertEnabled.value && s.attention === 'my_turn' && !s.active && sessionTurnRemaining(s) > 0
}

const hasActiveTurnAlert = computed(() =>
  turnAlertEnabled.value && sessions.value.some((s) => s.attention === 'my_turn' && !s.active)
)

watch(
  hasActiveTurnAlert,
  (active) => {
    window.clearInterval(turnClockTimer)
    turnClockTimer = undefined
    if (active) {
      nowMs.value = Date.now()
      turnClockTimer = window.setInterval(() => {
        nowMs.value = Date.now()
      }, 250)
    }
  },
  { immediate: true }
)

watch(
  () => chatAlertEnabled.value && [sessions.value.map((s) => `${s.id}:${s.unread_chat_count || 0}`).join(','), isCollapsed.value, secActiveOpen.value],
  () => {
    void nextTick(() => scheduleChatAnchorSync())
  },
  { immediate: true }
)

const serverShortMap = computed(() => {
  const m: Record<string, string> = {}
  for (const s of servers.value) m[s.key] = s.short_name
  return m
})

const sessionByAccount = computed(() => {
  const m: Record<string, SessionView> = {}
  for (const s of sessions.value) m[s.account_id] = s
  return m
})

const accountById = computed(() => {
  const m = new Map<string, AccountView>()
  for (const a of accounts.value) m.set(a.id, a)
  return m
})

const selectedAccountIdSet = computed(() => new Set(selectedAccountIds.value))
const isMultiSelecting = computed(() => multiSelectMode.value || selectedAccountIds.value.length > 0)
const runningCount = computed(() => sessions.value.filter(s => s.stage !== 'error').length)
const lastSquadAccounts = computed<AccountView[]>(() => {
  const m = accountById.value
  const out: AccountView[] = []
  for (const id of lastSquadIds.value) {
    const a = m.get(id)
    if (a) out.push(a)
  }
  return out
})
const lastSquadSummaryTitle = computed(() =>
  lastSquadAccounts.value.map((a) => accountLabel(a.remark, a.username, a.role_nick)).join('、')
)
const canRelaunchLastSquad = computed(() => lastSquadAccounts.value.length >= 2 &&
  lastSquadAccounts.value.some(a => {
    const session = sessionByAccount.value[a.id]
    return !session || session.stage === 'error'
  }))

function saveLastSquadIds(ids: string[]) {
  const seen = new Set<string>()
  const clean: string[] = []
  for (const id of ids) {
    if (id && !seen.has(id) && accountById.value.has(id)) {
      seen.add(id)
      clean.push(id)
      if (clean.length >= 16) break
    }
  }
  if (clean.length < 2) return
  lastSquadIds.value = clean
  try {
    window.localStorage.setItem(LAST_MULTI_LAUNCH_STORAGE_KEY, JSON.stringify(clean))
  } catch {
    // ignore storage quota errors
  }
}

watch(accounts, () => {
  const valid = accountById.value
  if (selectedAccountIds.value.length > 0) {
    const next = selectedAccountIds.value.filter((id) => valid.has(id))
    if (next.length !== selectedAccountIds.value.length) {
      selectedAccountIds.value = next
    }
  }
  if (selectedAccountId.value && !valid.has(selectedAccountId.value)) {
    selectedAccountId.value = ''
  }
})

watch(
  () => sessions.value.length,
  (nextLen, prevLen) => {
    // Record the active squad whenever session count grows to >= 2, but never shrink it when closing sessions one by one.
    if (nextLen >= 2 && nextLen > (prevLen ?? 0)) {
      saveLastSquadIds(sessions.value.map((s) => s.account_id))
    }
  }
)

// Single O(N) grouping index over catalogAccounts (zero re-runs on session/battle SSE deltas)
const accountsByGroupRaw = computed(() => {
  const m = new Map<string, AccountView[]>()
  for (const a of accounts.value) {
    let arr = m.get(a.group_id)
    if (!arr) {
      arr = []
      m.set(a.group_id, arr)
    }
    arr.push(a)
  }
  return m
})

// The catalog projection is shared by the grid and sidebar. Accounts keep their real
// server group_id, even when the same account appears in multiple team sections.
const teamById = computed(() => new Map(teams.value.map(t => [t.id, t])))
const sections = computed<Group[]>(() => showingTeams.value
  ? teams.value.map((t, sort_order) => ({ id: t.id, name: t.name, collapsed: t.collapsed, server_key: '', sort_order }))
  : groups.value)
const sectionMembers = computed(() => {
  if (!showingTeams.value) return accountsByGroupRaw.value
  const byId = accountById.value
  return new Map(teams.value.map(t => [t.id, (t.account_ids || []).flatMap(id => byId.get(id) ?? [])]))
})

function memberBadge(a: AccountView) {
  const group = accountGroup(a)
  return group ? groupBadgeText(group) : channelMeta(a.channel).short_name
}

async function setCatalogView(mode: 'all' | 'teams') {
  if ((mode === 'teams') === showingTeams.value) return
  closeContextMenu()
  try {
    await api.updatePreferences({ account_view_mode: mode })
  } catch (e) {
    notify((e as Error).message, true)
  }
}

function editTeam(id?: string, initialIds: string[] = []) {
  closeContextMenu()
  const editing = id ? teamById.value.get(id) : undefined
  if (id && !editing) return
  teamEditor.value = { editing, initialIds }
}

function onTeamSaved(message: string) {
  teamEditor.value = null
  clearMultiSelect()
  notify(message)
}

async function removeTeamMembers(id: string, ids: string[]) {
  closeContextMenu()
  const team = teamById.value.get(id)
  if (!team) return
  const remove = new Set(ids)
  try {
    await api.updateTeams({ action: 'save', id, name: team.name, account_ids: team.account_ids.filter(a => !remove.has(a)) })
    clearMultiSelect()
    notify('已从「' + team.name + '」移出，其他分组不受影响')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

const sectionAccountIds = computed(() => new Map(
  Array.from(sectionMembers.value, ([id, members]) => [id, members.map(a => a.id)] as const)
))
const sectionActions = computed(() => {
  const scoped = showingTeams.value && !isMacOS
  const actions = new Map<string, ReturnType<typeof accountActions>>()
  for (const [id, ids] of sectionAccountIds.value) {
    actions.set(id, accountActions(ids, sessionByAccount.value, scoped ? id : undefined))
  }
  return actions
})
const selectionActions = computed(() => {
  const section = ctxMenu.value.visible && ctxMenu.value.isMulti ? ctxMenu.value.sectionId : selectedSectionId.value
  return accountActions(selectedAccountIds.value, sessionByAccount.value, selectedTeamId(selectedAccountIds.value, section))
})
const ctxAccountIds = computed(() => ctxMenu.value.isMulti ? sortAccountIdsByVisibleOrder(selectedAccountIds.value)
  : ctxMenu.value.account ? [ctxMenu.value.account.id] : [])
const windowLabels: Record<WindowAction, string> = {
  detach: '弹出', dock: '收回', show: '显示', minimize: '最小化', tile: '平铺', corners: '四角排列', save: '保存布局', restore: '恢复布局',
}
function openWindowMenu(ev: MouseEvent, ids: string[], sectionId?: string) {
  closeContextMenu()
  const team = showingTeams.value && sectionId ? teamById.value.get(sectionId) : undefined
  windowMenu.value = { accountIds: [...new Set(ids)], team, x: ev.clientX, y: ev.clientY }
}
function openAllWindows(ev: MouseEvent) {
  closeContextMenu()
  windowMenu.value = { accountIds: sessions.value.map(s => s.account_id), allWindows: true, x: ev.clientX, y: ev.clientY }
}
function sectionIds(id: string) {
  return sectionAccountIds.value.get(id) ?? []
}
function runningTeamLabel(accountId: string, sectionId: string): string {
  if (isMacOS || !showingTeams.value) return ''
  const session = sessionByAccount.value[accountId]
  if (!session || session.stage === 'error' || session.team_id === sectionId) return ''
  const name = session.team_id ? teamById.value.get(session.team_id)?.name : undefined
  return name ? `运行于「${name}」` : '当前未分组'
}
function selectedTeamId(ids: string[], sectionId: string): string | undefined {
  if (isMacOS || !showingTeams.value) return undefined
  const team = teamById.value.get(sectionId)
  if (!team) return undefined
  const members = new Set(team.account_ids || [])
  return ids.length && ids.every(id => members.has(id)) ? team.id : undefined
}
function openSelectedWindows(ev: MouseEvent, ids: string[], sectionId: string) {
  openWindowMenu(ev, ids, selectedTeamId(ids, sectionId))
}
async function windowAction(action: WindowAction, ids: string[], teamId?: string, atCursor = false) {
  closeContextMenu()
  const online = [...new Set(ids)].filter(id => {
    const session = sessionByAccount.value[id]
    return session && session.stage !== 'error' && (!teamId || session.team_id === teamId)
  })
  if (!online.length) return notify('没有可操作的在线账号')
  try {
    const { count, skipped = 0 } = await api.manageWindows(action, online, teamId, atCursor)
    if (skipped && (action === 'save' || action === 'restore')) {
      const reason = action === 'restore' ? '没有已保存的位置' : '无法读取正常窗口位置'
      notify(`${windowLabels[action]} ${count} 个，跳过 ${skipped} 个（${reason}）`, !count)
    } else if (!count) notify('没有符合条件的游戏窗口')
    else if (action !== 'show') notify(windowLabels[action] + ' · ' + count + ' 个窗口')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

// Single O(N) filtered catalog supporting both account fields AND group name search
const filteredCatalog = computed(() => {
  const q = debouncedSearch.value.trim().toLowerCase()
  const rawMap = sectionMembers.value
  const dragKind = drag.dragKind.value
  const dragGrp = drag.dragGroupId.value
  const previewIds = drag.accPreviewIds.value

  const visGroups: Group[] = []
  const byGroup = new Map<string, AccountView[]>()
  let totalMatched = 0

  const matchedIds = showingTeams.value ? new Set<string>() : null
  for (const g of sections.value) {
    const rawList = rawMap.get(g.id) || EMPTY_ACCOUNTS

    let list: AccountView[]
    if (!q) {
      if (dragKind === 'account' && dragGrp === g.id && previewIds) {
        const byId = new Map(rawList.map((a) => [a.id, a]))
        const ordered: AccountView[] = []
        for (const id of previewIds) {
          const hit = byId.get(id)
          if (hit) ordered.push(hit)
        }
        list = ordered
      } else {
        list = rawList
      }
      visGroups.push(g)
      byGroup.set(g.id, list)
      totalMatched += list.length
    } else {
      const groupNameHit = g.name.toLowerCase().includes(q)
      if (groupNameHit) {
        list = rawList
      } else {
        list = rawList.filter(
          (a) =>
            a.username.toLowerCase().includes(q) ||
            a.remark.toLowerCase().includes(q) ||
            Boolean(a.role_nick && a.role_nick.toLowerCase().includes(q)) ||
            (showingTeams.value && memberBadge(a).toLowerCase().includes(q))
        )
      }
      if (groupNameHit || list.length > 0) {
        visGroups.push(g)
        byGroup.set(g.id, list)
        totalMatched += list.length
      }
    }
    if (matchedIds) for (const a of list) matchedIds.add(a.id)
  }
  return { visibleGroups: visGroups, byGroup, totalMatched: matchedIds?.size ?? totalMatched }
})

function accountsInGroup(groupId: string): AccountView[] {
  return filteredCatalog.value.byGroup.get(groupId) || EMPTY_ACCOUNTS
}

const anyGroupExpanded = computed(() => sections.value.some((g) => !g.collapsed))
const canCollapseAll = computed(() => sections.value.length > 1 && !searchQuery.value.trim())

async function commitGroupOrder(orderedIDs: string[]) {
  if (showingTeams.value) {
    try {
      await api.updateTeams({ action: 'reorder', ids: orderedIDs })
    } catch (e) {
      notify((e as Error).message, true)
    }
    return
  }
  if (state.value) {
    const byId = new Map(catalogGroups.value.map((g) => [g.id, g]))
    const next: Group[] = []
    for (const id of orderedIDs) {
      const g = byId.get(id)
      if (g) next.push({ ...g, sort_order: next.length + 1 })
    }
    if (next.length === catalogGroups.value.length) {
      catalogGroups.value = next
      state.value = { ...state.value, groups: next }
    }
  }
  try {
    await api.reorderGroups(orderedIDs)
  } catch (e) {
    notify((e as Error).message, true)
    void stateStream.syncNow()
  }
}

async function commitAccountOrder(groupId: string, orderedIDs: string[]) {
  if (showingTeams.value) {
    const t = teamById.value.get(groupId)
    if (!t) return
    try {
      await api.updateTeams({ action: 'save', id: t.id, name: t.name, account_ids: orderedIDs })
    } catch (e) {
      notify((e as Error).message, true)
    }
    return
  }
  if (state.value) {
    const groupAccById = new Map(
      (accountsByGroupRaw.value.get(groupId) || EMPTY_ACCOUNTS).map((a) => [a.id, a])
    )
    const reorderedGroup: AccountView[] = []
    for (const id of orderedIDs) {
      const a = groupAccById.get(id)
      if (a) reorderedGroup.push(a)
    }
    if (reorderedGroup.length === groupAccById.size) {
      let ptr = 0
      const nextAccounts = catalogAccounts.value.map((a, idx) => {
        if (a.group_id !== groupId) return { ...a, sort_order: idx + 1 }
        const picked = reorderedGroup[ptr++]
        return { ...picked, sort_order: idx + 1 }
      })
      catalogAccounts.value = nextAccounts
      state.value = { ...state.value, accounts: nextAccounts }
    }
  }
  try {
    await api.reorderAccounts(groupId, orderedIDs)
  } catch (e) {
    notify((e as Error).message, true)
    void stateStream.syncNow()
  }
}

const displayedSessions = computed<SessionView[]>(() => {
  const list = sessions.value
  if (drag.dragKind.value === 'session' && drag.sessionPreviewIds.value && drag.sessionPreviewIds.value.length > 0) {
    const byId = new Map(list.map((s) => [s.id, s]))
    const ordered: SessionView[] = []
    const seen = new Set<string>()
    for (const id of drag.sessionPreviewIds.value) {
      const hit = byId.get(id)
      if (hit) {
        ordered.push(hit)
        seen.add(id)
      }
    }
    for (const s of list) {
      if (!seen.has(s.id)) ordered.push(s)
    }
    return ordered
  }
  return list
})

async function commitSessionOrder(orderedIDs: string[]) {
  if (state.value) {
    const byId = new Map(state.value.sessions.map((s) => [s.id, s]))
    const next: SessionView[] = []
    const seen = new Set<string>()
    for (const id of orderedIDs) {
      const s = byId.get(id)
      if (s) {
        next.push(s)
        seen.add(id)
      }
    }
    for (const s of state.value.sessions) {
      if (!seen.has(s.id)) next.push(s)
    }
    state.value = { ...state.value, sessions: next, session_order_customized: true }
  }
  try {
    await api.reorderSessions(orderedIDs)
  } catch (e) {
    notify((e as Error).message, true)
    void stateStream.syncNow()
  }
}

async function onResetSessionOrder() {
  closeContextMenu()
  try {
    await api.resetSessionOrder()
    notify('已恢复按账号列表顺序排序')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

const drag = useDragReorder({
  containerRef: explorerRef,
  sessionContainerRef: sessionsRef,
  getGroupIds: () => sections.value.map((g) => g.id),
  getGroupAccountIds: sectionIds,
  getSessionIds: () => sessions.value.map((s) => s.id),
  isDisabled: () => Boolean(searchQuery.value.trim()) || drawer.value !== 'none',
  isSessionDisabled: () => drawer.value !== 'none',
  onCommitGroups: commitGroupOrder,
  onCommitAccounts: commitAccountOrder,
  onCommitSessions: commitSessionOrder,
  onDropSessionOutside: isMacOS ? undefined : async (id) => {
    const s = sessions.value.find(s => s.id === id)
    if (s) await windowAction(s.detached ? 'show' : 'detach', [s.account_id], undefined, true)
  },
})

const draggedSession = computed(() => sessions.value.find(s => s.id === drag.dragSessionId.value))
const sessionDropHint = computed(() => {
  if (!drag.sessionOutside.value) return isMacOS ? '拖动排序' : '拖出列表以' + (draggedSession.value?.detached ? '显示窗口' : '弹出')
  return draggedSession.value?.detached ? '松开显示窗口' : '松开弹出窗口'
})
function tabDragHint(s: SessionView) {
  const reorder = sessions.value.length > 1 ? '拖拽调整顺序 · ' : ''
  return reorder + (isMacOS ? '' : s.detached ? '拖出显示窗口 · ' : '拖出弹出窗口 · ')
}

const batchParsed = computed(() => parseBatchAccounts(batchForm.value.raw_text, batchChannelMeta.value.password_optional))

function accountCardTitle(a: AccountView): string {
  const r = (a.remark || '').trim()
  if (r) return r
  const nick = (a.role_nick || '').trim()
  if (nick) return nick
  return a.username
}

function maskUsername(u: string): string {
  const s = (u || '').trim()
  if (s.length <= 5) return s
  if (s.length <= 8) return `${s.slice(0, 2)}***${s.slice(-2)}`
  return `${s.slice(0, 3)}***${s.slice(-3)}`
}

function accountCardSub(a: AccountView): string {
  const ch = accountChannel(a)
  const prefix = ch === 'qqgame_classic' ? 'QQ' : ch === '4399_classic' ? '4399' : '账号'
  const r = (a.remark || '').trim()
  const nick = (a.role_nick || '').trim()
  // Privacy: once a remark is set, never expose the login username (not even masked).
  if (r) {
    return nick && nick !== r ? nick : ''
  }
  if (nick) {
    return `${prefix} ${maskUsername(a.username)}`
  }
  if (ch === 'qqgame_classic') return `QQ ${a.username}`
  if (ch === '4399_classic') return `4399 ${a.username}`
  return '未设置备注'
}

function accountCardDefaultHint(a: AccountView): string {
  const running = sessionByAccount.value[a.id]
  if (running) {
    if (running.stage === 'error') return '登录失败'
    if (running.stage === 'browser_login') return browserStageLabel(running.channel)
    return running.stage === 'online' ? '在线' : '登录中'
  }
  const ch = accountChannel(a)
  if (ch === '4399_classic') {
    return a.has_password ? '账密预填 · 直达进服' : '二维码 / 短信登录'
  }
  if (isBrowserChannel(ch)) {
    return a.has_password ? '账密预填 · 进页选服' : '扫码 / 快捷登录'
  }
  return '双击启动'
}

function quickPastePlaceholder(meta: ChannelOption): string {
  if (meta.id === 'qqgame_classic') return '快捷粘贴：QQ号 [密码] [备注]'
  if (meta.id === '4399_classic') return '快捷粘贴：4399账号 [密码] [备注]'
  return '快捷粘贴：账号 密码 [备注]'
}

function passwordInputPlaceholder(meta: ChannelOption): string {
  if (meta.id === '4399_classic') return '选填：填密码自动预填，留空支持二维码 / 短信登录'
  if (meta.password_optional) return '留空可直接扫码或快捷登录'
  return ''
}

function clearPasswordLabel(meta: ChannelOption): string {
  if (meta.id === '4399_classic') return '清除已保存密码（改回二维码 / 短信登录）'
  return '清除已保存密码（改回仅扫码 / 快捷登录）'
}

function batchImportPlaceholder(meta: ChannelOption): string {
  if (meta.id === '4399_classic') {
    return '每行一条，密码可留空（填密码自动预填，留空支持二维码/短信登录）：\nplayer4399\nuser002 mypass 4399大号\nuser003----abcdef----小号'
  }
  if (meta.password_optional) {
    return '每行一条，密码可留空（留空仅填 QQ 号即可扫码/快捷登录）：\n10001\n10002 mypass 腾讯大号\n10003----abcdef----小号'
  }
  return '每行一条，支持空格、----、Tab、逗号或带标签格式：\nuser001 123456 大号\nuser002----abcdef----副本小号'
}

function formatFightPower(fp?: number): string {
  if (!fp || fp <= 0) return ''
  if (fp >= 10000) {
    const w = fp / 10000
    return `${w >= 100 ? Math.round(w) : w.toFixed(1).replace(/\.0$/, '')}万`
  }
  return String(fp)
}

function formatLastLogin(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime()) || d.getFullYear() < 2020) return ''
  const now = new Date()
  const pad = (n: number) => String(n).padStart(2, '0')
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return `今日 ${pad(d.getHours())}:${pad(d.getMinutes())}`
  }
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

const visibleGroups = computed(() => filteredCatalog.value.visibleGroups)
const totalMatchedAccounts = computed(() => filteredCatalog.value.totalMatched)

// Flattened list of currently expanded & visible accounts for ArrowUp/ArrowDown/Enter keyboard navigation
const flatVisibleAccounts = computed(() => {
  // Navigation is per occurrence, selection and bulk actions are per account.
  const list: { id: string; sectionId: string }[] = []
  const searching = Boolean(debouncedSearch.value.trim())
  const byGrp = filteredCatalog.value.byGroup
  for (const g of visibleGroups.value) {
    if (!g.collapsed || searching) {
      const accs = byGrp.get(g.id)
      if (accs && accs.length > 0) {
        for (const a of accs) list.push({ id: a.id, sectionId: g.id })
      }
    }
  }
  return list
})

// ==================== VIRTUAL SCROLL LAYOUTS (LAUNCHPAD & SIDEBAR) ====================
type LaunchpadVirtualRow =
  | { kind: 'group-header'; key: string; group: Group; count: number; top: number; height: number }
  | { kind: 'card-row'; key: string; group: Group; items: AccountView[]; top: number; height: number }
  | { kind: 'compact-row'; key: string; group: Group; account: AccountView; top: number; height: number }
  | { kind: 'empty-group'; key: string; group: Group; top: number; height: number }

const launchpadCols = computed(() => {
  const innerW = Math.min(1440, Math.max(240, explorerViewportW.value - 40))
  return Math.max(1, Math.floor((innerW + 10) / (232 + 10)))
})

const launchpadVirtual = computed(() => {
  const rows: LaunchpadVirtualRow[] = []
  const groupTopMap = new Map<string, number>()
  const accTopMap = new Map<string, { top: number; height: number }>()
  const searching = Boolean(debouncedSearch.value.trim())
  const byGrp = filteredCatalog.value.byGroup
  const compact = launchpadViewMode.value === 'compact'
  const cols = launchpadCols.value

  let y = 0
  const vis = visibleGroups.value
  for (let gi = 0; gi < vis.length; gi++) {
    const g = vis[gi]
    if (gi > 0) y += compact ? 10 : 16
    const list = byGrp.get(g.id) || EMPTY_ACCOUNTS
    groupTopMap.set(g.id, y)
    const headerH = compact ? 36 : 40
    rows.push({ kind: 'group-header', key: `lh:${g.id}`, group: g, count: list.length, top: y, height: headerH })
    y += headerH

    if (!g.collapsed || searching) {
      if (list.length === 0 && !searching) {
        const emptyH = compact ? 44 : 94
        rows.push({ kind: 'empty-group', key: `le:${g.id}`, group: g, top: y, height: emptyH })
        y += emptyH
      } else if (compact) {
        const rowH = 34
        for (let i = 0; i < list.length; i++) {
          const a = list[i]
          accTopMap.set(g.id + ':' + a.id, { top: y, height: rowH })
          rows.push({ kind: 'compact-row', key: `lc:${g.id}:${a.id}`, group: g, account: a, top: y, height: rowH })
          y += rowH
        }
      } else {
        const rowH = 96
        for (let i = 0; i < list.length; i += cols) {
          const slice = list.slice(i, i + cols)
          for (const a of slice) accTopMap.set(g.id + ':' + a.id, { top: y, height: rowH })
          rows.push({ kind: 'card-row', key: `lr:${g.id}:${slice[0].id}`, group: g, items: slice, top: y, height: rowH })
          y += rowH
        }
      }
    }
  }
  return { rows, totalHeight: y, groupTopMap, accTopMap }
})

function findFirstVirtualIndex<T extends { top: number; height: number }>(rows: T[], targetTop: number): number {
  let lo = 0
  let hi = rows.length - 1
  let ans = rows.length
  while (lo <= hi) {
    const mid = (lo + hi) >> 1
    if (rows[mid].top + rows[mid].height >= targetTop) {
      ans = mid
      hi = mid - 1
    } else {
      lo = mid + 1
    }
  }
  return ans
}

const launchpadVisibleRows = computed(() => {
  const { rows, totalHeight } = launchpadVirtual.value
  if (rows.length === 0) return [] as LaunchpadVirtualRow[]
  const clampedTop = Math.min(explorerScrollTop.value, Math.max(0, totalHeight - explorerViewportH.value))
  const overscanPx = 320
  const minY = Math.max(0, clampedTop - overscanPx)
  const maxY = clampedTop + explorerViewportH.value + overscanPx
  const start = findFirstVirtualIndex(rows, minY)
  if (start >= rows.length) return [] as LaunchpadVirtualRow[]
  let end = start
  while (end < rows.length && rows[end].top <= maxY) {
    end++
  }
  return rows.slice(start, end)
})

type SidebarVirtualRow =
  | { kind: 'group'; key: string; group: Group; count: number; top: number; height: number }
  | { kind: 'account'; key: string; group: Group; account: AccountView; top: number; height: number }

const SIDEBAR_ROW_H = 26

const sidebarVirtual = computed(() => {
  const rows: SidebarVirtualRow[] = []
  const accTopMap = new Map<string, { top: number; height: number }>()
  const searching = Boolean(debouncedSearch.value.trim())
  const byGrp = filteredCatalog.value.byGroup
  let y = 0

  for (const g of visibleGroups.value) {
    const list = byGrp.get(g.id) || EMPTY_ACCOUNTS
    rows.push({ kind: 'group', key: `sg:${g.id}`, group: g, count: list.length, top: y, height: SIDEBAR_ROW_H })
    y += SIDEBAR_ROW_H
    if (!g.collapsed || searching) {
      for (const a of list) {
        accTopMap.set(g.id + ':' + a.id, { top: y, height: SIDEBAR_ROW_H })
        rows.push({ kind: 'account', key: `sa:${g.id}:${a.id}`, group: g, account: a, top: y, height: SIDEBAR_ROW_H })
        y += SIDEBAR_ROW_H
      }
    }
  }
  return { rows, totalHeight: y, accTopMap }
})

const sidebarVisibleSlice = computed(() => {
  const { rows, totalHeight } = sidebarVirtual.value
  if (rows.length === 0) return { offsetY: 0, items: [] as SidebarVirtualRow[] }
  const clampedTop = Math.min(explorerScrollTop.value, Math.max(0, totalHeight - explorerViewportH.value))
  const overscan = 10
  const start = Math.max(0, Math.floor(clampedTop / SIDEBAR_ROW_H) - overscan)
  const count = Math.ceil(explorerViewportH.value / SIDEBAR_ROW_H) + overscan * 2
  const end = Math.min(rows.length, start + count)
  return {
    offsetY: start * SIDEBAR_ROW_H,
    items: rows.slice(start, end),
  }
})

const scrollByView = { all: 0, teams: 0 }
watch(showingTeams, async (toTeams, wasTeams) => {
  scrollByView[wasTeams ? 'teams' : 'all'] = searchQuery.value ? 0 : (explorerRef.value?.scrollTop || 0)
  closeContextMenu()
  clearMultiSelect()
  selectedAccountId.value = ''
  selectedSectionId.value = ''
  selectionAnchorId.value = ''
  anchorSectionId.value = ''
  searchQuery.value = ''
  await nextTick()
  if (explorerRef.value) explorerRef.value.scrollTop = scrollByView[toTeams ? 'teams' : 'all']
})

watch([debouncedSearch, launchpadViewMode], () => {
  explorerScrollTop.value = 0
  if (explorerRef.value) explorerRef.value.scrollTop = 0
})

async function jumpToGroup(g: Group) {
  if (g.collapsed && !debouncedSearch.value.trim()) {
    try {
      await onToggleGroupCollapse(g)
    } catch {
      // continue scrolling even if toggle fails
    }
  }
  await nextTick()
  const top = launchpadVirtual.value.groupTopMap.get(g.id)
  if (top !== undefined && explorerRef.value) {
    explorerRef.value.scrollTo({ top, behavior: 'smooth' })
  }
}

const bothPanesOpen = computed(() => secActiveOpen.value && secExplorerOpen.value)

async function toggleSection(key: 'sec_active_open' | 'sec_explorer_open') {
  if (!prefs.value) return
  try {
    await api.updatePreferences({ [key]: !prefs.value[key] })
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function toggleCollapsed() {
  if (!prefs.value) return
  const next = !isCollapsed.value
  syncSidebarCollapsedImmediate(next)
  try {
    await api.updatePreferences({ sidebar_collapsed: next })
  } catch (e) {
    immediateCollapsed.value = null
    notify((e as Error).message, true)
  }
}

async function toggleGlobalMute() {
  if (!prefs.value) return
  try {
    const next = !prefs.value.global_mute
    await api.updatePreferences({ global_mute: next })
    notify(next ? '已开启全局静音（含游戏与出手提示音）' : '已解除全局静音')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function toggleAudioFollow() {
  if (!prefs.value) return
  try {
    const next = !prefs.value.audio_follow
    await api.updatePreferences({ audio_follow: next })
    if (prefs.value.global_mute) {
      notify(next ? '声音跟随已开启（解除全局静音后生效）' : '独立静音模式（解除全局静音后生效）')
    } else {
      notify(next ? '声音跟随当前账号' : '独立静音模式')
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onChangeQuality(ev: Event) {
  const q = (ev.target as HTMLSelectElement).value as FlashQuality
  try {
    await api.updatePreferences({ flash_quality: q })
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function openSettings(tab = '') {
  closeContextMenu()
  try {
    await api.openSettingsWindow(tab)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onOpenInstallDir() {
  try {
    await api.openInstallDir()
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onDismissSetupNotice() {
  if (state.value?.post_setup_notice) {
    state.value = { ...state.value, post_setup_notice: undefined }
  }
  try {
    await api.dismissSetupNotice()
  } catch {
    // Non-fatal: already hidden locally for this session.
  }
}

const showOldDataCleanupModal = ref(false)
const activePostMigrationNotice = computed(() => {
  const n = state.value?.post_migration_notice
  if (!n || n.banner_dismissed) return null
  return n
})

function formatBytesHuman(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let v = bytes
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return idx >= 2 ? `${v.toFixed(idx === 3 ? 2 : 1)} ${units[idx]}` : `${Math.round(v)} ${units[idx]}`
}

const postMigrationBannerText = computed(() => {
  const n = activePostMigrationNotice.value
  if (!n) return ''
  if (n.can_cleanup) {
    const sizeText = formatBytesHuman(n.reclaimable_bytes)
    if (n.kind === 'cleanup_partial') {
      return `数据目录已迁移至新位置，旧目录仍有少量被占用文件残留（约 ${sizeText}），请点击重试安全清理`
    }
    const ptrHint = n.from_holds_pointer ? '，自动保留 C 盘定位文件' : ''
    return `数据目录已迁移至新位置。确认账号与配置正常后，请一键安全清理旧目录备份（约 ${sizeText}${ptrHint}）`
  }
  if (n.kind === 'switched_existing') {
    return `已切换至已有数据目录 ${n.to_dir}，原目录数据仍完整保留`
  }
  return `数据目录已成功迁移至 ${n.to_dir}，旧目录受管文件已自动清理完成`
})

async function onDismissMigrationBanner() {
  const n = activePostMigrationNotice.value
  if (!n) return
  if (state.value?.post_migration_notice) {
    state.value = {
      ...state.value,
      post_migration_notice: n.can_cleanup
        ? { ...state.value.post_migration_notice, banner_dismissed: true }
        : undefined,
    }
  }
  try {
    await api.dismissPostMigrationNotice('banner')
    if (n.can_cleanup) {
      notify('已隐藏横幅，稍后可在「设置 → 存储与维护 → 本地数据存储目录」中清理旧数据')
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function applyPreset(ev: Event) {
  const val = (ev.target as HTMLSelectElement).value
  if (!val || val === 'custom') return
  try {
    await api.applyWindowPreset(val)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

function releaseSidebarFocus() {
  if (document.activeElement instanceof HTMLElement) {
    document.activeElement.blur()
  }
}

function isSelectedRow(id: string, sectionId: string) {
  return selectedAccountId.value === id && (!showingTeams.value || selectedSectionId.value === sectionId)
}

function isAccountChecked(accId: string): boolean {
  return selectedAccountIdSet.value.has(accId)
}

function clearMultiSelect() {
  multiSelectMode.value = false
  selectedAccountIds.value = []
}

function toggleMultiSelectMode() {
  closeContextMenu()
  if (multiSelectMode.value || selectedAccountIds.value.length > 0) {
    clearMultiSelect()
  } else {
    multiSelectMode.value = true
  }
}

function toggleAccountChecked(accId: string, sectionId: string) {
  if (drag.shouldSuppressClick()) return
  const exists = selectedAccountIdSet.value.has(accId)
  if (exists) {
    selectedAccountIds.value = selectedAccountIds.value.filter((id) => id !== accId)
  } else {
    selectedAccountIds.value = [...selectedAccountIds.value, accId]
    if (!multiSelectMode.value) {
      multiSelectMode.value = true
    }
  }
  selectedAccountId.value = accId
  selectedSectionId.value = sectionId
  selectionAnchorId.value = accId
  anchorSectionId.value = sectionId
}

function onAccountPointerDown(ev: PointerEvent, groupId: string, accId: string, label: string) {
  if (multiSelectMode.value || ev.ctrlKey || ev.metaKey || ev.shiftKey) return
  drag.onAccountPointerDown(ev, groupId, accId, label)
}

function onAccountClick(ev: MouseEvent, acc: AccountView, sectionId: string) {
  if (drag.shouldSuppressClick()) return
  const accId = acc.id
  const rows = flatVisibleAccounts.value
  selectedSectionId.value = sectionId

  if (ev.shiftKey) {
    const anchor = selectionAnchorId.value || selectedAccountId.value || accId
    const aIdx = rows.findIndex(a => a.id === anchor && a.sectionId === anchorSectionId.value)
    const bIdx = rows.findIndex(a => a.id === accId && a.sectionId === sectionId)
    if (aIdx >= 0 && bIdx >= 0) {
      const lo = Math.min(aIdx, bIdx)
      const hi = Math.max(aIdx, bIdx)
      const range = rows.slice(lo, hi + 1).map(a => a.id)
      const base = ev.ctrlKey || ev.metaKey || multiSelectMode.value ? selectedAccountIds.value : []
      const merged = [...base]
      const seen = new Set(merged)
      for (const id of range) {
        if (!seen.has(id)) {
          seen.add(id)
          merged.push(id)
        }
      }
      selectedAccountIds.value = merged
      multiSelectMode.value = true
      selectedAccountId.value = accId
      return
    }
  }

  anchorSectionId.value = sectionId
  if (ev.ctrlKey || ev.metaKey) {
    let base = [...selectedAccountIds.value]
    if (
      base.length === 0 &&
      selectedAccountId.value &&
      selectedAccountId.value !== accId &&
      rows.some(a => a.id === selectedAccountId.value)
    ) {
      base = [selectedAccountId.value]
    }
    const idx = base.indexOf(accId)
    if (idx >= 0) {
      base.splice(idx, 1)
    } else {
      base.push(accId)
    }
    selectedAccountIds.value = base
    if (base.length >= 2) {
      multiSelectMode.value = true
    }
    selectedAccountId.value = accId
    selectionAnchorId.value = accId
    return
  }

  if (multiSelectMode.value) {
    toggleAccountChecked(accId, sectionId)
    return
  }

  if (selectedAccountIds.value.length > 0) {
    selectedAccountIds.value = []
  }
  selectedAccountId.value = accId
  selectionAnchorId.value = accId
  const online = sessionByAccount.value[accId]
  if (isLaunchpad.value && online && online.stage !== 'error' && ev.detail === 1) void onActivateSession(online.id)
}

function onAccountDblClick(acc: AccountView) {
  if (multiSelectMode.value || (isLaunchpad.value && sessionByAccount.value[acc.id] && sessionByAccount.value[acc.id].stage !== 'error')) return
  onLaunchAccount(acc.id, true)
}

// Browser-like middle-click on an offline account launches it silently in background without stealing focus.
function onAccountMiddleDown(ev: MouseEvent) {
  if (ev.button === 1) {
    ev.preventDefault()
  }
}

function onAccountAuxClick(ev: MouseEvent, acc: AccountView, sectionId: string) {
  if (ev.button !== 1) return
  ev.preventDefault()
  ev.stopPropagation()
  const existing = sessionByAccount.value[acc.id]
  if (existing && existing.stage !== 'error') {
    notify(`「${accountLabel(acc.remark, acc.username, acc.role_nick)}」已在运行中`)
    return
  }
  void onLaunchAccount(acc.id, false, sectionId)
}

function selectGroupAccounts(groupId: string) {
  closeContextMenu()
  const list = filteredCatalog.value.byGroup.get(groupId) || sectionMembers.value.get(groupId) || EMPTY_ACCOUNTS
  if (list.length === 0) return
  selectedAccountIds.value = list.map((a) => a.id)
  multiSelectMode.value = true
  selectedAccountId.value = list[0].id
  selectedSectionId.value = groupId
  selectionAnchorId.value = list[0].id
  anchorSectionId.value = groupId
  notify(`已选中本组 ${list.length} 个账号`)
}

function onEnterMultiSelectFromCtx() {
  const acc = ctxMenu.value.account
  closeContextMenu()
  multiSelectMode.value = true
  if (acc && !selectedAccountIdSet.value.has(acc.id)) {
    selectedAccountIds.value = [...selectedAccountIds.value, acc.id]
    selectedAccountId.value = acc.id
    selectionAnchorId.value = acc.id
  }
}

function sortAccountIdsByVisibleOrder(ids: string[]): string[] {
  const rank = new Map<string, number>()
  flatVisibleAccounts.value.forEach((a, i) => { if (!rank.has(a.id)) rank.set(a.id, i) })
  return [...new Set(ids)].sort((a, b) => {
    const ra = rank.get(a)
    const rb = rank.get(b)
    if (ra !== undefined && rb !== undefined) return ra - rb
    if (ra !== undefined) return -1
    if (rb !== undefined) return 1
    return 0
  })
}

async function executeBatchLaunch(accountIds: string[], focusFirst = true, teamId?: string) {
  launchBatchConfirm.value = null
  closeContextMenu()
  const ordered = [...new Set(accountIds)]
  if (ordered.length === 0 || batchLaunching.value) return
  batchLaunching.value = true
  if (focusFirst) {
    releaseSidebarFocus()
  }
  try {
    if (ordered.length >= 2) {
      saveLastSquadIds(ordered)
    }
    const res = await api.launchAccountsBatch(ordered, focusFirst, teamId)
    clearMultiSelect()
    const guardedCount = res.skipped_guarded || 0
    if (res.started > 0 || (res.transferred || 0) > 0) {
      const unchangedOnline = Math.max(0, res.skipped - (res.transferred || 0))
      const skipPart = unchangedOnline > 0 ? `，${unchangedOnline} 个账号已在线` : ''
      const guardPart = guardedCount > 0 ? `，跳过 ${guardedCount} 个防顶号账号` : ''
      const failPart = res.failed > 0 ? `，${res.failed} 个启动失败` : ''
      const transferPart = res.transferred ? `已接管 ${res.transferred} 个在线账号` : ''
      const started = res.started ? `${focusFirst ? '已批量启动' : '已在后台静默启动'} ${res.started} 个账号` : ''
      notify([started, transferPart].filter(Boolean).join('，') + skipPart + guardPart + failPart, res.failed > 0)
    } else if (guardedCount > 0 && res.skipped > 0) {
      notify(`所选账号中 ${res.skipped} 个已在线、${guardedCount} 个已开启防顶号（请单独登录检测）`)
    } else if (guardedCount > 0) {
      notify(`所选 ${guardedCount} 个账号均已开启防顶号，已跳过（请单独点击登录检测）`)
    } else if (res.skipped > 0) {
      notify(focusFirst ? '所选账号均已在线，已切换至首个账号' : '所选账号均已在线')
    }
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    batchLaunching.value = false
  }
}

function onLaunchBatch(accountIds: string[], focusFirst = true, keepOrder = false, teamId?: string) {
  const ordered = keepOrder ? [...new Set(accountIds)] : sortAccountIdsByVisibleOrder(accountIds)
  if (ordered.length === 0) return
  const runningMap = sessionByAccount.value
  const accMap = new Map(accounts.value.map((a) => [a.id, a]))
  const pendingCount = ordered.filter((id) => {
    if (runningMap[id] && runningMap[id].stage !== 'error') return false
    const a = accMap.get(id)
    if (a && isAccountOnlineGuarded(a)) return false
    return true
  }).length
  if (pendingCount > SAFE_LAUNCH_GROUP_LIMIT) {
    closeContextMenu()
    launchBatchConfirm.value = { accountIds: ordered, pendingCount, focusFirst, teamId }
    return
  }
  void executeBatchLaunch(ordered, focusFirst, teamId)
}

function executeLimitedBatchLaunch(confirm: NonNullable<typeof launchBatchConfirm.value>) {
  const running = sessionByAccount.value
  const selectedOnline = confirm.teamId ? confirm.accountIds.filter(id => running[id] && running[id].stage !== 'error') : []
  const firstPending = confirm.accountIds.filter(id => {
    const account = accountById.value.get(id)
    return (!running[id] || running[id].stage === 'error') && (!account || !isAccountOnlineGuarded(account))
  }).slice(0, SAFE_LAUNCH_GROUP_LIMIT)
  void executeBatchLaunch([...selectedOnline, ...firstPending], confirm.focusFirst, confirm.teamId)
}

function onLaunchSelectedBatch(focusFirst = true) {
  if (selectedAccountIds.value.length === 0) return
  const sectionId = ctxMenu.value.visible ? ctxMenu.value.sectionId : selectedSectionId.value
  onLaunchBatch(selectedAccountIds.value, focusFirst, false, selectedTeamId(selectedAccountIds.value, sectionId))
}

function onRelaunchLastSquad() {
  const ids = lastSquadAccounts.value.map((a) => a.id)
  if (ids.length === 0) return
  onLaunchBatch(ids, true)
}

function accountGroup(acc: AccountView): Group | undefined {
  return groupById.value.get(acc.group_id)
}

function isAccountOnlineCheckSupported(acc: AccountView): boolean {
  return edition.isAccountOnlineCheckSupported(acc, accountGroup(acc))
}

function isAccountOnlineGuarded(acc: AccountView): boolean {
  return edition.isAccountOnlineGuarded(prefs.value, acc, accountGroup(acc))
}

function isAccountOnlineGuardMarked(acc: AccountView): boolean {
  return edition.isAccountOnlineGuardMarked(prefs.value, acc, accountGroup(acc))
}

const editingAccount = computed<AccountView | null>(() => {
  if (drawer.value !== 'account-edit' || !accForm.value.id) return null
  return accounts.value.find((a) => a.id === accForm.value.id) || null
})

function accountRecentRoleStatus(accId: string): AccountOnlineStatusResult | null {
  if (!edition.supportsAccountOnlineCheck) return null
  const sess = sessionByAccount.value[accId]
  if (sess && sess.stage !== 'error') return null
  const res = roleStatusMap.value[accId]
  if (!res || (res.status !== 'online' && res.status !== 'offline')) return null
  if (res.checked_at) {
    const ts = new Date(res.checked_at).getTime()
    if (Number.isFinite(ts) && Date.now() - ts > 5 * 60 * 1000) {
      return null
    }
  }
  return res
}

function formatRoleStatusTooltip(res: AccountOnlineStatusResult): string {
  const parts: string[] = [res.online ? '角色当前在线（可能有人正在游玩）' : '角色当前离线']
  if (res.nick_name) parts.push(res.nick_name)
  if (res.grade) parts.push(`Lv.${res.grade}`)
  if (res.fight_power) {
    const n = Number(res.fight_power)
    parts.push(`战力 ${Number.isFinite(n) && n > 0 ? formatFightPower(n) : res.fight_power}`)
  }
  if (res.consortia_name) parts.push(`公会 ${res.consortia_name}`)
  if (res.checked_at) {
    const d = new Date(res.checked_at)
    if (!Number.isNaN(d.getTime())) {
      const pad = (v: number) => String(v).padStart(2, '0')
      parts.push(`${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())} 检测${res.cached ? '(缓存)' : ''}`)
    }
  }
  return parts.join(' · ')
}

function setRoleStatusChecking(accId: string, busy: boolean) {
  const next = { ...roleStatusCheckingIds.value }
  if (busy) {
    next[accId] = true
  } else {
    delete next[accId]
  }
  roleStatusCheckingIds.value = next
}

async function onCheckAccountRoleStatus(acc: AccountView) {
  closeContextMenu()
  if (!edition.checkAccountOnlineStatus || roleStatusCheckingIds.value[acc.id]) return
  if (!acc.role_nick) {
    notify('需先成功登录一次以自动采集角色昵称', true)
    return
  }
  setRoleStatusChecking(acc.id, true)
  try {
    const res = await edition.checkAccountOnlineStatus(acc.id)
    if (res.status === 'online' || res.status === 'offline') {
      roleStatusMap.value = { ...roleStatusMap.value, [acc.id]: res }
    }
    const name = res.nick_name || acc.role_nick || acc.remark || acc.username
    const cacheTag = res.cached ? '（缓存）' : ''
    switch (res.status) {
      case 'online': {
        const extra = [
          res.grade ? `Lv.${res.grade}` : '',
          res.consortia_name ? `公会 ${res.consortia_name}` : '',
        ].filter(Boolean).join(' · ')
        notify(`「${name}」当前在线${extra ? `（${extra}）` : ''}${cacheTag}，登录将会顶号`, true)
        break
      }
      case 'offline':
        notify(`「${name}」当前离线${cacheTag}，可安全登录`)
        break
      case 'local_running':
        notify(`「${name}」已在本机运行`)
        break
      case 'ambiguous':
      case 'not_found':
      case 'rate_limited':
      case 'missing_role_id':
      case 'unsupported':
      case 'error':
      default:
        notify(res.message || '在线状态查询失败', true)
        break
    }
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    setRoleStatusChecking(acc.id, false)
  }
}

async function onToggleAccountOnlineGuard(acc: AccountView, explicitEnabled?: boolean) {
  closeContextMenu()
  if (!edition.setAccountOnlineGuard) return
  const target = explicitEnabled !== undefined ? explicitEnabled : !isAccountOnlineGuardMarked(acc)
  try {
    await edition.setAccountOnlineGuard(acc.id, target)
    const label = accountLabel(acc.remark, acc.username, acc.role_nick)
    if (target) {
      const suffix = acc.role_nick ? '' : '（首次登录成功后自动采集角色昵称生效）'
      notify(`已为「${label}」开启登录前防顶号${suffix}`)
    } else {
      notify(`已关闭「${label}」登录前防顶号`)
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

type AccountShieldVisualState = 'checking' | 'passed' | 'online' | 'armed'

function accountShieldState(acc: AccountView): AccountShieldVisualState | null {
  if (!edition.supportsAccountOnlineCheck) return null
  if (roleStatusCheckingIds.value[acc.id]) return 'checking'
  if (guardPassedSessions.value[acc.id]) return 'passed'
  const recent = accountRecentRoleStatus(acc.id)
  const guarded = isAccountOnlineGuarded(acc)
  if (recent) {
    if (recent.online) return guarded ? 'online' : null
    if (guarded) return 'passed'
  }
  return guarded ? 'armed' : null
}

function accountShieldClass(st: AccountShieldVisualState | null): string {
  switch (st) {
    case 'checking':
      return 'text-amber-500 animate-pulse'
    case 'passed':
      return 'text-[var(--ddt-success-text)] fill-emerald-500/20'
    case 'online':
      return 'text-[var(--ddt-danger-text)] fill-red-500/20'
    case 'armed':
    default:
      return 'text-[var(--ddt-accent)]'
  }
}

function accountShieldTitle(acc: AccountView, st: AccountShieldVisualState | null): string {
  switch (st) {
    case 'checking':
      return '正在检测角色是否在线…'
    case 'passed': {
      const passed = guardPassedSessions.value[acc.id]
      if (passed) {
        return sessionGuardPassedTitle(acc.id)
      }
      return '检测通过：角色当前离线，可安全登录'
    }
    case 'online':
      return '警告：检测到角色当前在线，登录将会顶号'
    case 'armed':
    default:
      return '已开启登录前防顶号（右键可管理）'
  }
}

function sessionGuardPassedTitle(accountId: string): string {
  const info = guardPassedSessions.value[accountId]
  if (!info) return ''
  let timePart = ''
  if (info.checkedAt) {
    const d = new Date(info.checkedAt)
    if (!Number.isNaN(d.getTime())) {
      const pad = (v: number) => String(v).padStart(2, '0')
      timePart = `（${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}${info.cached ? ' 缓存' : ''}）`
    }
  }
  return `防顶号检测已通过：角色当时离线，已安全登录${timePart}`
}

function clearGuardPassedSession(accountId: string) {
  if (!guardPassedSessions.value[accountId]) return
  const next = { ...guardPassedSessions.value }
  delete next[accountId]
  guardPassedSessions.value = next
}

watch(
  () => sessions.value.map((s) => `${s.account_id}:${s.stage}`).join(','),
  () => {
    const entries = Object.entries(guardPassedSessions.value)
    if (entries.length === 0) return
    const activeIds = new Set(sessions.value.filter((s) => s.stage !== 'error').map((s) => s.account_id))
    let changed = false
    const next = { ...guardPassedSessions.value }
    const now = Date.now()
    for (const [accId, info] of entries) {
      if (activeIds.has(accId)) {
        if (!info.seenSession) {
          next[accId] = { ...info, seenSession: true }
          changed = true
        }
      } else if (info.seenSession || now - info.at > 15000) {
        delete next[accId]
        changed = true
      }
    }
    if (changed) {
      guardPassedSessions.value = next
    }
  }
)

async function doLaunchAccountDirect(accId: string, focus: boolean, teamId?: string, okToast = '') {
  if (focus) {
    releaseSidebarFocus()
  }
  try {
    await api.launchAccount(accId, focus, teamId)
    if (okToast) {
      notify(okToast)
    } else if (!focus) {
      notify('已在后台静默启动登录')
    }
  } catch (e) {
    clearGuardPassedSession(accId)
    notify((e as Error).message, true)
  }
}

function onConfirmOnlineGuardLaunch() {
  const p = onlineGuardPrompt.value
  onlineGuardPrompt.value = null
  if (!p) return
  void doLaunchAccountDirect(p.account.id, p.focus, p.teamId)
}

async function onLaunchAccount(accId: string, focus = true, sectionId = selectedSectionId.value) {
  const teamId = selectedTeamId([accId], sectionId)
  if (drag.shouldSuppressClick()) return
  closeContextMenu()
  selectedAccountId.value = accId

  // Already running locally -> switch focus immediately with zero remote checks.
  const runningSess = sessionByAccount.value[accId]
  if (runningSess && runningSess.stage !== 'error') {
    if (focus) await onActivateSession(runningSess.id)
    return
  }

  const acc = accounts.value.find((a) => a.id === accId)
  if (acc && edition.supportsAccountOnlineCheck && edition.checkAccountOnlineStatus) {
    const grp = accountGroup(acc)
    const { shouldCheck, explicitMarked } = edition.shouldCheckAccountBeforeLogin(prefs.value, acc, grp)
    if (shouldCheck) {
      if (!acc.role_nick) {
        if (explicitMarked) {
          notify('该账号尚未采集角色昵称，本次登录成功后将自动关联并启用防顶号')
        }
        await doLaunchAccountDirect(accId, focus, teamId)
        return
      }
      if (roleStatusCheckingIds.value[accId]) return
      setRoleStatusChecking(accId, true)
      try {
        const res = await edition.checkAccountOnlineStatus(accId)
        if (res.status === 'online' || res.status === 'offline') {
          roleStatusMap.value = { ...roleStatusMap.value, [accId]: res }
        }
        if (res.status === 'offline') {
          guardPassedSessions.value = {
            ...guardPassedSessions.value,
            [accId]: {
              at: Date.now(),
              checkedAt: res.checked_at || new Date().toISOString(),
              cached: res.cached,
              seenSession: false,
            },
          }
          const cacheTag = res.cached ? '（缓存）' : ''
          const msg = focus
            ? `防顶号通过：角色当前离线${cacheTag}，正在安全登录`
            : `防顶号通过：角色当前离线${cacheTag}，已在后台静默登录`
          await doLaunchAccountDirect(accId, focus, teamId, msg)
          return
        }
        if (res.status === 'local_running') {
          await doLaunchAccountDirect(accId, focus, teamId)
          return
        }
        if (res.status === 'online') {
          onlineGuardPrompt.value = {
            teamId,
            account: acc,
            serverLabel: grp ? groupFullLabel(grp) : '经典服',
            result: res,
            focus,
            uncertain: false,
          }
          return
        }
        if (explicitMarked) {
          onlineGuardPrompt.value = {
            teamId,
            account: acc,
            serverLabel: grp ? groupFullLabel(grp) : '经典服',
            result: res,
            focus,
            uncertain: true,
          }
          return
        }
        notify(`在线检测未完成（${res.message || '网络异常'}），已直接启动登录`, true)
        await doLaunchAccountDirect(accId, focus, teamId)
        return
      } catch (e) {
        const msg = (e as Error).message || '在线状态查询失败'
        if (explicitMarked) {
          onlineGuardPrompt.value = {
            teamId,
            account: acc,
            serverLabel: grp ? groupFullLabel(grp) : '经典服',
            result: { status: 'error', online: false, message: msg },
            focus,
            uncertain: true,
          }
          return
        }
        notify(`在线检测失败（${msg}），已直接启动登录`, true)
        await doLaunchAccountDirect(accId, focus, teamId)
        return
      } finally {
        setRoleStatusChecking(accId, false)
      }
    }
  }

  await doLaunchAccountDirect(accId, focus, teamId)
}

async function executeLaunchGroup(groupId: string, limit?: number) {
  launchGroupConfirm.value = null
  try {
    const res = await api.launchGroup(groupId, limit)
    const guardedCount = res.skipped_guarded || 0
    if (res.started > 0 && guardedCount > 0) {
      notify(`已启动 ${res.started} 个账号，跳过 ${guardedCount} 个防顶号账号（请单独登录检测）`)
    } else if (res.started === 0 && guardedCount > 0) {
      notify(`本组 ${guardedCount} 个待启动账号均已开启防顶号，已跳过（请单独点击登录检测）`)
    } else {
      notify(`已启动 ${res.started} 个账号`)
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onLaunchGroup(groupId: string) {
  if (showingTeams.value) {
    const members = sectionIds(groupId)
    const pending = isMacOS ? members.filter(id => !sessionByAccount.value[id] || sessionByAccount.value[id].stage === 'error') : members
    if (pending.length) onLaunchBatch(pending, true, true, isMacOS ? undefined : groupId)
    else notify('本组没有待登录的账号')
    return
  }
  const g = groupById.value.get(groupId)
  const allAccs = accountsByGroupRaw.value.get(groupId) || EMPTY_ACCOUNTS
  const runningMap = sessionByAccount.value
  const pendingCount = allAccs.filter(
    (a) => (!runningMap[a.id] || runningMap[a.id].stage === 'error') && !isAccountOnlineGuarded(a)
  ).length
  if (g && pendingCount > SAFE_LAUNCH_GROUP_LIMIT) {
    launchGroupConfirm.value = { group: g, pendingCount }
    return
  }
  await executeLaunchGroup(groupId)
}

async function onActivateSession(sid: string) {
  if (drag.shouldSuppressClick()) return
  releaseSidebarFocus()
  try {
    await api.activateSession(sid)
    scheduleSessionSyncVerify(() => activeSessionId.value !== sid && !sessions.value.some(s => s.id === sid && s.detached))
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function onToggleMute(s: SessionView) {
  const nextMuted = !s.muted
  try {
    await api.muteSession(s.id, nextMuted)
    scheduleSessionSyncVerify(() => {
      const cur = sessions.value.find((item) => item.id === s.id)
      return Boolean(cur && cur.muted !== nextMuted)
    })
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function onReloadSession(sid: string) {
  if (!sid) return
  try {
    const sess = sessions.value.find((s) => s.id === sid)
    await api.reloadSession(sid)
    const ch = sess ? normalizeChannel(sess.channel) : ''
    if (ch === '4399_classic') {
      notify('正在重新加载 4399 进服页...')
    } else if (sess && isBrowserChannel(sess.channel)) {
      notify('正在重新加载腾讯选服页...')
    } else {
      notify('已重载当前账号')
    }
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function onClearSessionLogin(sid: string) {
  closeContextMenu()
  if (!sid) return
  try {
    await api.clearSessionLogin(sid)
    notify('已清除登录态缓存并重新打开登录页')
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function onClearAccountProfile(accId: string) {
  closeContextMenu()
  if (!accId) return
  try {
    await api.clearAccountProfile(accId)
    notify('已清除该账号的渠道登录态缓存')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onCloseSession(sid: string) {
  closeContextMenu()
  try {
    const res = await api.closeSession(sid)
    if (res?.already_closed) {
      await stateStream.syncNow({ forceReconnect: true })
      return
    }
    scheduleSessionSyncVerify(() => sessions.value.some((s) => s.id === sid))
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      await stateStream.syncNow({ forceReconnect: true })
      return
    }
    notify((e as Error).message, true)
  }
}

let exportingErrorLog = false
async function onExportErrorLog() {
  if (exportingErrorLog) return
  exportingErrorLog = true
  try {
    const res = await api.exportErrorLog()
    if (res.cancelled) return
    const fileName = (res.path || '').split(/[\\/]/).pop() || '错误日志.txt'
    notify(`错误日志已导出：${fileName}`)
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    exportingErrorLog = false
  }
}

async function onRestartSession(sid: string) {
  closeContextMenu()
  if (!sid) return
  try {
    await api.restartSession(sid)
    notify('正在重启该账号...')
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function onCycleSession(delta: 1 | -1) {
  releaseSidebarFocus()
  const prevId = activeSessionId.value
  try {
    await api.cycleSession(delta)
    if (sessions.value.length > 1) {
      scheduleSessionSyncVerify(() => activeSessionId.value === prevId)
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function togglePowerTable() {
  try {
    await api.updatePreferences({ power_table_enabled: !prefs.value?.power_table_enabled })
  } catch (e) {
    notify((e as Error).message, true)
  }
}

const powerTableTitle = computed(() => {
  const hk = isMacOS ? ' (⌘P)' : prefs.value?.hotkey_toggle_power_table ? ` (${prefs.value.hotkey_toggle_power_table})` : ''
  const modeLbl = prefs.value?.power_table_mode === 'float' ? '独立置顶浮窗' : '底部贴靠栏'
  return prefs.value?.power_table_enabled
    ? `力度表：已开启 · ${modeLbl}${hk}（点击关闭）`
    : `力度表：已关闭 · 默认${modeLbl}${hk}（点击开启）`
})

async function toggleLabyrinth() {
  try {
    await api.updatePreferences({ labyrinth_enabled: !prefs.value?.labyrinth_enabled })
  } catch (e) {
    notify((e as Error).message, true)
  }
}

const activeSessionLabyrinth = computed(() => {
  const list = state.value?.sessions ?? []
  const act = list.find((s) => s.id === state.value?.active_session_id) ?? list.find((s) => s.active)
  return act?.labyrinth ?? null
})

const labyrinthTitle = computed(() => {
  const lab = activeSessionLabyrinth.value
  const summary = lab?.has_buff_data
    ? ` · ${lab.cur_floor}/60层 强体${lab.suit_counts[0]} 狂热${lab.suit_counts[1]} 血战${lab.suit_counts[2]}`
    : ''
  return prefs.value?.labyrinth_enabled
    ? `秘境助手：已开启${summary}（点击关闭浮窗）`
    : `秘境助手：实时 Buff 计数与羁绊图鉴${summary}（点击打开独立浮窗）`
})

// Browser-like middle-click on any logged-in session tab/row closes it directly (suppressing auto-scroll pan)
function onSessionMiddleDown(ev: MouseEvent) {
  if (ev.button === 1) {
    ev.preventDefault()
  }
}

function onSessionAuxClick(ev: MouseEvent, sid: string) {
  if (ev.button === 1) {
    ev.preventDefault()
    ev.stopPropagation()
    onCloseSession(sid)
  }
}

function isLiveLockedSession(sid: string): boolean {
  return Boolean(
    prefs.value?.live_capture_enabled &&
      state.value?.live_capture?.locked_session_id &&
      state.value.live_capture.locked_session_id === sid
  )
}

async function onToggleLiveCaptureLock(s: SessionView) {
  closeContextMenu()
  try {
    if (isLiveLockedSession(s.id)) {
      await api.setLiveCaptureLock('')
      notify('已取消直播画面锁定（切回跟随当前账号）')
    } else {
      await api.setLiveCaptureLock(s.id)
      notify(`已锁定直播画面：${accountLabel(s.remark, s.username, s.role_nick)}`)
    }
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function onStopLiveCanvas() {
  try {
    await api.updatePreferences({ live_capture_enabled: false })
    notify('已关闭直播画布，后台采集已停止')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

let nativePopupPending = false

function buildSessionNativePopupItems(s: SessionView): NativePopupMenuItem[] {
  const items: NativePopupMenuItem[] = []
  const label = accountLabel(s.remark, s.username, s.role_nick)
  items.push({
    label: s.server_name ? `${label} · ${s.server_name}` : label,
    disabled: true,
  })
  items.push({ separator: true })

  if (!isMacOS && !isLaunchpad.value) {
    items.push({
      id: s.detached ? 'dock' : 'detach',
      label: s.detached ? '收回主工作台' : '弹出独立窗口',
    })
  }
  if (!isMacOS && s.detached) {
    items.push({ id: 'minimize', label: '最小化窗口' })
  }
  if (!isMacOS && s.stage !== 'browser_login' && (state.value?.live_capture?.supported ?? true)) {
    items.push({
      id: 'live_lock',
      label: isLiveLockedSession(s.id) ? '取消直播锁定' : '锁定为直播画面',
    })
  }
  if (s.has_secondary_password) {
    items.push({ id: 'copy_sec_pwd', label: '复制二级密码' })
  }
  items.push({ id: 'mute', label: s.muted ? '取消静音' : '静音此号' })
  items.push({ id: 'reload', label: browserReloadLabel(s.channel, s.stage) })
  if (isBrowserChannel(s.channel) || s.stage === 'browser_login') {
    items.push({ id: 'clear_login', label: '清除登录态重登' })
  } else {
    items.push({ id: 'restart', label: '完全重启进程' })
  }
  if (state.value?.session_order_customized && displayedSessions.value.length > 1) {
    items.push({ id: 'reset_order', label: '恢复账号列表排序' })
  }
  items.push({ separator: true })
  items.push({ id: 'close', label: '退出账号\t中键' })
  return items
}

function executeSessionContextAction(action: string, sessionId: string) {
  if (action === 'reset_order') {
    void onResetSessionOrder()
    return
  }
  const current = sessions.value.find((item) => item.id === sessionId)
  if (!current) return
  switch (action) {
    case 'detach':
      void windowAction('detach', [current.account_id])
      break
    case 'dock':
      void windowAction('dock', [current.account_id])
      break
    case 'minimize':
      void windowAction('minimize', [current.account_id])
      break
    case 'live_lock':
      void onToggleLiveCaptureLock(current)
      break
    case 'copy_sec_pwd':
      void onCopySessionSecondaryPassword(current)
      break
    case 'mute':
      void onToggleMute(current)
      break
    case 'reload':
      void onReloadSession(current.id)
      break
    case 'clear_login':
      void onClearSessionLogin(current.id)
      break
    case 'restart':
      void onRestartSession(current.id)
      break
    case 'close':
      void onCloseSession(current.id)
      break
  }
}

function openHtmlSessionContextMenu(ev: MouseEvent, s: SessionView, compact: boolean) {
  const hasDetach = !isMacOS && !isLaunchpad.value
  const hasMin = !isMacOS && Boolean(s.detached)
  const hasLiveAction = !isMacOS && s.stage !== 'browser_login' && (state.value?.live_capture?.supported ?? true)
  const hasResetOrder = Boolean(state.value?.session_order_customized && displayedSessions.value.length > 1)
  if (compact) {
    const itemCount =
      (hasDetach ? 1 : 0) +
      (hasMin ? 1 : 0) +
      (hasLiveAction ? 1 : 0) +
      (s.has_secondary_password ? 1 : 0) +
      (hasResetOrder ? 1 : 0) +
      4
    const menuW = Math.min(46, Math.max(40, window.innerWidth - 8))
    const menuH = itemCount * 24 + 14
    const x = Math.max(4, Math.floor((window.innerWidth - menuW) / 2))
    const y = Math.max(4, Math.min(window.innerHeight - menuH - 4, ev.clientY))
    sessCtxMenu.value = { visible: true, x, y, compact: true, session: s }
    return
  }
  const menuW = 160
  const menuH =
    (hasResetOrder ? 160 : 128) +
    (s.has_secondary_password ? 30 : 0) +
    (hasLiveAction ? 30 : 0) +
    (hasDetach ? 30 : 0) +
    (hasMin ? 30 : 0) +
    24
  const x = Math.max(4, Math.min(window.innerWidth - menuW - 4, ev.clientX))
  const y = Math.max(4, Math.min(window.innerHeight - menuH - 4, ev.clientY))
  sessCtxMenu.value = {
    visible: true,
    x,
    y,
    compact: false,
    session: s,
  }
}

async function openSessionContextMenu(ev: MouseEvent, s: SessionView) {
  closeContextMenu()
  ctxMenu.value.visible = false
  footerCtxMenu.value.visible = false
  const narrowRail = isCollapsed.value || rootWidth.value < 168 || window.innerWidth < 168
  if (!narrowRail) {
    openHtmlSessionContextMenu(ev, s, false)
    return
  }
  if (!isMacOS) {
    if (nativePopupPending) return
    nativePopupPending = true
    const items = buildSessionNativePopupItems(s)
    const hasPointerCoords = ev.clientX > 0 || ev.clientY > 0
    let clientX = ev.clientX
    let clientY = ev.clientY
    if (!hasPointerCoords && ev.currentTarget instanceof HTMLElement) {
      const rect = ev.currentTarget.getBoundingClientRect()
      clientX = rect.right
      clientY = rect.top
    }
    try {
      const res = await api.showPopupMenu({
        items,
        client_x: clientX,
        client_y: clientY,
        use_cursor: hasPointerCoords,
      })
      if (res?.selected) {
        executeSessionContextAction(res.selected, s.id)
      }
      return
    } catch {
      // Fallback to compact 46px rail menu if native popup endpoint is unavailable.
    } finally {
      nativePopupPending = false
    }
  }
  openHtmlSessionContextMenu(ev, s, true)
}

async function onToggleGroupCollapse(g: Group) {
  if (drag.shouldSuppressClick() || debouncedSearch.value.trim()) return
  try {
    if (showingTeams.value) await api.updateTeams({ action: 'collapse', id: g.id, collapsed: !g.collapsed })
    else await api.updateGroup(g.id, { collapsed: !g.collapsed })
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onCollapseAllGroups() {
  const anyOpen = anyGroupExpanded.value
  try {
    if (showingTeams.value) await api.updateTeams({ action: 'collapse_all', collapsed: anyOpen })
    else await api.collapseAllGroups(anyOpen)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

// --- Keyboard Navigation & Right-Click Context Menu for Explorer ---
function scrollAccountIntoView(accId: string) {
  const el = explorerRef.value
  if (!el) return
  const pos = isLaunchpad.value
    ? launchpadVirtual.value.accTopMap.get(accId)
    : sidebarVirtual.value.accTopMap.get(accId)
  if (!pos) return
  const viewTop = el.scrollTop
  const viewBottom = viewTop + el.clientHeight
  const padding = isLaunchpad.value ? 16 : 0
  if (pos.top + padding < viewTop) {
    el.scrollTop = Math.max(0, pos.top)
  } else if (pos.top + pos.height + padding > viewBottom) {
    el.scrollTop = Math.max(0, pos.top + pos.height + padding - el.clientHeight)
  }
}

function onExplorerKeydown(ev: KeyboardEvent) {
  if (ev.target instanceof Element && ev.target.closest('button, input, select')) return
  const list = flatVisibleAccounts.value
  if (list.length === 0) return

  const isPrevKey = ev.key === 'ArrowUp' || (isLaunchpad.value && ev.key === 'ArrowLeft')
  const isNextKey = ev.key === 'ArrowDown' || (isLaunchpad.value && ev.key === 'ArrowRight')

  if (isNextKey || isPrevKey) {
    ev.preventDefault()
    const idx = list.findIndex((a) => a.id === selectedAccountId.value && a.sectionId === selectedSectionId.value)
    let nextIdx = 0
    if (isNextKey) {
      nextIdx = idx < 0 ? 0 : Math.min(list.length - 1, idx + 1)
    } else {
      nextIdx = idx <= 0 ? 0 : idx - 1
    }
    selectedAccountId.value = list[nextIdx].id
    selectedSectionId.value = list[nextIdx].sectionId
    scrollAccountIntoView(selectedSectionId.value + ':' + selectedAccountId.value)
  } else if (ev.key === 'Enter') {
    ev.preventDefault()
    if (selectedAccountIds.value.length >= 2) {
      onLaunchSelectedBatch(true)
    } else if (selectedAccountId.value && list.some((a) => a.id === selectedAccountId.value)) {
      onLaunchAccount(selectedAccountId.value, true)
    }
  }
}

function openFooterContextMenu(ev: MouseEvent) {
  if (ev.target instanceof HTMLElement && ev.target.closest('input, textarea')) {
    return
  }
  ev.preventDefault()
  if (isCollapsed.value) {
    closeContextMenu()
    void openSettings('window#sec-workbench-modules')
    return
  }
  ctxMenu.value.visible = false
  sessCtxMenu.value.visible = false
  const menuW = Math.min(176, Math.max(140, window.innerWidth - 8))
  const menuH = 34 + allWorkbenchModules.value.length * 28 + 38
  const x = Math.max(4, Math.min(window.innerWidth - menuW - 4, ev.clientX))
  const preferTop = ev.clientY - menuH
  const y = Math.max(4, Math.min(window.innerHeight - menuH - 4, preferTop >= 4 ? preferTop : ev.clientY))
  footerCtxMenu.value = {
    visible: true,
    x,
    y,
    width: menuW,
  }
}

async function onToggleWorkbenchModule(mod: WorkbenchModuleDef) {
  const next = !isWorkbenchModuleVisible(prefs.value, mod)
  try {
    await api.updatePreferences(buildModuleVisibilityPatch(mod, next))
  } catch (e) {
    notify((e as Error).message, true)
  }
}

function openAccountContextMenu(ev: MouseEvent, acc: AccountView, sectionId: string) {
  closeContextMenu()
  sessCtxMenu.value.visible = false
  footerCtxMenu.value.visible = false
  const inMulti = selectedAccountIdSet.value.has(acc.id) && selectedAccountIds.value.length >= 2
  if (!inMulti) {
    selectedAccountId.value = acc.id
    selectedSectionId.value = sectionId
    selectionAnchorId.value = acc.id
    anchorSectionId.value = sectionId
  }
  const menuW = Math.min(window.innerWidth - 8, inMulti ? 186 : 180)
  const roleExtraH = !inMulti && isAccountOnlineCheckSupported(acc) ? 74 : 0
  const menuH = inMulti ? 262 : 304 + (acc.has_secondary_password ? 30 : 0) + roleExtraH
  const x = Math.max(4, Math.min(window.innerWidth - menuW - 4, ev.clientX))
  const y = Math.max(4, Math.min(window.innerHeight - menuH - 4, ev.clientY))
  ctxMenu.value = {
    visible: true,
    x,
    y,
    account: acc,
    sectionId,
    isMulti: inMulti,
    confirmDelete: false,
  }
}

async function onCtxDeleteAccount() {
  const acc = ctxMenu.value.account
  if (!acc) return
  if (!ctxMenu.value.confirmDelete) {
    ctxMenu.value.confirmDelete = true
    return
  }
  closeContextMenu()
  try {
    await api.deleteAccount(acc.id)
    if (selectedAccountId.value === acc.id) {
      selectedAccountId.value = ''
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function openExtDrawer() {
  await ensureExpandedForDrawer()
  drawer.value = 'ext'
}

// --- Horizontal Sash Dragging (between Active Sessions and Account Tree) ---
function startHorizontalDrag(e: MouseEvent) {
  e.preventDefault()
  draggingH.value = true
  const startY = e.clientY
  const startH = localPaneHeight.value

  const onMove = (ev: MouseEvent) => {
    const maxH = Math.max(80, window.innerHeight - 190)
    localPaneHeight.value = Math.max(56, Math.min(maxH, Math.round(startH + (ev.clientY - startY))))
  }
  const onUp = () => {
    draggingH.value = false
    window.removeEventListener('mousemove', onMove)
    window.removeEventListener('mouseup', onUp)
    api.updatePreferences({ active_pane_height: localPaneHeight.value }).catch(() => {})
  }
  window.addEventListener('mousemove', onMove)
  window.addEventListener('mouseup', onUp)
}

// --- Inline Drawers (Create/Edit Group & Account) ---
async function ensureExpandedForDrawer() {
  if (isCollapsed.value) {
    await api.updatePreferences({ sidebar_collapsed: false })
  }
}

function selectGroupFormChannel(chId: string) {
  const meta = channelMeta(chId)
  const prevDefault = channelMeta(groupForm.value.channel).name
  groupForm.value.channel = meta.id
  groupForm.value.server_key = defaultServerKeyForChannel(meta.id)
  if (drawer.value === 'group-create' && (!groupForm.value.name.trim() || groupForm.value.name.trim() === prevDefault)) {
    groupForm.value.name = meta.requires_server ? '' : meta.name
  }
}

function selectAccFormChannel(chId: string) {
  const meta = channelMeta(chId)
  accForm.value.channel = meta.id
  accForm.value.server_key = defaultServerKeyForChannel(meta.id)
  const matching = groups.value.filter((g) => groupChannel(g) === meta.id)
  accForm.value.group_id = matching[0]?.id || ''
  quickParseHint.value = ''
  quickParseErr.value = false
}

function selectBatchFormChannel(chId: string) {
  const meta = channelMeta(chId)
  batchForm.value.channel = meta.id
  batchForm.value.server_key = defaultServerKeyForChannel(meta.id)
  const matching = groups.value.filter((g) => groupChannel(g) === meta.id)
  batchForm.value.group_id = matching[0]?.id || ''
}

function onEditAccountGroupChange() {
  const grp = groups.value.find((g) => g.id === accForm.value.group_id)
  if (grp) {
    accForm.value.channel = groupChannel(grp)
    accForm.value.server_key = grp.server_key
    if (!channelMeta(accForm.value.channel).password_optional) {
      accForm.value.clear_password = false
    }
  }
}

async function openCreateGroup(defaultChannel = '') {
  await ensureExpandedForDrawer()
  const ch = normalizeChannel(defaultChannel || '7road_classic')
  const meta = channelMeta(ch)
  groupForm.value = {
    id: '',
    name: meta.requires_server ? '' : meta.name,
    channel: meta.id,
    server_key: defaultServerKeyForChannel(meta.id),
  }
  drawer.value = 'group-create'
}

async function openEditGroup(g: Group) {
  await ensureExpandedForDrawer()
  const ch = groupChannel(g)
  const validSrv = findChannelServer(ch, g.server_key)
  groupForm.value = {
    id: g.id,
    name: g.name,
    channel: ch,
    server_key: validSrv ? validSrv.key : g.server_key || defaultServerKeyForChannel(ch),
  }
  drawer.value = 'group-edit'
}

async function openCreateAccount(defaultGroupId = '', defaultServerKey = '', defaultChannel = '') {
  closeContextMenu()
  await ensureExpandedForDrawer()
  showPwd.value = false
  showSecPwd.value = false
  quickPasteText.value = ''
  quickParseHint.value = ''
  quickParseErr.value = false

  let ch = normalizeChannel(defaultChannel || '7road_classic')
  let targetGroupId = defaultGroupId
  if (targetGroupId) {
    const grp = groups.value.find((g) => g.id === targetGroupId)
    if (grp) ch = groupChannel(grp)
  }
  const meta = channelMeta(ch)
  const matchingGroups = groups.value.filter((g) => groupChannel(g) === meta.id)
  if (!targetGroupId && matchingGroups.length > 0) {
    const matchedBySrv = defaultServerKey ? matchingGroups.find((g) => g.server_key === defaultServerKey) : undefined
    targetGroupId = matchedBySrv?.id || matchingGroups[0].id
  }
  const matchedSrv = defaultServerKey ? findChannelServer(meta.id, defaultServerKey) : undefined
  const fallbackSrv = matchedSrv ? matchedSrv.key : defaultServerKeyForChannel(meta.id)
  accForm.value = {
    id: '',
    group_id: targetGroupId,
    channel: meta.id,
    server_key: fallbackSrv,
    username: '',
    password: '',
    remark: '',
    has_password: false,
    clear_password: false,
    secondary_password: '',
    has_secondary_password: false,
    clear_secondary_password: false,
  }
  drawer.value = 'account-create'
}

async function openBatchImport(
  defaultGroupId = '',
  defaultServerKey = '',
  defaultChannel = '',
  initialTab: 'text' | 'tango' | 'channel' = 'text'
) {
  closeContextMenu()
  await ensureExpandedForDrawer()
  let ch = normalizeChannel(defaultChannel || '7road_classic')
  let targetGroupId = defaultGroupId
  if (targetGroupId) {
    const grp = groupById.value.get(targetGroupId)
    if (grp) ch = groupChannel(grp)
  }
  const meta = channelMeta(ch)
  const matchingGroups = groups.value.filter((g) => groupChannel(g) === meta.id)
  if (!targetGroupId && matchingGroups.length > 0) {
    const matchedBySrv = defaultServerKey ? matchingGroups.find((g) => g.server_key === defaultServerKey) : undefined
    targetGroupId = matchedBySrv?.id || matchingGroups[0].id
  }
  const matchedSrv = defaultServerKey ? findChannelServer(meta.id, defaultServerKey) : undefined
  const fallbackSrv = matchedSrv ? matchedSrv.key : defaultServerKeyForChannel(meta.id)
  batchForm.value = {
    group_id: targetGroupId,
    channel: meta.id,
    server_key: fallbackSrv,
    raw_text: '',
  }
  batchImportTab.value = isMacOS && initialTab === 'tango' ? 'text' : initialTab
  tangoBusy.value = false
  drawer.value = 'batch-import'
}

async function onReadClipboardBatch() {
  try {
    const text = await navigator.clipboard.readText()
    if (!text || !text.trim()) {
      notify('剪贴板为空', true)
      return
    }
    batchForm.value.raw_text = batchForm.value.raw_text.trim()
      ? `${batchForm.value.raw_text.trim()}\n${text.trim()}`
      : text.trim()
  } catch {
    notify('请直接在文本框内按 Ctrl+V 粘贴', true)
  }
}

async function openEditAccount(a: AccountView) {
  closeContextMenu()
  await ensureExpandedForDrawer()
  showPwd.value = false
  showSecPwd.value = false
  quickPasteText.value = ''
  quickParseHint.value = ''
  quickParseErr.value = false
  const grp = groups.value.find((g) => g.id === a.group_id)
  const ch = accountChannel(a)
  accForm.value = {
    id: a.id,
    group_id: a.group_id,
    channel: ch,
    server_key: grp?.server_key || channelMeta(ch).default_server_key,
    username: a.username,
    password: '',
    remark: a.remark,
    has_password: a.has_password,
    clear_password: false,
    secondary_password: '',
    has_secondary_password: Boolean(a.has_secondary_password),
    clear_secondary_password: false,
  }
  drawer.value = 'account-edit'
}

function applyQuickParse(raw: string, silentIfUnmatched = false): boolean {
  const pwdOptional = accChannelMeta.value.password_optional
  const parsed = parseQuickAccount(raw, pwdOptional)
  if (!parsed) {
    if (!silentIfUnmatched && raw.trim() !== '') {
      quickParseHint.value = pwdOptional
        ? `未识别出 ${accChannelMeta.value.account_label} 或「账号 + 密码」格式`
        : '未识别出「账号 + 密码」格式'
      quickParseErr.value = true
    }
    return false
  }
  accForm.value.username = parsed.username
  accForm.value.password = parsed.password
  if (parsed.password) {
    accForm.value.clear_password = false
  }
  if (parsed.remark !== '' || drawer.value === 'account-create') {
    accForm.value.remark = parsed.remark
  }
  quickParseErr.value = false
  quickParseHint.value = parsed.remark
    ? `已识别 3 项 (${parsed.delimiterHint})`
    : parsed.password
      ? `已识别账号与密码 (${parsed.delimiterHint})`
      : `已识别免密账号 (${parsed.delimiterHint})`
  return true
}

function onQuickPaste(ev: ClipboardEvent) {
  const text = ev.clipboardData?.getData('text/plain') || ''
  if (!text.trim()) return
  ev.preventDefault()
  quickPasteText.value = text.trim().replace(/\s*\n\s*/g, ' / ')
  applyQuickParse(text, false)
}

function onQuickInput() {
  const raw = quickPasteText.value
  if (!raw.trim()) {
    quickParseHint.value = ''
    quickParseErr.value = false
    return
  }
  applyQuickParse(raw, false)
}

async function onReadClipboardQuick() {
  try {
    const text = await navigator.clipboard.readText()
    if (!text || !text.trim()) {
      quickParseHint.value = '剪贴板为空'
      quickParseErr.value = true
      return
    }
    quickPasteText.value = text.trim().replace(/\s*\n\s*/g, ' / ')
    applyQuickParse(text, false)
  } catch {
    quickParseHint.value = '请直接按 Ctrl+V 粘贴'
    quickParseErr.value = true
  }
}

function onUsernamePaste(ev: ClipboardEvent) {
  const text = ev.clipboardData?.getData('text/plain') || ''
  if (!text) return
  if (applyQuickParse(text, true)) {
    ev.preventDefault()
    quickPasteText.value = ''
  }
}

async function submitGroupForm() {
  if (!groupForm.value.name.trim()) {
    notify('请输入分组名', true)
    return
  }
  submitting.value = true
  try {
    const ch = normalizeChannel(groupForm.value.channel)
    const sk = groupChannelMeta.value.requires_server ? groupForm.value.server_key : groupChannelMeta.value.default_server_key
    if (drawer.value === 'group-create') {
      await api.createGroup(groupForm.value.name.trim(), sk, ch)
    } else {
      await api.updateGroup(groupForm.value.id, {
        name: groupForm.value.name.trim(),
        channel: ch,
        server_key: sk,
      })
    }
    drawer.value = 'none'
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    submitting.value = false
  }
}

async function submitAccountForm() {
  const meta = accChannelMeta.value
  if (!accForm.value.username.trim()) {
    notify(`请输入${meta.account_label}`, true)
    return
  }
  if (drawer.value === 'account-create' && !meta.password_optional && !accForm.value.password && !accFormReusesChannelPwd.value) {
    notify('请输入密码', true)
    return
  }
  submitting.value = true
  try {
    if (drawer.value === 'account-create') {
      const hasGroup = accChannelGroups.value.length > 0 && Boolean(accForm.value.group_id)
      const created = await api.createAccount({
        group_id: hasGroup ? accForm.value.group_id : '',
        channel: meta.id,
        server_key: hasGroup ? undefined : meta.requires_server ? accForm.value.server_key : meta.default_server_key,
        username: accForm.value.username.trim(),
        password: accForm.value.password,
        remark: accForm.value.remark.trim(),
        secondary_password: accForm.value.secondary_password.trim() || undefined,
      })
      selectedAccountId.value = created.id
    } else {
      await api.updateAccount(accForm.value.id, {
        group_id: accForm.value.group_id,
        username: accForm.value.username.trim(),
        password: accForm.value.clear_password ? undefined : accForm.value.password || undefined,
        remark: accForm.value.remark.trim(),
        clear_remark: accForm.value.remark.trim() === '',
        clear_password: meta.password_optional ? accForm.value.clear_password : false,
        secondary_password: accForm.value.clear_secondary_password
          ? undefined
          : accForm.value.secondary_password.trim() || undefined,
        clear_secondary_password: accForm.value.clear_secondary_password,
      })
    }
    drawer.value = 'none'
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    submitting.value = false
  }
}

function markCopiedSec(key: string) {
  copiedSecKey.value = key
  window.clearTimeout(copiedSecTimer)
  copiedSecTimer = window.setTimeout(() => {
    if (copiedSecKey.value === key) copiedSecKey.value = ''
  }, 1500)
}

async function onCopyAccountSecondaryPassword(a: AccountView) {
  closeContextMenu()
  try {
    await api.copyAccountSecondaryPassword(a.id)
    markCopiedSec(`acc:${a.id}`)
    notify(`已复制「${accountLabel(a.remark, a.username, a.role_nick)}」的二级密码`)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onCopySessionSecondaryPassword(s: SessionView) {
  closeContextMenu()
  try {
    await api.copySessionSecondaryPassword(s.id)
    markCopiedSec(`sess:${s.id}`)
    notify(`已复制「${accountLabel(s.remark, s.username, s.role_nick)}」的二级密码`)
  } catch (e) {
    if (isSessionNotFoundError(e)) {
      void stateStream.syncNow({ forceReconnect: true })
    }
    notify((e as Error).message, true)
  }
}

async function submitBatchImport() {
  const meta = batchChannelMeta.value
  const items = batchParsed.value.valid
  if (items.length === 0) {
    notify(meta.password_optional ? '未识别到可导入的账号内容' : '未识别到可导入的「账号 + 密码」内容', true)
    return
  }
  submitting.value = true
  try {
    const hasGroup = batchChannelGroups.value.length > 0 && Boolean(batchForm.value.group_id)
    const res = await api.batchCreateAccounts({
      group_id: hasGroup ? batchForm.value.group_id : '',
      channel: meta.id,
      server_key: hasGroup ? undefined : meta.requires_server ? batchForm.value.server_key : meta.default_server_key,
      accounts: items.map((it) => ({
        username: it.username,
        password: it.password,
        remark: it.remark,
      })),
    })
    drawer.value = 'none'
    notify(`已批量导入 ${res.imported} 个账号`)
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    submitting.value = false
  }
}

async function requestDelete(kind: 'group' | 'account', id: string) {
  const key = `${kind}:${id}`
  if (confirmDeleteKey.value !== key) {
    confirmDeleteKey.value = key
    window.clearTimeout(confirmTimer)
    confirmTimer = window.setTimeout(() => {
      confirmDeleteKey.value = ''
    }, 2500)
    return
  }
  confirmDeleteKey.value = ''
  try {
    if (kind === 'group') {
      await api.deleteGroup(id)
    } else {
      await api.deleteAccount(id)
      if (selectedAccountId.value === id) {
        selectedAccountId.value = ''
      }
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

function stageDotClass(s: SessionView): string {
  if (isTurnAlert(s)) {
    return sessionTurnRemaining(s) <= 3 ? 'bg-red-600' : 'bg-orange-600'
  }
  switch (s.stage) {
    case 'online':
      return s.active ? 'bg-[#0066b8]' : 'bg-emerald-600'
    case 'browser_login':
      return normalizeChannel(s.channel) === '4399_classic' ? 'bg-orange-500 animate-pulse' : 'bg-sky-500 animate-pulse'
    case 'error':
      return 'bg-red-600'
    default:
      return 'bg-amber-500 animate-pulse'
  }
}
</script>

<template>
  <div
    data-ddt-part="shell"
    :data-ddt-layout="isLaunchpad ? 'launchpad' : isCollapsed ? 'rail' : 'sidebar'"
    :data-ddt-wallpaper-scope="prefs?.theme_wallpaper_scope === 'sidebar' ? 'sidebar' : 'global'"
    class="w-full h-full flex flex-col bg-[var(--ddt-bg-app)] text-[var(--ddt-text-primary)] relative overflow-hidden select-none"
  >
    <div data-ddt-layer="wallpaper" class="ddt-wallpaper-layer" />
    <div data-ddt-layer="wallpaper-scrim" class="ddt-wallpaper-scrim" />

    <!-- ==================== FULL-WINDOW GRID LAUNCHPAD ==================== -->
    <template v-if="isLaunchpad">
      <!-- Top Workbench Toolbar (compact on Windows since native custom top menu bar hosts brand & window controls) -->
      <div
        data-ddt-part="topbar"
        class="relative z-10 bg-[var(--ddt-bg-toolbar)] border-b border-[var(--ddt-border)] flex flex-wrap items-center justify-between gap-x-2.5 gap-y-1.5 shrink-0"
        :class="isMacOS ? 'min-h-[44px] px-4 py-1.5' : 'min-h-[36px] px-3 py-1'"
      >
        <!-- Left: Brand (macOS) + Account Count + Inline Search -->
        <div class="flex flex-wrap items-center gap-2 min-w-0">
          <div class="flex items-center gap-2 shrink-0">
            <template v-if="isMacOS">
              <Icon name="grid" :size="15" class="text-[var(--ddt-accent)]" />
              <span class="text-[13px] font-semibold tracking-tight text-[var(--ddt-text-primary)]">{{ edition.appName }}</span>
            </template>
            <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] font-mono text-[11px]">
              {{ sessions.length ? sessions.length + ' / ' : '' }}{{ accounts.length }} 账号
            </span>
          </div>

          <div class="relative flex-1 sm:flex-none w-[160px] sm:w-[220px] md:w-[260px] min-w-[120px]">
            <Icon
              name="search"
              :size="13"
              class="absolute left-2.5 top-1/2 -translate-y-1/2 text-[var(--ddt-text-muted)] pointer-events-none"
            />
            <input
              ref="launchpadSearchRef"
              v-model="searchQuery"
              type="text"
              placeholder="搜索分组 / 备注 / 角色名 / 账号..."
              class="w-full h-[28px] pl-7 pr-6 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[12px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
            />
            <button
              v-if="searchQuery"
              type="button"
              class="absolute right-1.5 top-1/2 -translate-y-1/2 p-0.5 text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
              title="清空搜索 (Esc)"
              @click="searchQuery = ''"
            >
              <Icon name="close" :size="12" />
            </button>
          </div>

          <span
            v-if="debouncedSearch.trim()"
            class="hidden xl:block px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-mono text-[11px] shrink-0"
          >
            命中 {{ totalMatchedAccounts }}
          </span>

          <div
            class="flex items-center bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] p-0.5 rounded-[var(--ddt-radius-sm)] shrink-0"
          >
            <button v-for="view in catalogViews" :key="view.id" type="button"
              class="h-[24px] px-3 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
              :aria-pressed="showingTeams === (view.id === 'teams')"
              :class="showingTeams === (view.id === 'teams')
                ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'"
              @click="setCatalogView(view.id)"
            >{{ view.label }}</button>
          </div>
        </div>

        <!-- Right: Primary Account Actions + Utility Controls -->
        <div class="flex flex-wrap items-center gap-1.5 min-w-0" @contextmenu="openFooterContextMenu($event)">
          <button
            type="button"
            data-ddt-guard="keep"
            class="h-[28px] px-3 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium rounded-[var(--ddt-radius-sm)] flex items-center gap-1.5 cursor-pointer transition"
            @click="showingTeams ? editTeam() : openCreateAccount()"
          >
            <Icon name="plus" :size="13" />
            <span>{{ showingTeams ? '新建分组' : '添加账号' }}</span>
          </button>

          <button
            v-if="!showingTeams"
            type="button"
            class="h-[28px] px-2.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] flex items-center gap-1 cursor-pointer transition"
            title="导入账号（支持文本批量粘贴、糖果浏览器配置、同渠道复用）"
            @click="openBatchImport()"
          >
            <Icon name="import" :size="13" class="text-[var(--ddt-text-secondary)]" />
            <span>导入账号</span>
          </button>

          <button
            v-if="!showingTeams"
            type="button"
            class="h-[28px] px-2.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] flex items-center gap-1 cursor-pointer transition"
            title="新建区服分组"
            @click="openCreateGroup()"
          >
            <Icon name="folder-plus" :size="13" class="text-[var(--ddt-text-secondary)]" />
            <span>新建区服组</span>
          </button>

          <div class="h-4 border-l border-[var(--ddt-border-strong)] mx-1" />

          <component
            :is="edition.LaunchpadHeaderExtra"
            v-if="edition.LaunchpadHeaderExtra"
            :state="state"
            @open-settings="openSettings"
            @open-ext-drawer="openExtDrawer"
          />

          <select
            v-if="showFlashQualityModule"
            :value="prefs?.flash_quality || 'high'"
            class="h-[28px] px-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none cursor-pointer"
            title="Flash 渲染画质（实时生效）"
            @change="onChangeQuality"
          >
            <option value="best">极高画质</option>
            <option value="high">高画质</option>
            <option value="medium">中画质</option>
            <option value="low">低画质</option>
          </select>

          <select
            v-if="showWindowPresetModule"
            :value="prefs?.window_preset || 'medium'"
            class="h-[28px] px-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none cursor-pointer"
            title="窗口尺寸预设"
            @change="applyPreset"
          >
            <option v-if="prefs?.window_preset === 'custom'" value="custom" disabled>自适应尺寸</option>
            <option value="compact">1000×600</option>
            <option value="medium">1250×750</option>
            <option value="large">1500×900</option>
            <option value="maximized">最大化</option>
          </select>

          <button
            v-if="showPowerTableModule"
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border flex items-center gap-1 cursor-pointer transition"
            :class="
              prefs?.power_table_enabled
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
            "
            :title="powerTableTitle"
            @click="togglePowerTable"
          >
            <Icon name="table" :size="13" />
            <span>力度表</span>
          </button>

          <button
            v-if="showLabyrinthModule"
            type="button"
            class="relative h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border flex items-center gap-1 cursor-pointer transition"
            :class="
              prefs?.labyrinth_enabled
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
            "
            :title="labyrinthTitle"
            @click="toggleLabyrinth"
          >
            <Icon name="layers" :size="13" />
            <span>秘境</span>
          </button>

          <StreamerSidebarButton :state="state" variant="launchpad" />

          <button
            type="button"
            data-ddt-guard="keep"
            class="w-[28px] h-[28px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.global_mute
                ? 'border-[var(--ddt-danger-border)] bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
            "
            :title="
              prefs?.global_mute
                ? '全局静音：开（点击解除全局静音）'
                : '全局静音：关（点击一键静音全部游戏与提示音）'
            "
            @click="toggleGlobalMute"
          >
            <Icon :name="prefs?.global_mute ? 'vol-off' : 'vol-on'" :size="13" />
          </button>

          <button
            type="button"
            data-ddt-guard="keep"
            class="relative w-[28px] h-[28px] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] flex items-center justify-center cursor-pointer transition"
            :title="edition.settingsButtonTitle(state, '打开设置窗口')"
            @click="openSettings(edition.settingsButtonTargetTab(state))"
          >
            <Icon name="settings" :size="14" />
            <component :is="edition.SettingsBadge" v-if="edition.SettingsBadge" :state="state" />
          </button>
        </div>
      </div>

      <!-- One-time Post-Setup Placement Notice -->
      <div
        v-if="state?.post_setup_notice"
        data-ddt-part="post-setup-banner"
        class="relative z-10 px-4 py-2 border-b flex items-center justify-between gap-2 shrink-0 bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)] text-[12px]"
      >
        <div class="flex items-center gap-2 min-w-0">
          <Icon name="check" :size="14" class="text-[var(--ddt-info-text)] shrink-0" />
          <span class="truncate" :title="`已安放至 ${state.post_setup_notice.install_dir}，以后请从此目录或已创建的快捷方式启动，原下载文件可自行删除`">
            已安放至 <span class="font-mono">{{ state.post_setup_notice.install_dir }}</span>，以后请从此目录或已创建的快捷方式启动，原下载文件可自行删除
          </span>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-info-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-info-text)] cursor-pointer flex items-center gap-1"
            @click="onOpenInstallDir"
          >
            <Icon name="folder-open" :size="12" />
            <span>打开安放目录</span>
          </button>
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[#0066b8] hover:bg-[#005499] text-white cursor-pointer"
            @click="onDismissSetupNotice"
          >
            知道了
          </button>
        </div>
      </div>

      <!-- Post-Migration Old Data Cleanup / Completion Notice -->
      <div
        v-if="activePostMigrationNotice"
        data-ddt-part="post-migration-banner"
        class="relative z-10 px-4 py-2 border-b flex items-center justify-between gap-2 shrink-0 text-[12px]"
        :class="
          activePostMigrationNotice.kind === 'cleanup_partial'
            ? 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
            : 'bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)]'
        "
      >
        <div class="flex items-center gap-2 min-w-0">
          <Icon
            :name="activePostMigrationNotice.kind === 'cleanup_partial' ? 'alert' : 'check'"
            :size="14"
            class="shrink-0"
          />
          <span class="truncate" :title="postMigrationBannerText">
            {{ postMigrationBannerText }}
          </span>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            v-if="activePostMigrationNotice.can_cleanup"
            type="button"
            class="px-2.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium cursor-pointer flex items-center gap-1"
            @click="showOldDataCleanupModal = true"
          >
            <Icon name="broom" :size="12" />
            <span>{{ activePostMigrationNotice.kind === 'cleanup_partial' ? '重试安全清理' : '安全清理旧数据' }}</span>
          </button>
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border cursor-pointer"
            :class="
              activePostMigrationNotice.can_cleanup
                ? 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
                : 'border-transparent bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)]'
            "
            :title="activePostMigrationNotice.can_cleanup ? '仅隐藏本横幅，稍后仍可在 设置 → 存储与维护 中清理' : undefined"
            @click="onDismissMigrationBanner"
          >
            {{ activePostMigrationNotice.can_cleanup ? '稍后处理' : '知道了' }}
          </button>
        </div>
      </div>

      <!-- Alert Banners (Missing OCX / Optional Extension Banners) -->
      <div
        v-if="state && !state.runtime.ocx_ready"
        class="relative z-10 px-4 py-2 border-b flex items-center justify-between gap-2 shrink-0"
        :class="
          edition.isRuntimeSyncing(state)
            ? 'bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)]'
            : 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
        "
      >
        <div class="flex items-center gap-2 min-w-0">
          <Icon
            name="alert"
            :size="14"
            :class="edition.isRuntimeSyncing(state) ? 'text-[var(--ddt-info-text)]' : 'text-[var(--ddt-warn-text)]'"
          />
          <span class="truncate">{{ edition.getMissingOcxText(state) }}</span>
        </div>
        <button
          type="button"
          class="px-2.5 py-1 text-white rounded-[var(--ddt-radius-sm)] shrink-0 cursor-pointer"
          :class="edition.isRuntimeSyncing(state) ? 'bg-[#0066b8] hover:bg-[#005499]' : 'bg-amber-600 hover:bg-amber-700'"
          @click="openSettings('runtime#sec-flash-runtime')"
        >
          {{ edition.isRuntimeSyncing(state) ? '查看状态' : '配置运行时' }}
        </button>
      </div>

      <component
        :is="edition.LaunchpadAlerts"
        v-if="edition.LaunchpadAlerts"
        :state="state"
        class="relative z-10"
        @notify="notify"
        @open-ext-drawer="openExtDrawer"
        @open-settings="openSettings"
      />

      <!-- Explicit Live Canvas Running Strip on Launchpad -->
      <div
        v-if="liveCanvasEnabled"
        class="relative z-10 px-4 py-1.5 border-b flex items-center justify-between gap-2 shrink-0 text-[11.5px]"
        :class="
          liveCapture?.last_error
            ? 'bg-[var(--ddt-danger-bg)] border-[var(--ddt-danger-border)] text-[var(--ddt-danger-text)]'
            : 'bg-emerald-500/10 border-emerald-500/25 text-[var(--ddt-text-primary)]'
        "
      >
        <div class="flex items-center gap-2 min-w-0">
          <span
            class="w-2 h-2 rounded-full shrink-0"
            :class="
              liveCapture?.last_error
                ? 'bg-rose-500'
                : liveCapture?.running
                  ? 'bg-emerald-500 ring-2 ring-emerald-500/30'
                  : 'bg-sky-500'
            "
          />
          <span class="truncate">
            <template v-if="liveCapture?.last_error">
              直播画布异常：{{ liveCapture.last_error }}
            </template>
            <template v-else-if="liveCapture?.running">
              直播画布运行中（{{ liveCapture.canvas_width || 1000 }}×{{ liveCapture.canvas_height || 600 }} · GPU 显存直出）· 下播后可一键关闭
            </template>
            <template v-else>
              直播画布已在后台待命（{{ liveCapture?.canvas_width || 1000 }}×{{ liveCapture?.canvas_height || 600 }}）· 不开播时建议关闭，或直接用区域采集（零开销）
            </template>
          </span>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] text-[11px] cursor-pointer transition"
            @click="openSettings(STREAMER_ENABLED ? 'live_capture' : 'streaming')"
          >
            画布设置
          </button>
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-rose-500/40 bg-rose-500/15 hover:bg-rose-500/25 text-rose-600 dark:text-rose-400 font-medium text-[11px] cursor-pointer transition"
            @click="onStopLiveCanvas"
          >
            一键关闭
          </button>
        </div>
      </div>

      <!-- Secondary Navigation & Density Bar (Quick Group Jump + Collapse All + Cards/Compact Toggle) -->
      <div
        v-if="sections.length > 0 || sessions.length > 0"
        class="relative z-10 px-4 py-1.5 bg-[var(--ddt-bg-panel)] border-b border-[var(--ddt-border)] flex flex-wrap items-center justify-between gap-2 shrink-0"
      >
        <div
          v-if="visibleGroups.length > 3"
          class="flex items-center gap-1 overflow-x-auto thin-scroll min-w-0 flex-1 py-0.5"
        >
          <button
            v-for="g in visibleGroups"
            :key="`jump:${g.id}`"
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] whitespace-nowrap shrink-0 flex items-center gap-1 cursor-pointer transition"
            :class="
              !g.collapsed
                ? 'border-[var(--ddt-accent-border)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
                : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)] hover:text-[var(--ddt-text-primary)]'
            "
            :title="`快速定位并展开「${g.name}」`"
            @click="jumpToGroup(g)"
          >
            <span class="max-w-[120px] truncate">{{ g.name }}</span>
            <span class="font-mono text-[10px] text-[var(--ddt-text-muted)]">{{ accountsInGroup(g.id).length }}</span>
          </button>
        </div>
        <div v-else class="text-[11px] text-[var(--ddt-text-muted)] truncate">
          {{ visibleGroups.length }} 个分组 · {{ totalMatchedAccounts }} 个账号
        </div>

        <div class="flex flex-wrap items-center gap-1.5 min-w-0">
          <button
            v-if="!isMacOS && runningCount" type="button"
            class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-on-active)] text-[11px] flex items-center gap-1 cursor-pointer"
            title="管理全部在线窗口，不受搜索和分组筛选影响"
            @click.stop="openAllWindows($event)"
          >
            <Icon name="monitor" :size="12" /> 全部窗口 ({{ runningCount }})
          </button>
          <button
            v-if="canRelaunchLastSquad"
            type="button"
            class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] hover:bg-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] hover:text-[var(--ddt-text-on-accent)] text-[11px] font-medium flex items-center gap-1 cursor-pointer transition"
            :title="`一键重开上次多开的 ${lastSquadAccounts.length} 个账号：${lastSquadSummaryTitle}`"
            :disabled="batchLaunching"
            @click="onRelaunchLastSquad"
          >
            <Icon name="history" :size="12" />
            <span>重开上次 {{ lastSquadAccounts.length }} 个</span>
          </button>

          <button
            type="button"
            class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border text-[11px] flex items-center gap-1 cursor-pointer transition"
            :class="
              isMultiSelecting
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] font-medium'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            title="开启多选模式，一次勾选多个账号批量登录（平时也可直接 Ctrl/Shift+单击多选）"
            @click="toggleMultiSelectMode"
          >
            <Icon name="check-square" :size="12" />
            <span>{{ isMultiSelecting ? `多选中 (${selectedAccountIds.length})` : '多选开号' }}</span>
          </button>

          <button
            type="button"
            class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] flex items-center gap-1 cursor-pointer transition"
            v-if="canCollapseAll"
            :title="anyGroupExpanded ? '一键折叠全部分组' : '一键展开全部分组'"
            @click="onCollapseAllGroups"
          >
            <Icon name="collapse-all" :size="12" />
            <span>{{ anyGroupExpanded ? '全部折叠' : '全部展开' }}</span>
          </button>

          <div
            class="flex items-center bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] p-0.5 rounded-[var(--ddt-radius-sm)]"
            title="切换账号显示视图密度"
          >
            <button
              type="button"
              class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center gap-1 cursor-pointer transition"
              :class="
                launchpadViewMode === 'cards'
                  ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                  : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
              "
              @click="setLaunchpadViewMode('cards')"
            >
              <Icon name="grid" :size="11" />
              <span>卡片</span>
            </button>
            <button
              type="button"
              class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center gap-1 cursor-pointer transition"
              :class="
                launchpadViewMode === 'compact'
                  ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                  : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
              "
              @click="setLaunchpadViewMode('compact')"
            >
              <Icon name="list" :size="11" />
              <span>紧凑</span>
            </button>
          </div>
        </div>
      </div>

      <!-- Main Virtualized Tiled Grid / Compact List Workspace -->
      <div
        ref="explorerRef"
        data-ddt-part="workbench"
        data-ddt-guard="scroll"
        tabindex="0"
        class="relative z-10 flex-1 min-h-0 overflow-y-auto thin-scroll px-5 py-4 bg-[var(--ddt-bg-workbench)] focus:outline-none"
        @keydown="onExplorerKeydown"
        @scroll="onExplorerScroll"
      >
        <div class="max-w-[1440px] mx-auto">
          <div v-if="state && showingTeams && !teams.length" class="mt-12 mx-auto max-w-[420px] text-center space-y-3">
            <Icon name="layers" :size="28" class="mx-auto text-[var(--ddt-accent)]" />
            <div class="text-sm font-medium">暂无分组</div>
            <div class="text-xs text-[var(--ddt-text-secondary)]">从已有账号中选择成员，支持跨区服组队，同一账号可加入多个分组。</div>
            <button type="button" class="px-3 py-1.5 bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] cursor-pointer" @click="editTeam()">新建分组</button>
          </div>
          <div
            v-else-if="state && !showingTeams && groups.length === 0"
            data-ddt-part="account-card"
            class="mt-8 mx-auto max-w-[500px] p-6 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-md)] text-center space-y-3"
          >
            <div class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">尚未创建分组或录入账号</div>
            <div class="text-[12px] text-[var(--ddt-text-secondary)] leading-relaxed">
              可直接添加账号、文本批量导入，或一键读取糖果浏览器配置文件勾选导入。
            </div>
            <div class="flex flex-wrap items-center justify-center gap-2 pt-1">
              <button
                type="button"
                class="px-3.5 py-1.5 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium rounded-[var(--ddt-radius-sm)] flex items-center gap-1.5 cursor-pointer"
                @click="openCreateAccount()"
              >
                <Icon name="plus" :size="13" />
                <span>直接添加账号</span>
              </button>
              <button
                type="button"
                class="px-3 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] flex items-center gap-1.5 cursor-pointer"
                @click="openBatchImport()"
              >
                <Icon name="import" :size="13" />
                <span>导入账号</span>
              </button>
              <button
                type="button"
                class="px-3 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] cursor-pointer"
                @click="openCreateGroup()"
              >
                新建分组
              </button>
            </div>
          </div>

          <div v-else-if="visibleGroups.length === 0" class="mt-8 text-center space-y-2">
            <div class="text-[var(--ddt-text-secondary)]">未找到匹配「{{ searchQuery.trim() }}」的分组或账号</div>
            <button type="button" class="text-[var(--ddt-accent)] cursor-pointer" @click="searchQuery = ''">清空搜索</button>
          </div>

          <!-- Case C: Virtualized Server Group Sections & Account Cards / Compact Rows -->
          <div
            v-else
            class="relative w-full"
            :style="{ height: `${launchpadVirtual.totalHeight}px` }"
          >
            <template v-for="row in launchpadVisibleRows" :key="row.key">
              <!-- Virtual Row 1: Group Section Header -->
              <div
                v-if="row.kind === 'group-header'"
                :data-drag-group-el="row.group.id"
                data-ddt-part="group-header"
                class="absolute left-0 right-0 group flex items-center justify-between gap-2 pb-1 border-b border-[var(--ddt-border)] transition-opacity"
                :class="drag.dragKind.value === 'group' && drag.dragGroupId.value === row.group.id ? 'opacity-50' : ''"
                :style="{ top: `${row.top}px`, height: `${row.height - 6}px` }"
                @pointerdown="drag.onGroupPointerDown($event, row.group.id, row.group.name)"
              >
                <div
                  v-if="drag.groupDropTarget.value?.groupId === row.group.id"
                  class="absolute inset-x-0 h-[2px] bg-[var(--ddt-accent)] rounded-full pointer-events-none z-20"
                  :class="drag.groupDropTarget.value.position === 'before' ? '-top-[4px]' : '-bottom-[4px]'"
                >
                  <span class="absolute -left-1 -top-[3px] w-2 h-2 rounded-full bg-[var(--ddt-accent)]" />
                </div>

                <div
                  class="flex items-center gap-1.5 min-w-0 py-0.5"
                  :class="!searchQuery.trim() && sections.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer'"
                  :title="!searchQuery.trim() && sections.length > 1 ? '点击折叠/展开 · 拖拽可调整分组顺序' : '点击折叠/展开'"
                  @click="onToggleGroupCollapse(row.group)"
                >
                  <Icon
                    v-if="!searchQuery.trim() && sections.length > 1"
                    name="grip"
                    :size="12"
                    class="text-[var(--ddt-text-muted)] opacity-60 group-hover:opacity-100 shrink-0"
                  />
                  <Icon
                    :name="row.group.collapsed && !debouncedSearch.trim() ? 'chev-right' : 'chev-down'"
                    :size="14"
                    class="text-[var(--ddt-text-secondary)]"
                  />
                  <span v-if="showingTeams && !isMacOS" title="对应 Windows 任务栏图标上的编号" class="shrink-0 text-[11px] font-semibold tabular-nums text-[var(--ddt-accent)]">#{{ row.group.sort_order + 1 }}</span>
                  <span class="text-[13px] font-semibold text-[var(--ddt-text-primary)] truncate">{{ row.group.name }}</span>
                  <span
                    v-if="!showingTeams && groupChannel(row.group) !== '7road_classic'"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0"
                    :class="channelBadgeClass(groupChannel(row.group), { border: true })"
                  >
                    {{ groupLaunchpadTagText(row.group) }}
                  </span>
                  <span
                    v-else-if="!showingTeams && row.group.name !== groupFullLabel(row.group)"
                    class="px-1.5 py-0.5 bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)] rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0"
                  >
                    {{ groupBadgeText(row.group) }}
                  </span>
                  <span class="text-[11px] font-mono text-[var(--ddt-text-muted)] shrink-0">
                    {{ showingTeams && !debouncedSearch ? (sectionActions.get(row.group.id)?.running || 0) + '/' : '' }}{{ row.count }}
                  </span>
                </div>

                <div class="flex items-center gap-1 shrink-0" @click.stop>
                  <button
                    v-if="sectionActions.get(row.group.id)?.launch"
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-1 cursor-pointer transition"
                    :title="sectionActions.get(row.group.id)?.title"
                    @click="onLaunchGroup(row.group.id)"
                  >
                    <Icon name="play" :size="10" class="text-[var(--ddt-accent)]" />
                    <span>{{ sectionActions.get(row.group.id)?.launch === 'transfer' ? '接管账号' : '全组登录' }}</span>
                  </button>
                  <button v-if="!isMacOS && sectionActions.get(row.group.id)?.running" type="button"
                    class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer flex items-center gap-1 text-[11px]" title="管理本组游戏窗口"
                    @click.stop="openWindowMenu($event, sectionIds(row.group.id), row.group.id)">
                    <Icon name="grid" :size="12" /> 窗口管理
                  </button>
                  <button v-if="showingTeams" type="button" class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer flex items-center gap-1 text-[11px]"
                    title="添加已有账号、重命名或解散分组" @click="editTeam(row.group.id)">
                    <Icon name="edit" :size="12" /> 编辑成员
                  </button>
                  <button
                    v-if="!showingTeams"
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-1 cursor-pointer transition"
                    title="添加账号到此分组"
                    @click="openCreateAccount(row.group.id, row.group.server_key, groupChannel(row.group))"
                  >
                    <Icon name="plus" :size="12" />
                    <span>添加</span>
                  </button>
                  <button
                    v-if="!showingTeams"
                    type="button"
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-1 cursor-pointer transition"
                    title="导入账号到此分组（支持文本批量 / 糖果配置 / 同渠道复用）"
                    @click="openBatchImport(row.group.id, row.group.server_key, groupChannel(row.group), 'text')"
                  >
                    <Icon name="import" :size="12" />
                    <span>导入</span>
                  </button>
                  <button
                    v-if="!showingTeams"
                    type="button"
                    class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
                    title="重命名或修改分组渠道/区服"
                    @click="openEditGroup(row.group)"
                  >
                    <Icon name="edit" :size="12" />
                  </button>
                  <button
                    v-if="!showingTeams"
                    type="button"
                    class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer transition"
                    :class="confirmDeleteKey === `group:${row.group.id}` ? 'text-[var(--ddt-danger-text)] font-medium bg-[var(--ddt-danger-bg)]' : 'text-[var(--ddt-text-muted)]'"
                    title="删除分组（组内账号也会一并移除）"
                    @click="requestDelete('group', row.group.id)"
                  >
                    <span v-if="confirmDeleteKey === `group:${row.group.id}`" class="text-[11px]">确认删除</span>
                    <Icon v-else name="trash" :size="12" />
                  </button>
                </div>
              </div>

              <!-- Virtual Row 2: Account Cards Grid Row -->
              <div
                v-else-if="row.kind === 'card-row'"
                class="absolute left-0 right-0 grid gap-2.5"
                :style="{
                  top: `${row.top}px`,
                  height: `${row.height - 10}px`,
                  gridTemplateColumns: `repeat(${launchpadCols}, minmax(0, 1fr))`,
                }"
              >
                <div
                  v-for="a in row.items"
                  :key="a.id"
                  :data-acc-id="a.id"
                  :data-drag-acc-group="row.group.id"
                  data-ddt-part="account-card"
                  :data-ddt-state="isAccountChecked(a.id) || isSelectedRow(a.id, row.group.id) ? 'selected' : undefined"
                  class="group/card relative h-[86px] px-3 py-2.5 border rounded-[var(--ddt-radius-md)] flex flex-col justify-between gap-1.5 cursor-pointer transition"
                  :class="
                    drag.dragKind.value === 'account' && drag.dragGroupId.value === row.group.id && drag.dragAccountId.value === a.id
                      ? 'border-dashed border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] opacity-65'
                      : isAccountChecked(a.id) || (!isMultiSelecting && isSelectedRow(a.id, row.group.id))
                        ? 'bg-[var(--ddt-bg-active-soft)] border-[var(--ddt-accent)] shadow-[var(--ddt-shadow-card)]'
                        : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] hover:border-[var(--ddt-accent-border)] hover:shadow-[var(--ddt-shadow-card)]'
                  "
                  :title="
                    multiSelectMode
                      ? '单击勾选 / 取消勾选（右键或点底部批量登录）'
                      : '单击选中或显示游戏 · 双击登录 · 中键后台登录 · Ctrl/Shift 多选（右键更多操作）'
                  "
                  @pointerdown="onAccountPointerDown($event, row.group.id, a.id, accountCardTitle(a))"
                  @click="onAccountClick($event, a, row.group.id)"
                  @dblclick="onAccountDblClick(a)"
                  @mousedown="onAccountMiddleDown"
                  @auxclick="onAccountAuxClick($event, a, row.group.id)"
                  @contextmenu.prevent="openAccountContextMenu($event, a, row.group.id)"
                >
                  <div class="flex items-start justify-between gap-2 min-w-0">
                    <div class="flex items-start gap-2 min-w-0 flex-1">
                      <button
                        type="button"
                        class="mt-0.5 w-[15px] h-[15px] rounded-[3px] border flex items-center justify-center shrink-0 cursor-pointer transition"
                        :class="
                          isAccountChecked(a.id)
                            ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] opacity-100'
                            : isMultiSelecting
                              ? 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] hover:border-[var(--ddt-accent)] opacity-100'
                              : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] hover:border-[var(--ddt-accent)] opacity-0 group-hover/card:opacity-100'
                        "
                        :title="isAccountChecked(a.id) ? '取消勾选' : '勾选加入批量登录'"
                        @pointerdown.stop
                        @click.stop="toggleAccountChecked(a.id, row.group.id)"
                        @dblclick.stop
                      >
                        <Icon v-if="isAccountChecked(a.id)" name="check" :size="10" />
                      </button>
                      <div class="min-w-0 flex-1">
                        <div class="text-[13px] font-semibold text-[var(--ddt-text-primary)] flex items-center gap-1 min-w-0">
                          <span class="truncate">{{ accountCardTitle(a) }}</span>
                          <Icon
                            v-if="accountShieldState(a)"
                            name="shield"
                            :size="11"
                            class="shrink-0 transition-colors"
                            :class="accountShieldClass(accountShieldState(a))"
                            :title="accountShieldTitle(a, accountShieldState(a))"
                          />
                        </div>
                        <div
                          v-if="accountCardSub(a)"
                          class="text-[11px] font-mono text-[var(--ddt-text-muted)] truncate mt-0.5"
                        >
                          {{ accountCardSub(a) }}
                        </div>
                      </div>
                    </div>
                    <div class="flex items-center gap-1 shrink-0">
                      <span
                        v-if="accountRecentRoleStatus(a.id)"
                        class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium flex items-center gap-1 shrink-0"
                        :class="
                          accountRecentRoleStatus(a.id)?.online
                            ? 'bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] border border-[var(--ddt-danger-border)]'
                            : 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border border-[var(--ddt-success-border)]'
                        "
                        :title="formatRoleStatusTooltip(accountRecentRoleStatus(a.id)!)"
                      >
                        <span
                          class="w-1.5 h-1.5 rounded-full"
                          :class="accountRecentRoleStatus(a.id)?.online ? 'bg-current' : 'bg-emerald-500'"
                        />
                        <span>{{ accountRecentRoleStatus(a.id)?.online ? '在线' : '离线' }}</span>
                      </span>
                      <span
                        class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium shrink-0"
                        :class="channelBadgeClass(accountChannel(a), { border: true })"
                      >
                        {{ memberBadge(a) }}
                      </span>
                    </div>
                  </div>

                  <div class="flex items-center justify-between gap-1.5 pt-1 border-t border-[var(--ddt-border-subtle)]">
                    <div class="flex items-center gap-1.5 text-[11px] text-[var(--ddt-text-muted)] min-w-0 truncate">
                      <span v-if="sessionByAccount[a.id]" class="flex items-center gap-1 min-w-0">
                        <span class="w-1.5 h-1.5 rounded-full shrink-0" :class="stageDotClass(sessionByAccount[a.id])" />
                        <span class="truncate" :title="runningTeamLabel(a.id, row.group.id)">{{ runningTeamLabel(a.id, row.group.id) || accountCardDefaultHint(a) }}</span>
                      </span>
                      <span v-else-if="a.role_grade" class="px-1 bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] rounded-[var(--ddt-radius-sm)] font-mono">
                        Lv.{{ a.role_grade }}
                      </span>
                      <span v-if="!sessionByAccount[a.id] && a.role_fight_power" class="truncate">
                        战力 {{ formatFightPower(a.role_fight_power) }}
                      </span>
                      <span v-else-if="!sessionByAccount[a.id] && formatLastLogin(a.last_login_at)" class="truncate">
                        {{ formatLastLogin(a.last_login_at) }}
                      </span>
                      <span v-else-if="!sessionByAccount[a.id] && !a.role_grade" class="text-[var(--ddt-text-muted)] truncate">
                        {{ accountCardDefaultHint(a) }}
                      </span>
                    </div>

                    <div class="flex items-center gap-0.5 shrink-0" @click.stop @dblclick.stop>
                      <TeamSessionActions v-if="sessionByAccount[a.id]" :session="sessionByAccount[a.id]"
                        :turn="isTurnAlert(sessionByAccount[a.id]) ? sessionTurnRemaining(sessionByAccount[a.id]) : 0"
                        @activate="onActivateSession(sessionByAccount[a.id].id)" @retry="onLaunchAccount(a.id, true, row.group.id)"
                        @mute="onToggleMute(sessionByAccount[a.id])" @close="onCloseSession(sessionByAccount[a.id].id)"
                        @menu="openSessionContextMenu($event, sessionByAccount[a.id])" />
                      <template v-else>
                        <button
                          type="button"
                          class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer transition"
                          :class="isSelectedRow(a.id, row.group.id) ? 'opacity-90' : 'opacity-0 group-hover/card:opacity-100'"
                          title="编辑账号"
                          @click="openEditAccount(a)"
                        >
                          <Icon name="edit" :size="12" />
                        </button>
                        <button
                          v-if="!showingTeams"
                          type="button"
                          class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer transition"
                          :class="
                            confirmDeleteKey === `account:${a.id}`
                              ? 'text-[var(--ddt-danger-text)] font-medium opacity-100 bg-[var(--ddt-danger-bg)]'
                              : isSelectedRow(a.id, row.group.id)
                                ? 'opacity-90 text-[var(--ddt-text-secondary)]'
                                : 'opacity-0 group-hover/card:opacity-100 text-[var(--ddt-text-secondary)]'
                          "
                          title="删除账号"
                          @click="requestDelete('account', a.id)"
                        >
                          <span v-if="confirmDeleteKey === `account:${a.id}`" class="text-[11px]">确认</span>
                          <Icon v-else name="trash" :size="12" />
                        </button>
                        <button
                          v-if="a.has_secondary_password"
                          type="button"
                          class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
                          :class="
                            copiedSecKey === `acc:${a.id}`
                              ? 'text-[var(--ddt-success-text)] opacity-100'
                              : 'text-[var(--ddt-text-secondary)] opacity-80 hover:opacity-100 hover:text-[var(--ddt-accent)]'
                          "
                          title="一键复制二级密码"
                          @click="onCopyAccountSecondaryPassword(a)"
                        >
                          <Icon :name="copiedSecKey === `acc:${a.id}` ? 'check' : 'key'" :size="12" />
                        </button>
                        <button
                          type="button"
                          data-ddt-guard="keep-inline"
                          :disabled="Boolean(roleStatusCheckingIds[a.id])"
                          class="ml-0.5 px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border border-[var(--ddt-accent-border)] hover:bg-[var(--ddt-accent)] hover:text-[var(--ddt-text-on-accent)] hover:border-[var(--ddt-accent)] disabled:opacity-60 flex items-center gap-1 cursor-pointer transition"
                          :title="roleStatusCheckingIds[a.id] ? '正在检测角色在线状态…' : '一键登录此账号'"
                          @click="onLaunchAccount(a.id, true, row.group.id)"
                        >
                          <Icon name="play" :size="10" />
                          <span>{{ roleStatusCheckingIds[a.id] ? '检测中' : '登录' }}</span>
                        </button>
                      </template>
                    </div>
                  </div>
                </div>
              </div>

              <!-- Virtual Row 3: Compact List Account Row (High-Density Mode for 1,000+ Accounts) -->
              <div
                v-else-if="row.kind === 'compact-row'"
                :data-acc-id="row.account.id"
                :data-drag-acc-group="row.group.id"
                data-ddt-part="account-card"
                :data-ddt-state="isAccountChecked(row.account.id) || isSelectedRow(row.account.id, row.group.id) ? 'selected' : undefined"
                class="group/card absolute left-0 right-0 px-3 border-b border-[var(--ddt-border-subtle)] flex items-center justify-between gap-3 cursor-pointer transition"
                :class="
                  drag.dragKind.value === 'account' && drag.dragGroupId.value === row.group.id && drag.dragAccountId.value === row.account.id
                    ? 'border border-dashed border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] opacity-65'
                    : isAccountChecked(row.account.id) || (!isMultiSelecting && isSelectedRow(row.account.id, row.group.id))
                      ? 'bg-[var(--ddt-bg-active-soft)] text-[var(--ddt-text-on-active)]'
                      : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)]'
                "
                :style="{ top: `${row.top}px`, height: `${row.height}px` }"
                :title="
                  multiSelectMode
                    ? '单击勾选 / 取消勾选（右键或点底部批量登录）'
                    : '单击选中或显示游戏 · 双击登录 · 中键后台登录 · Ctrl/Shift 多选（右键更多操作）'
                "
                @pointerdown="onAccountPointerDown($event, row.group.id, row.account.id, accountCardTitle(row.account))"
                @click="onAccountClick($event, row.account, row.group.id)"
                @dblclick="onAccountDblClick(row.account)"
                @mousedown="onAccountMiddleDown"
                @auxclick="onAccountAuxClick($event, row.account, row.group.id)"
                @contextmenu.prevent="openAccountContextMenu($event, row.account, row.group.id)"
              >
                <div class="flex items-center gap-2 min-w-0 flex-1">
                  <button
                    type="button"
                    class="w-[14px] h-[14px] rounded-[3px] border flex items-center justify-center shrink-0 cursor-pointer transition"
                    :class="
                      isAccountChecked(row.account.id)
                        ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] opacity-100'
                        : isMultiSelecting
                          ? 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] hover:border-[var(--ddt-accent)] opacity-100'
                          : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] hover:border-[var(--ddt-accent)] opacity-0 group-hover/card:opacity-100'
                    "
                    :title="isAccountChecked(row.account.id) ? '取消勾选' : '勾选加入批量登录'"
                    @pointerdown.stop
                    @click.stop="toggleAccountChecked(row.account.id, row.group.id)"
                    @dblclick.stop
                  >
                    <Icon v-if="isAccountChecked(row.account.id)" name="check" :size="9" />
                  </button>
                  <span class="text-[12px] font-medium text-[var(--ddt-text-primary)] truncate max-w-[30%]">
                    {{ accountCardTitle(row.account) }}
                  </span>
                  <Icon
                    v-if="accountShieldState(row.account)"
                    name="shield"
                    :size="11"
                    class="shrink-0 transition-colors"
                    :class="accountShieldClass(accountShieldState(row.account))"
                    :title="accountShieldTitle(row.account, accountShieldState(row.account))"
                  />
                  <span
                    v-if="accountRecentRoleStatus(row.account.id)"
                    class="px-1 py-0.2 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium flex items-center gap-1 shrink-0"
                    :class="
                      accountRecentRoleStatus(row.account.id)?.online
                        ? 'bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] border border-[var(--ddt-danger-border)]'
                        : 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border border-[var(--ddt-success-border)]'
                    "
                    :title="formatRoleStatusTooltip(accountRecentRoleStatus(row.account.id)!)"
                  >
                    <span
                      class="w-1.5 h-1.5 rounded-full"
                      :class="accountRecentRoleStatus(row.account.id)?.online ? 'bg-current' : 'bg-emerald-500'"
                    />
                    <span>{{ accountRecentRoleStatus(row.account.id)?.online ? '在线' : '离线' }}</span>
                  </span>
                  <span v-if="showingTeams" class="shrink-0 text-[11px] px-1 rounded-[var(--ddt-radius-sm)]" :class="channelBadgeClass(accountChannel(row.account))">{{ memberBadge(row.account) }}</span>
                  <span v-if="runningTeamLabel(row.account.id, row.group.id)" class="text-[10px] text-[var(--ddt-text-muted)] truncate max-w-[18%]" :title="runningTeamLabel(row.account.id, row.group.id)">{{ runningTeamLabel(row.account.id, row.group.id) }}</span>
                  <span
                    v-if="accountCardSub(row.account)"
                    class="text-[11px] font-mono text-[var(--ddt-text-muted)] truncate max-w-[26%]"
                  >
                    {{ accountCardSub(row.account) }}
                  </span>
                  <span v-if="row.account.role_grade" class="px-1 bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] rounded-[var(--ddt-radius-sm)] font-mono text-[10px] shrink-0">
                    Lv.{{ row.account.role_grade }}
                  </span>
                  <span v-if="row.account.role_fight_power" class="text-[11px] text-[var(--ddt-text-muted)] truncate shrink-0">
                    战力 {{ formatFightPower(row.account.role_fight_power) }}
                  </span>
                  <span v-else-if="formatLastLogin(row.account.last_login_at)" class="text-[11px] text-[var(--ddt-text-muted)] truncate shrink-0">
                    {{ formatLastLogin(row.account.last_login_at) }}
                  </span>
                </div>

                <div class="flex items-center gap-1 shrink-0" @click.stop @dblclick.stop>
                  <TeamSessionActions v-if="sessionByAccount[row.account.id]" :session="sessionByAccount[row.account.id]"
                    :turn="isTurnAlert(sessionByAccount[row.account.id]) ? sessionTurnRemaining(sessionByAccount[row.account.id]) : 0"
                    @activate="onActivateSession(sessionByAccount[row.account.id].id)" @retry="onLaunchAccount(row.account.id, true, row.group.id)"
                    @mute="onToggleMute(sessionByAccount[row.account.id])" @close="onCloseSession(sessionByAccount[row.account.id].id)"
                    @menu="openSessionContextMenu($event, sessionByAccount[row.account.id])" />
                  <template v-else>
                    <button
                      type="button"
                      class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] cursor-pointer transition"
                      :class="isSelectedRow(row.account.id, row.group.id) ? 'opacity-90' : 'opacity-0 group-hover/card:opacity-100'"
                      title="编辑账号"
                      @click="openEditAccount(row.account)"
                    >
                      <Icon name="edit" :size="12" />
                    </button>
                    <button
                      v-if="!showingTeams"
                      type="button"
                      class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer transition"
                      :class="
                        confirmDeleteKey === `account:${row.account.id}`
                          ? 'text-[var(--ddt-danger-text)] font-medium opacity-100 bg-[var(--ddt-danger-bg)]'
                          : isSelectedRow(row.account.id, row.group.id)
                            ? 'opacity-90 text-[var(--ddt-text-secondary)]'
                            : 'opacity-0 group-hover/card:opacity-100 text-[var(--ddt-text-secondary)]'
                      "
                      title="删除账号"
                      @click="requestDelete('account', row.account.id)"
                    >
                      <span v-if="confirmDeleteKey === `account:${row.account.id}`" class="text-[11px]">确认</span>
                      <Icon v-else name="trash" :size="12" />
                    </button>
                    <button
                      v-if="row.account.has_secondary_password"
                      type="button"
                      class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-subtle)] cursor-pointer transition"
                      :class="
                        copiedSecKey === `acc:${row.account.id}`
                          ? 'text-[var(--ddt-success-text)] opacity-100'
                          : 'text-[var(--ddt-text-secondary)] opacity-80 hover:opacity-100 hover:text-[var(--ddt-accent)]'
                      "
                      title="一键复制二级密码"
                      @click="onCopyAccountSecondaryPassword(row.account)"
                    >
                      <Icon :name="copiedSecKey === `acc:${row.account.id}` ? 'check' : 'key'" :size="12" />
                    </button>
                    <button
                      type="button"
                      data-ddt-guard="keep-inline"
                      :disabled="Boolean(roleStatusCheckingIds[row.account.id])"
                      class="ml-0.5 px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border border-[var(--ddt-accent-border)] hover:bg-[var(--ddt-accent)] hover:text-[var(--ddt-text-on-accent)] hover:border-[var(--ddt-accent)] disabled:opacity-60 flex items-center gap-1 cursor-pointer transition"
                      :title="roleStatusCheckingIds[row.account.id] ? '正在检测角色在线状态…' : '一键登录此账号'"
                      @click="onLaunchAccount(row.account.id, true, row.group.id)"
                    >
                      <Icon name="play" :size="10" />
                      <span>{{ roleStatusCheckingIds[row.account.id] ? '检测中' : '登录' }}</span>
                    </button>
                  </template>
                </div>
              </div>

              <!-- Virtual Row 4: Empty Group Placeholder -->
              <div
                v-else
                class="absolute left-0 right-0 flex items-center gap-2"
                :style="{ top: `${row.top}px`, height: `${row.height - 8}px` }"
              >
                <button
                  type="button"
                  class="h-full px-4 rounded-[var(--ddt-radius-md)] border border-dashed border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] hover:border-[var(--ddt-accent)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] flex items-center justify-center gap-1.5 cursor-pointer transition"
                  :class="launchpadViewMode === 'cards' ? 'w-[240px]' : 'w-auto'"
                  @click="showingTeams ? editTeam(row.group.id) : openCreateAccount(row.group.id, row.group.server_key, groupChannel(row.group))"
                >
                  <Icon name="plus" :size="14" />
                  <span class="font-medium">添加到 {{ row.group.name }}</span>
                </button>
                <button
                  v-if="!showingTeams"
                  type="button"
                  class="h-full px-3.5 rounded-[var(--ddt-radius-md)] border border-dashed border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] hover:border-[var(--ddt-accent)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] flex items-center justify-center gap-1.5 cursor-pointer transition text-[12px]"
                  @click="openBatchImport(row.group.id, row.group.server_key, groupChannel(row.group), 'channel')"
                >
                  <Icon name="layers" :size="13" />
                  <span>从同渠道复用账号</span>
                </button>
              </div>
            </template>
          </div>
        </div>
      </div>

      <!-- Launchpad Bottom Multi-Select Action Bar -->
      <div
        v-if="isMultiSelecting"
        class="relative z-10 px-4 py-2 border-t border-[var(--ddt-border)] bg-[var(--ddt-bg-toolbar)] flex items-center justify-between gap-3 shrink-0"
      >
        <div class="flex items-center gap-2 min-w-0 text-[12px]">
          <Icon name="check-square" :size="14" class="text-[var(--ddt-accent)] shrink-0" />
          <span class="font-medium text-[var(--ddt-text-primary)] shrink-0">
            {{ selectedAccountIds.length > 0 ? `已选 ${selectedAccountIds.length} 个账号` : '多选模式' }}
          </span>
          <span class="text-[11px] text-[var(--ddt-text-muted)] truncate">
            {{
              selectedAccountIds.length > 0 ? 'Ctrl 跳选 · Shift 连选 · Esc 取消' : '单击账号卡片勾选'
            }}
          </span>
        </div>
        <div class="flex flex-wrap items-center gap-1.5 min-w-0">
          <button v-if="selectedAccountIds.length" type="button" class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer flex items-center gap-1 text-[11px]" title="添加到分组"
            @click="editTeam(undefined, sortAccountIdsByVisibleOrder(selectedAccountIds))">
            <Icon name="folder-plus" :size="13" /> 添加到分组
          </button>
          <button v-if="!isMacOS && selectionActions.running" type="button" class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer flex items-center gap-1 text-[11px]"
            title="管理已选游戏窗口" @click.stop="openSelectedWindows($event, sortAccountIdsByVisibleOrder(selectedAccountIds), selectedSectionId)">
            <Icon name="grid" :size="12" /> 窗口管理
          </button>
          <button
            type="button"
            class="h-[28px] px-3 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium text-[12px] flex items-center gap-1.5 cursor-pointer disabled:opacity-45 disabled:pointer-events-none transition"
            v-if="selectionActions.launch"
            :title="selectionActions.title"
            :disabled="batchLaunching"
            @click="onLaunchSelectedBatch(true)"
          >
            <Icon name="play" :size="11" />
            <span>{{ selectionActions.launch === 'transfer' ? '接管账号' : '批量登录' }}</span>
          </button>
          <button
            type="button"
            class="h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] text-[12px] cursor-pointer transition"
            @click="clearMultiSelect"
          >
            退出多选
          </button>
        </div>
      </div>

      <PowerTable
        v-if="prefs?.power_table_enabled && prefs?.power_table_mode !== 'float'"
        :state="state"
        mode="dock"
        class="relative z-10 max-h-[260px] shrink-0"
      />
    </template>

    <!-- ==================== COLLAPSED 54px RAIL (2x2 FOUR-CHAR STAMPS) ==================== -->
    <template v-else-if="isCollapsed">
      <div
        data-ddt-part="sidebar-rail"
        data-ddt-state="collapsed"
        class="relative z-10 w-[54px] shrink-0 h-full flex flex-col items-center justify-between py-2 px-1"
      >
        <div
          data-ddt-guard="scroll"
          ref="sessionsRef"
          class="flex flex-col items-center gap-1.5 w-full flex-1 min-h-0 overflow-y-auto thin-scroll"
          :class="drag.sessionOutside.value ? 'ring-1 ring-inset ring-[var(--ddt-accent)]' : ''"
          @scroll="scheduleChatAnchorSync"
        >
          <button
            data-ddt-guard="keep"
            class="w-[40px] h-[28px] rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center text-[var(--ddt-text-primary)] cursor-pointer"
            title="展开侧栏"
            @click="toggleCollapsed"
          >
            <Icon name="sidebar" :size="14" />
          </button>

          <div class="w-7 border-t border-[var(--ddt-border)] my-0.5" />

          <button
            v-for="(s, idx) in displayedSessions"
            :key="s.id"
            :data-rail-session-id="s.id"
            :data-session-id="s.id"
            :data-ddt-part="isTurnAlert(s) ? 'turn-alert' : 'rail-session'"
            :data-ddt-state="isTurnAlert(s) ? 'turn-alert' : s.active ? 'active' : s.stage === 'error' ? 'error' : undefined"
            :title="`${accountLabel(s.remark, s.username, s.role_nick)} · ${s.server_name} (Ctrl+${idx + 1} · ${tabDragHint(s)}中键退出)${s.stage === 'browser_login' ? ` · ${browserStageLabel(s.channel)}` : ''}${s.speed_enabled && s.effective_speed !== 1 ? ` · 变速 ${formatSpeedChip(s.effective_speed)}` : ''}${isLiveLockedSession(s.id) ? ' · 已锁定直播画面' : ''}${isTurnAlert(s) ? ` · 轮到出手 (${sessionTurnRemaining(s)}s)` : ''}${sessionUnreadChatCount(s) > 0 ? ` · ${sessionUnreadChatCount(s)} 条未读消息` : ''}`"
            class="relative w-[40px] h-[38px] rounded-[var(--ddt-radius-sm)] flex flex-col items-center justify-center transition shrink-0 cursor-pointer"
            :class="[
              drag.dragSessionId.value === s.id
                ? 'bg-[var(--ddt-accent-soft)] border border-dashed border-[var(--ddt-accent)] cursor-grabbing'
                : isTurnAlert(s)
                ? 'border-[1.5px] text-[var(--ddt-turn-text)] font-semibold turn-alert'
                : s.active
                  ? 'bg-[var(--ddt-bg-card)] border-[1.5px] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold shadow-sm'
                  : 'bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] text-[var(--ddt-text-primary)]',
            ]"
            @mouseenter="onChatRowEnter(s)"
            @mouseleave="onChatRowLeave(s)"
            @pointerdown="drag.onSessionPointerDown($event, s.id, accountLabel(s.remark, s.username, s.role_nick))"
            @click="onActivateSession(s.id)"
            @mousedown="onSessionMiddleDown"
            @auxclick="onSessionAuxClick($event, s.id)"
            @contextmenu.prevent="openSessionContextMenu($event, s)"
          >
            <Icon v-if="s.detached" name="external" :size="9" class="absolute top-0.5 right-0.5 text-[var(--ddt-accent)]" />
            <span v-if="s.active" class="absolute -left-[6px] inset-y-1.5 w-[3px] bg-[var(--ddt-accent)]" />
            <template v-if="buildFourCharStamp(s.remark, s.username, s.role_nick).mode === 'short'">
              <span class="text-[12px] leading-none tracking-tight">{{
                buildFourCharStamp(s.remark, s.username, s.role_nick).top
              }}</span>
            </template>
            <template v-else>
              <span class="text-[12px] leading-[13px] tracking-[0.5px] block">{{
                buildFourCharStamp(s.remark, s.username, s.role_nick).top
              }}</span>
              <span class="text-[12px] leading-[13px] tracking-[0.5px] block">{{
                buildFourCharStamp(s.remark, s.username, s.role_nick).bottom
              }}</span>
            </template>
            <span
              v-if="isTurnAlert(s)"
              data-ddt-part="turn-alert"
              class="absolute -top-1 -right-1 min-w-[16px] h-[14px] px-0.5 rounded-[2px] text-[10px] leading-[14px] font-mono font-semibold text-white text-center shadow-xs"
              :class="sessionTurnRemaining(s) <= 3 ? 'bg-red-600' : 'bg-orange-600'"
            >{{ sessionTurnRemaining(s) }}</span>
            <span
              v-else-if="s.stage === 'error'"
              class="absolute -top-0.5 -right-0.5 w-2 h-2 bg-red-600"
            />
            <span
              v-else-if="s.stage === 'browser_login'"
              class="absolute -top-0.5 -right-0.5 w-2 h-2 animate-pulse"
              :class="normalizeChannel(s.channel) === '4399_classic' ? 'bg-orange-500' : 'bg-sky-500'"
            />
            <span
              v-else-if="s.stage !== 'online'"
              class="absolute -top-0.5 -right-0.5 w-2 h-2 bg-amber-500 animate-pulse"
            />
            <span
              v-if="sessionUnreadChatCount(s) > 0"
              data-ddt-part="chat-red-dot"
              class="absolute min-w-[16px] h-[16px] px-1 rounded-full bg-red-600 text-white text-[10px] leading-[16px] font-semibold text-center shadow chat-red-dot"
              :class="isTurnAlert(s) ? '-bottom-1 -right-1' : '-top-1 -right-1'"
            >{{ sessionUnreadChatCount(s) > 99 ? '99' : sessionUnreadChatCount(s) }}</span>
            <span
              v-if="isLiveLockedSession(s.id)"
              class="absolute -bottom-0.5 -right-0.5 w-2 h-2 rounded-full bg-rose-500 ring-1 ring-[var(--ddt-bg-card)]"
              title="已锁定为直播输出画面"
            />
          </button>

          <button
            v-if="sessions.length === 0"
            class="w-[40px] h-[34px] rounded-[var(--ddt-radius-sm)] border border-dashed border-[var(--ddt-border-strong)] text-[var(--ddt-text-muted)] hover:bg-[var(--ddt-bg-card)] flex items-center justify-center cursor-pointer"
            title="展开选择账号"
            @click="toggleCollapsed"
          >
            <Icon name="plus" :size="14" />
          </button>
        </div>

        <div
          data-ddt-part="sidebar-footer"
          class="flex flex-col items-center gap-1.5 pt-2 border-t border-[var(--ddt-border)] w-full shrink-0"
          @contextmenu="openFooterContextMenu($event)"
        >
          <button
            v-if="activeSession?.has_secondary_password"
            type="button"
            class="w-[40px] h-[26px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition"
            :class="
              copiedSecKey === `sess:${activeSession.id}`
                ? 'border-[var(--ddt-success-border)] bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)]'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)]'
            "
            :title="`一键复制当前账号（${accountLabel(activeSession.remark, activeSession.username, activeSession.role_nick)}）的二级密码`"
            @click="onCopySessionSecondaryPassword(activeSession)"
          >
            <Icon :name="copiedSecKey === `sess:${activeSession.id}` ? 'check' : 'key'" :size="13" />
          </button>

          <component
            :is="edition.RailExtra"
            v-if="edition.RailExtra"
            :state="state"
            @notify="notify"
            @open-ext-drawer="openExtDrawer"
            @open-settings="openSettings"
          />

          <SpeedControl v-if="showSpeedModule" :state="state" :collapsed="true" @notify="notify" />

          <button
            v-if="showPowerTableModule"
            type="button"
            class="w-[40px] h-[26px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.power_table_enabled
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)]'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
            "
            :title="powerTableTitle"
            @click="togglePowerTable"
          >
            <Icon name="table" :size="13" />
          </button>

          <button
            v-if="showLabyrinthModule"
            type="button"
            class="relative w-[40px] h-[26px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.labyrinth_enabled
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)]'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
            "
            :title="labyrinthTitle"
            @click="toggleLabyrinth"
          >
            <Icon name="layers" :size="13" />
            <span
              v-if="activeSessionLabyrinth?.has_buff_data && !prefs?.labyrinth_enabled"
              class="absolute top-1 right-1.5 w-[5px] h-[5px] rounded-full bg-[var(--ddt-accent)]"
            />
          </button>

          <StreamerSidebarButton :state="state" variant="rail" />

          <button
            v-if="liveCanvasEnabled"
            type="button"
            class="relative w-[40px] h-[26px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition"
            :class="
              liveCapture?.last_error
                ? 'border-[var(--ddt-danger-border)] bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]'
                : 'border-emerald-500/40 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 hover:bg-rose-500/15 hover:border-rose-500/40 hover:text-rose-600 dark:hover:text-rose-400'
            "
            :title="
              liveCapture?.last_error
                ? `直播画布异常（点击一键关闭）：${liveCapture.last_error}`
                : liveCapture?.running
                  ? `直播画布运行中（${liveCapture.canvas_width || 1000}×${liveCapture.canvas_height || 600} · GPU）· 点击一键关闭`
                  : '直播画布待命中 · 点击一键关闭'
            "
            @click="onStopLiveCanvas"
          >
            <Icon name="video" :size="13" />
            <span
              class="absolute top-1 right-1.5 w-[5px] h-[5px] rounded-full"
              :class="liveCapture?.last_error ? 'bg-rose-500' : liveCapture?.running ? 'bg-emerald-500' : 'bg-sky-500'"
            />
          </button>

          <button
            data-ddt-guard="keep"
            class="w-[40px] h-[26px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.global_mute
                ? 'border-[var(--ddt-danger-border)] bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
            "
            :title="
              prefs?.global_mute
                ? '全局静音：开（全部游戏与提示音已静音，点击解除）'
                : '全局静音：关（点击一键静音全部账号与提示音）'
            "
            @click="toggleGlobalMute"
          >
            <Icon :name="prefs?.global_mute ? 'vol-off' : 'vol-on'" :size="14" />
          </button>

          <button
            data-ddt-guard="keep"
            class="relative w-[40px] h-[26px] rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-primary)] flex items-center justify-center cursor-pointer"
            :title="edition.settingsButtonTitle(state, '设置')"
            @click="openSettings(edition.settingsButtonTargetTab(state))"
          >
            <Icon name="settings" :size="14" />
            <component :is="edition.SettingsBadge" v-if="edition.SettingsBadge" :state="state" />
          </button>
        </div>
      </div>
    </template>

    <!-- ==================== EXPANDED IDE EXPLORER SIDEBAR ==================== -->
    <template v-else>
      <!-- One-time Post-Setup Placement compact notice -->
      <div
        v-if="state?.post_setup_notice"
        data-ddt-part="post-setup-banner-compact"
        class="relative z-10 px-2 py-1.5 border-b flex flex-col gap-1 shrink-0 bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)] text-[11px]"
      >
        <div class="flex items-start justify-between gap-1">
          <div class="flex items-start gap-1 min-w-0">
            <Icon name="check" :size="12" class="text-[var(--ddt-info-text)] mt-[2px] shrink-0" />
            <span class="leading-snug break-all" :title="state.post_setup_notice.install_dir">
              已安放至 {{ state.post_setup_notice.install_dir }}，以后请从此目录或已创建的快捷方式启动，原下载文件可自行删除
            </span>
          </div>
          <button
            type="button"
            class="p-0.5 rounded hover:bg-black/5 text-[var(--ddt-info-text)] shrink-0 cursor-pointer"
            title="关闭提示"
            @click="onDismissSetupNotice"
          >
            <Icon name="close" :size="12" />
          </button>
        </div>
        <div class="flex items-center gap-1.5 pl-4">
          <button
            type="button"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-info-border)] bg-white/75 hover:bg-white text-[var(--ddt-info-text)] cursor-pointer"
            @click="onOpenInstallDir"
          >
            打开安放目录
          </button>
          <button
            type="button"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[#0066b8] hover:bg-[#005499] text-white cursor-pointer"
            @click="onDismissSetupNotice"
          >
            知道了
          </button>
        </div>
      </div>

      <!-- Post-Migration Old Data Cleanup / Completion compact notice -->
      <div
        v-if="activePostMigrationNotice"
        data-ddt-part="post-migration-banner-compact"
        class="relative z-10 px-2 py-1.5 border-b flex flex-col gap-1 shrink-0 text-[11px]"
        :class="
          activePostMigrationNotice.kind === 'cleanup_partial'
            ? 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
            : 'bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)]'
        "
      >
        <div class="flex items-start justify-between gap-1">
          <div class="flex items-start gap-1 min-w-0">
            <Icon
              :name="activePostMigrationNotice.kind === 'cleanup_partial' ? 'alert' : 'check'"
              :size="12"
              class="mt-[2px] shrink-0"
            />
            <span class="leading-snug break-all" :title="postMigrationBannerText">
              {{ postMigrationBannerText }}
            </span>
          </div>
          <button
            type="button"
            class="p-0.5 rounded hover:bg-black/5 shrink-0 cursor-pointer"
            :title="activePostMigrationNotice.can_cleanup ? '稍后处理（可在设置中继续清理）' : '关闭提示'"
            @click="onDismissMigrationBanner"
          >
            <Icon name="close" :size="12" />
          </button>
        </div>
        <div class="flex items-center gap-1.5 pl-4 flex-wrap">
          <button
            v-if="activePostMigrationNotice.can_cleanup"
            type="button"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium cursor-pointer"
            @click="showOldDataCleanupModal = true"
          >
            {{ activePostMigrationNotice.kind === 'cleanup_partial' ? '重试清理' : '安全清理旧数据' }}
          </button>
          <button
            type="button"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border cursor-pointer"
            :class="
              activePostMigrationNotice.can_cleanup
                ? 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
                : 'border-transparent bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)]'
            "
            @click="onDismissMigrationBanner"
          >
            {{ activePostMigrationNotice.can_cleanup ? '稍后处理' : '知道了' }}
          </button>
        </div>
      </div>

      <!-- Missing OCX compact alert banner -->
      <div
        v-if="state && !state.runtime.ocx_ready"
        class="relative z-10 px-2 py-1.5 border-b flex items-center justify-between gap-1 shrink-0"
        :class="
          edition.isRuntimeSyncing(state)
            ? 'bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)]'
            : 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
        "
      >
        <div class="flex items-center gap-1 min-w-0">
          <Icon
            name="alert"
            :size="13"
            :class="edition.isRuntimeSyncing(state) ? 'text-[var(--ddt-info-text)]' : 'text-[var(--ddt-warn-text)]'"
          />
          <span class="truncate">{{ edition.isRuntimeSyncing(state) ? '同步 Flash 19...' : 'Flash 未就绪' }}</span>
        </div>
        <button
          class="px-1.5 py-0.5 text-white rounded-[var(--ddt-radius-sm)] shrink-0 cursor-pointer"
          :class="edition.isRuntimeSyncing(state) ? 'bg-[#0066b8] hover:bg-[#005499]' : 'bg-amber-600 hover:bg-amber-700'"
          @click="openSettings('runtime#sec-flash-runtime')"
        >
          {{ edition.isRuntimeSyncing(state) ? '查看' : '配置' }}
        </button>
      </div>

      <!-- Section 1: 已登录 (Single-Click Direct Switch Preserved) -->
      <div
        data-ddt-part="section-header"
        class="relative z-10 h-[26px] px-1.5 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-section-header)] hover:bg-[var(--ddt-bg-section-header-hover)] text-[var(--ddt-text-primary)] flex items-center justify-between cursor-pointer shrink-0"
        @click="toggleSection('sec_active_open')"
      >
        <div class="flex items-center gap-1 font-semibold min-w-0">
          <Icon :name="secActiveOpen ? 'chev-down' : 'chev-right'" :size="13" />
          <span>已登录</span>
          <span class="px-1.5 font-mono font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] rounded-[var(--ddt-radius-sm)]">{{ sessions.length }}</span>
          <button
            v-if="totalUnreadChats > 0"
            type="button"
            data-ddt-part="chat-red-dot"
            class="px-1.5 py-[1px] rounded-full bg-red-600 text-white text-[10px] font-semibold leading-tight cursor-pointer hover:bg-red-500 transition chat-red-dot"
            title="未读聊天消息总数（点击全部标为已读）"
            @click.stop="onClearAllUnreadChats"
          >
            {{ totalUnreadChats > 99 ? '99+' : totalUnreadChats }}
          </button>
        </div>
        <div class="flex items-center gap-0.5" @click.stop>
          <button
            v-if="state?.session_order_customized && displayedSessions.length > 1"
            type="button"
            class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] text-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-soft)] cursor-pointer"
            title="已临时拖拽调序 · 点击恢复按账号列表顺序"
            @click="onResetSessionOrder"
          >
            恢复序
          </button>
          <template v-if="sessions.length > 1">
            <button
              type="button"
              class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              title="切换到上一个已登录账号 (Ctrl+Shift+Tab / Ctrl+PageUp)"
              @click="onCycleSession(-1)"
            >
              <Icon name="chev-left" :size="13" />
            </button>
            <button
              type="button"
              class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              title="切换到下一个已登录账号 (Ctrl+Tab / Ctrl+PageDown)"
              @click="onCycleSession(1)"
            >
              <Icon name="chev-right" :size="13" />
            </button>
          </template>
          <button
            data-ddt-guard="keep"
            class="p-1 rounded-[var(--ddt-radius-sm)] cursor-pointer transition"
            :class="
              prefs?.global_mute
                ? 'bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]'
                : 'text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
            "
            :title="
              prefs?.global_mute
                ? '全局静音：开（全部游戏与出手提示音已静音，点击解除）'
                : '全局静音：关（点击静音全部账号与出手提示音）'
            "
            @click="toggleGlobalMute"
          >
            <Icon :name="prefs?.global_mute ? 'vol-off' : 'vol-on'" :size="13" />
          </button>
          <button
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
            :class="[
              prefs?.audio_follow ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-secondary)]',
              prefs?.global_mute ? 'opacity-45' : '',
            ]"
            :title="
              (prefs?.audio_follow ? '声音跟随：开（仅当前账号发声）' : '声音跟随：关（各账号独立静音）') +
              (prefs?.global_mute ? ' · 当前被全局静音覆盖' : '')
            "
            @click="toggleAudioFollow"
          >
            <Icon name="audio-follow" :size="13" />
          </button>
          <button
            data-ddt-guard="keep"
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="收起侧栏"
            @click="toggleCollapsed"
          >
            <Icon name="sidebar" :size="13" />
          </button>
        </div>
      </div>

      <div
        v-show="secActiveOpen"
        ref="sessionsRef"
        data-ddt-part="session-list"
        data-ddt-guard="scroll"
        :style="
          bothPanesOpen
            ? { height: `${localPaneHeight}px` }
            : { flex: '1 1 0%', minHeight: 0 }
        "
        class="relative z-10 overflow-y-auto thin-scroll py-0.5 border-b border-[var(--ddt-border)] shrink-0"
        :class="drag.sessionOutside.value ? 'ring-1 ring-inset ring-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)]' : ''"
        @scroll="scheduleChatAnchorSync"
      >
        <div
          v-if="displayedSessions.length === 0"
          class="h-full min-h-[44px] px-3 py-2 flex flex-col items-center justify-center gap-1.5 text-center"
        >
          <span class="ddt-sidebar-muted text-[var(--ddt-text-muted)]">暂无运行中账号</span>
          <button
            v-if="canRelaunchLastSquad && localPaneHeight >= 86"
            type="button"
            class="max-w-full px-2.5 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] hover:bg-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] hover:text-[var(--ddt-text-on-accent)] text-[11px] font-medium flex items-center gap-1 cursor-pointer transition"
            :title="`一键重开上次多开的 ${lastSquadAccounts.length} 个账号：${lastSquadSummaryTitle}`"
            :disabled="batchLaunching"
            @click="onRelaunchLastSquad"
          >
            <Icon name="history" :size="11" />
            <span class="truncate">重开上次 {{ lastSquadAccounts.length }} 个号</span>
          </button>
        </div>
        <div
          v-for="(s, idx) in displayedSessions"
          :key="s.id"
          :data-session-id="s.id"
          class="flex flex-col"
        >
          <div
            data-ddt-part="session-item"
            :data-ddt-state="isTurnAlert(s) ? 'turn-alert' : s.active ? 'active' : s.stage === 'error' ? 'error' : undefined"
            class="group relative h-[28px] pl-3 pr-1.5 flex items-center justify-between gap-1"
            :class="[
              drag.dragKind.value === 'session' && drag.dragSessionId.value === s.id
                ? 'bg-[var(--ddt-accent-soft)] border border-dashed border-[var(--ddt-accent)] opacity-65 cursor-grabbing'
                : isTurnAlert(s)
                  ? 'turn-alert border-y text-[var(--ddt-turn-text)]'
                  : s.active
                    ? 'bg-[var(--ddt-bg-active)] text-[var(--ddt-text-on-active)]'
                    : 'hover:bg-[var(--ddt-bg-card-hover)]',
              !isMacOS || displayedSessions.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
            ]"
            :title="`${accountLabel(s.remark, s.username, s.role_nick)} · ${s.server_name} (Ctrl+${idx + 1} · ${tabDragHint(s)}中键直接退出)${s.stage === 'browser_login' ? ` · ${browserStageLabel(s.channel)}` : ''}${isTurnAlert(s) ? ` · 轮到出手 (${sessionTurnRemaining(s)}s)` : ''}${sessionUnreadChatCount(s) > 0 ? ` · ${sessionUnreadChatCount(s)} 条未读消息（悬停预览）` : ''}`"
            @mouseenter="onChatRowEnter(s)"
            @mouseleave="onChatRowLeave(s)"
            @pointerdown="drag.onSessionPointerDown($event, s.id, accountLabel(s.remark, s.username, s.role_nick))"
            @click="onActivateSession(s.id)"
            @mousedown="onSessionMiddleDown"
            @auxclick="onSessionAuxClick($event, s.id)"
            @contextmenu.prevent="openSessionContextMenu($event, s)"
          >
            <span v-if="s.active" class="absolute left-0 inset-y-0 w-[3px] bg-[var(--ddt-accent)]" />
            <div class="flex items-center gap-1.5 min-w-0 flex-1">
              <Icon
                v-if="!isMacOS || displayedSessions.length > 1"
                name="grip"
                :size="10"
                class="text-[var(--ddt-text-muted)] opacity-0 group-hover:opacity-100 shrink-0 -ml-1.5"
              />
              <span class="w-1.5 h-1.5 rounded-full shrink-0" :class="stageDotClass(s)" />
              <span class="truncate" :class="s.active ? 'font-medium' : ''">{{
                accountLabel(s.remark, s.username, s.role_nick)
              }}</span>
              <Icon v-if="s.detached" name="external" :size="11" title="已弹出独立窗口" class="text-[var(--ddt-accent)]" />
              <Icon
                v-if="guardPassedSessions[s.account_id]"
                name="shield"
                :size="11"
                class="text-[var(--ddt-success-text)] fill-emerald-500/20 shrink-0"
                :title="sessionGuardPassedTitle(s.account_id)"
              />
              <span
                v-if="showSubDetail && s.remark && s.role_nick && s.role_nick.trim() !== s.remark.trim()"
                class="ddt-sidebar-muted text-[var(--ddt-text-muted)] truncate opacity-75"
              >{{ s.role_nick }}</span>
            </div>

            <div class="flex items-center gap-0.5 shrink-0" @mousedown.stop @auxclick.stop>
              <span
                v-if="isLiveLockedSession(s.id)"
                class="ddt-no-halo px-1 rounded-[var(--ddt-radius-sm)] bg-rose-500/15 text-rose-500 text-[10px] leading-[15px] font-medium flex items-center gap-0.5"
                title="已锁定为直播输出画面（切到其他账号不会改变直播画面，右键可取消）"
              >
                <span class="w-1.5 h-1.5 rounded-full bg-rose-500" />
                <span>直播</span>
              </span>
              <span
                v-if="s.speed_enabled && s.effective_speed && s.effective_speed !== 1"
                class="ddt-no-halo px-1 rounded-[var(--ddt-radius-sm)] font-mono text-[10px] leading-[15px]"
                :class="
                  s.effective_speed < 1
                    ? 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)]'
                    : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)]'
                "
              >{{ formatSpeedChip(s.effective_speed) }}</span>
              <span
                v-if="sessionUnreadChatCount(s) > 0"
                data-ddt-part="chat-red-dot"
                class="ddt-no-halo min-w-[16px] h-[16px] px-1 rounded-full bg-red-600 text-white text-[10px] leading-[16px] font-semibold text-center chat-red-dot"
                title="有未读聊天消息（悬停预览，点击账号查看）"
              >{{ sessionUnreadChatCount(s) > 99 ? '99+' : sessionUnreadChatCount(s) }}</span>
              <span
                v-if="isTurnAlert(s)"
                data-ddt-part="turn-alert"
                class="px-1 text-white font-mono rounded-[2px]"
                :class="sessionTurnRemaining(s) <= 3 ? 'bg-red-600' : 'bg-orange-600'"
              >{{ sessionTurnRemaining(s) }}s</span>
              <span
                v-else-if="s.stage === 'browser_login'"
                class="ddt-no-halo px-1 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium"
                :class="normalizeChannel(s.channel) === '4399_classic' ? 'bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)]' : 'bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)]'"
              >{{ browserStageLabel(s.channel) }}</span>
              <span
                v-else
                class="px-1 rounded-[var(--ddt-radius-sm)]"
                :class="channelBadgeClass(s.channel, { sidebar: true })"
              >{{ s.server_short }}</span>

              <button
                v-if="s.has_secondary_password"
                type="button"
                class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
                :class="
                  copiedSecKey === `sess:${s.id}`
                    ? 'text-[var(--ddt-success-text)] opacity-100'
                    : 'text-[var(--ddt-text-secondary)] opacity-80 group-hover:opacity-100 hover:text-[var(--ddt-accent)]'
                "
                title="一键复制二级密码"
                @click.stop="onCopySessionSecondaryPassword(s)"
              >
                <Icon :name="copiedSecKey === `sess:${s.id}` ? 'check' : 'key'" :size="12" />
              </button>
              <button
                class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
                :class="prefs?.global_mute ? 'text-[var(--ddt-danger-text)]' : s.muted ? 'text-[var(--ddt-text-muted)]' : 'text-[var(--ddt-text-primary)]'"
                :title="
                  prefs?.global_mute
                    ? '全局静音中（点击可单独解除此账号静音）'
                    : s.muted
                      ? '取消静音'
                      : '静音'
                "
                @click.stop="onToggleMute(s)"
              >
                <Icon :name="s.muted ? 'vol-off' : 'vol-on'" :size="13" />
              </button>
              <button
                class="p-0.5 rounded-[var(--ddt-radius-sm)] opacity-0 group-hover:opacity-80 hover:!opacity-100 hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
                :title="browserReloadLabel(s.channel, s.stage)"
                @click.stop="onReloadSession(s.id)"
              >
                <Icon name="refresh" :size="12" />
              </button>
              <button
                class="p-0.5 rounded-[var(--ddt-radius-sm)] opacity-0 group-hover:opacity-80 hover:!opacity-100 hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer"
                title="退出账号"
                @click.stop="onCloseSession(s.id)"
              >
                <Icon name="close" :size="13" />
              </button>
            </div>
          </div>

          <div
            v-if="s.stage === 'error' && s.error"
            class="ddt-no-halo pl-6 pr-1.5 py-1 text-[11px] text-[var(--ddt-danger-text)] bg-[var(--ddt-danger-bg)] border-b border-[var(--ddt-danger-border)] flex flex-col gap-1"
            :title="s.error"
          >
            <span class="truncate leading-tight">{{ s.error }}</span>
            <div class="flex items-center justify-end gap-1">
              <button
                type="button"
                class="shrink-0 px-1.5 py-[1px] rounded-[2px] text-[10px] border border-[var(--ddt-danger-border)] bg-[var(--ddt-bg-card)]/85 hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-danger-text)] cursor-pointer"
                title="重新连接该账号"
                @click.stop="onReloadSession(s.id)"
              >
                重试
              </button>
              <button
                v-if="shouldShowExportLogForSession(s)"
                type="button"
                class="shrink-0 px-1.5 py-[1px] rounded-[2px] text-[10px] border border-[var(--ddt-danger-border)] bg-[var(--ddt-bg-card)]/85 hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-danger-text)] cursor-pointer"
                title="导出完整脱敏错误日志 (.txt) 用于排查"
                @click.stop="onExportErrorLog"
              >
                导出日志
              </button>
            </div>
          </div>
        </div>
      </div>

      <!-- Horizontal Drag Sash kept mounted when both panes are open so launching #1 causes zero vertical jump -->
      <div
        v-if="bothPanesOpen"
        class="h-sash relative z-20 shrink-0"
        :class="{ dragging: draggingH }"
        title="上下拖拽调整比例"
        @mousedown="startHorizontalDrag"
      />

      <!-- Section 2: 账号列表 (Single-Click Select / Double-Click or ▶ Launch / Enter & ContextMenu) -->
      <div
        data-ddt-part="section-header"
        class="relative z-10 h-[26px] px-1.5 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-section-header)] hover:bg-[var(--ddt-bg-section-header-hover)] text-[var(--ddt-text-primary)] flex items-center justify-between cursor-pointer shrink-0"
        @click="toggleSection('sec_explorer_open')"
      >
        <div class="flex items-center gap-1 font-semibold min-w-0">
          <Icon :name="secExplorerOpen ? 'chev-down' : 'chev-right'" :size="13" />
          <span>账号</span>
          <span class="px-1.5 font-mono font-normal text-[var(--ddt-text-muted)]">{{ accounts.length }}</span>
        </div>
        <div class="flex items-center gap-0.5" @click.stop>
          <template v-if="sessions.length > 1">
            <button
              type="button"
              class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              title="切换到上一个已登录账号 (Ctrl+Shift+Tab / Ctrl+PageUp)"
              @click="onCycleSession(-1)"
            >
              <Icon name="chev-left" :size="13" />
            </button>
            <button
              type="button"
              class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              title="切换到下一个已登录账号 (Ctrl+Tab / Ctrl+PageDown)"
              @click="onCycleSession(1)"
            >
              <Icon name="chev-right" :size="13" />
            </button>
          </template>
          <button
            type="button"
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
            :class="
              isMultiSelecting
                ? 'text-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)]'
                : 'text-[var(--ddt-text-secondary)]'
            "
            :title="
              isMultiSelecting
                ? '退出多选模式 (Esc)'
                : '多选批量登录（平时也可直接 Ctrl/Shift+单击多选，中键后台打开）'
            "
            @click="toggleMultiSelectMode"
          >
            <Icon name="check-square" :size="13" />
          </button>
          <button
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
            :class="showSearch ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-secondary)]'"
            title="搜索"
            @click="toggleSidebarSearch"
          >
            <Icon name="search" :size="13" />
          </button>
          <button
            data-ddt-guard="keep"
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            :title="showingTeams ? '新建分组' : '添加账号'"
            @click="showingTeams ? editTeam() : openCreateAccount()"
          >
            <Icon name="plus" :size="13" />
          </button>
          <button
            v-if="!showingTeams"
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="导入账号（文本批量 / 糖果配置 / 同渠道复用）"
            @click="openBatchImport()"
          >
            <Icon name="import" :size="13" />
          </button>
          <button
            v-if="!showingTeams"
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="新建区服分组"
            @click="openCreateGroup()"
          >
            <Icon name="folder-plus" :size="13" />
          </button>
          <button
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            v-if="canCollapseAll"
            title="折叠 / 展开全部分组"
            @click="onCollapseAllGroups"
          >
            <Icon name="collapse-all" :size="13" />
          </button>
        </div>
      </div>

      <div v-if="secExplorerOpen && showSearch" class="relative z-10 p-1.5 border-b border-[var(--ddt-border)] shrink-0">
        <input
          ref="sidebarSearchRef"
          v-model="searchQuery"
          type="text"
          placeholder="搜索分组 / 备注 / 账号"
          class="w-full px-2 py-1 border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
        />
      </div>

      <div
        v-if="secExplorerOpen"
        class="relative z-10 px-1.5 py-1 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-panel)] flex items-center gap-1 shrink-0"
      >
        <button v-for="view in catalogViews" :key="view.id" type="button"
          class="flex-1 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
          :aria-pressed="showingTeams === (view.id === 'teams')"
          :class="showingTeams === (view.id === 'teams')
            ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
            : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'"
          @click="setCatalogView(view.id)"
        >{{ view.label }}</button>
      </div>

      <div
        v-if="secExplorerOpen && multiSelectMode"
        class="relative z-10 px-2 py-1 border-b border-[var(--ddt-border)] bg-[var(--ddt-accent-soft)] flex items-center justify-between gap-1.5 shrink-0 text-[11px]"
      >
        <span class="text-[var(--ddt-text-on-active)] font-medium truncate">
          勾选模式 · 点行多选
        </span>
        <button
          type="button"
          class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] text-[10.5px] shrink-0 cursor-pointer transition"
          @click="clearMultiSelect"
        >
          退出
        </button>
      </div>

      <div
        v-show="secExplorerOpen"
        ref="explorerRef"
        data-ddt-part="account-tree"
        data-ddt-guard="scroll"
        tabindex="0"
        class="relative z-10 flex-1 min-h-0 overflow-y-auto thin-scroll py-0.5 focus:outline-none"
        @keydown="onExplorerKeydown"
        @scroll="onExplorerScroll"
      >
        <div v-if="visibleGroups.length === 0" class="ddt-sidebar-muted px-3 py-4 text-[var(--ddt-text-muted)] flex items-center justify-between gap-2">
          <span>{{ searchQuery.trim() ? '无匹配分组或账号' : '暂无分组' }}</span>
          <button
            v-if="!searchQuery.trim()"
            class="text-[var(--ddt-accent)] hover:underline cursor-pointer shrink-0"
            @click="showingTeams ? editTeam() : openCreateAccount()"
          >
            <span>{{ showingTeams ? '新建分组' : '添加账号' }}</span>
          </button>
        </div>

        <div v-else :style="{ height: `${sidebarVirtual.totalHeight}px`, position: 'relative' }">
          <div :style="{ transform: `translateY(${sidebarVisibleSlice.offsetY}px)` }">
            <template v-for="row in sidebarVisibleSlice.items" :key="row.key">
              <!-- Sidebar Virtual Group Header Row -->
              <div
                v-if="row.kind === 'group'"
                :data-drag-group-el="row.group.id"
                data-ddt-part="group-header"
                class="group relative h-[26px] px-1.5 flex items-center justify-between gap-1 hover:bg-[var(--ddt-bg-card-hover)] transition-opacity"
                :class="[
                  drag.dragKind.value === 'group' && drag.dragGroupId.value === row.group.id ? 'opacity-50' : '',
                  !searchQuery.trim() && sections.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
                ]"
                :title="!searchQuery.trim() && sections.length > 1 ? '点击折叠/展开 · 拖拽调整分组顺序' : ''"
                @pointerdown="drag.onGroupPointerDown($event, row.group.id, row.group.name)"
                @click="onToggleGroupCollapse(row.group)"
              >
                <div
                  v-if="drag.groupDropTarget.value?.groupId === row.group.id"
                  class="absolute inset-x-1 h-[2px] bg-[var(--ddt-accent)] rounded-full pointer-events-none z-20"
                  :class="drag.groupDropTarget.value.position === 'before' ? 'top-0' : 'bottom-0'"
                />

                <div class="flex items-center gap-1 min-w-0 flex-1">
                  <Icon
                    v-if="!searchQuery.trim() && sections.length > 1"
                    name="grip"
                    :size="11"
                    class="text-[var(--ddt-text-muted)] opacity-0 group-hover:opacity-100 shrink-0 -ml-0.5"
                  />
                  <Icon :name="row.group.collapsed && !debouncedSearch.trim() ? 'chev-right' : 'chev-down'" :size="13" class="text-[var(--ddt-text-secondary)]" />
                  <span v-if="showingTeams && !isMacOS" title="对应 Windows 任务栏图标上的编号" class="shrink-0 text-[10px] font-semibold tabular-nums text-[var(--ddt-accent)]">#{{ row.group.sort_order + 1 }}</span>
                  <span class="font-medium truncate">{{ row.group.name }}</span>
                  <span
                    v-if="!showingTeams"
                    class="px-1 rounded-[var(--ddt-radius-sm)] shrink-0"
                    :class="channelBadgeClass(groupChannel(row.group), { sidebar: true })"
                  >{{ groupSidebarBadgeText(row.group) }}</span>
                  <span class="ddt-sidebar-muted font-mono text-[10px] text-[var(--ddt-text-muted)] shrink-0">{{ showingTeams && !debouncedSearch ? (sectionActions.get(row.group.id)?.running || 0) + '/' : '' }}{{ row.count }}</span>
                </div>

                <div class="flex items-center gap-0.5 shrink-0" :class="showingTeams ? '' : 'opacity-0 group-hover:opacity-100'" @click.stop>
                  <button
                    class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] cursor-pointer"
                    v-if="sectionActions.get(row.group.id)?.launch"
                    :title="sectionActions.get(row.group.id)?.title"
                    @click="onLaunchGroup(row.group.id)"
                  >
                    <Icon name="play" :size="11" />
                  </button>
                  <button v-if="!isMacOS && sectionActions.get(row.group.id)?.running" type="button" title="窗口管理" class="p-0.5 text-[var(--ddt-text-secondary)] cursor-pointer"
                    @click.stop="openWindowMenu($event, sectionIds(row.group.id), row.group.id)">
                    <Icon name="grid" :size="12" />
                  </button>
                  <button
                    v-if="!showingTeams"
                    class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] cursor-pointer"
                    title="添加账号"
                    @click="openCreateAccount(row.group.id, row.group.server_key, groupChannel(row.group))"
                  >
                    <Icon name="plus" :size="13" />
                  </button>
                  <button
                    class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] cursor-pointer"
                    :title="showingTeams ? '添加已有账号、重命名或解散分组' : '编辑区服分组'"
                    @click="showingTeams ? editTeam(row.group.id) : openEditGroup(row.group)"
                  >
                    <Icon name="edit" :size="12" />
                  </button>
                  <button
                    v-if="!showingTeams"
                    class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer"
                    :class="confirmDeleteKey === `group:${row.group.id}` ? 'text-[var(--ddt-danger-text)] font-medium opacity-100' : 'text-[var(--ddt-text-secondary)]'"
                    title="删除分组"
                    @click="requestDelete('group', row.group.id)"
                  >
                    <span v-if="confirmDeleteKey === `group:${row.group.id}`">确认</span>
                    <Icon v-else name="trash" :size="12" />
                  </button>
                </div>
              </div>

              <!-- Sidebar Virtual Account Row -->
              <div
                v-else
                :data-acc-id="row.account.id"
                :data-drag-acc-group="row.group.id"
                data-ddt-part="account-row"
                :data-ddt-state="
                  isAccountChecked(row.account.id) || isSelectedRow(row.account.id, row.group.id)
                    ? 'selected'
                    : sessionByAccount[row.account.id]?.active
                      ? 'active'
                      : undefined
                "
                class="group relative ml-[12px] border-l border-[var(--ddt-border)] h-[26px] pl-2 pr-1.5 flex items-center justify-between gap-1 cursor-pointer"
                :class="
                  drag.dragKind.value === 'account' && drag.dragGroupId.value === row.group.id && drag.dragAccountId.value === row.account.id
                    ? 'bg-[var(--ddt-accent-soft)] border border-dashed border-[var(--ddt-accent)] opacity-65'
                    : isAccountChecked(row.account.id) || (!isMultiSelecting && isSelectedRow(row.account.id, row.group.id))
                      ? 'bg-[var(--ddt-bg-active)] text-[var(--ddt-text-on-active)]'
                      : sessionByAccount[row.account.id]?.active
                        ? 'bg-[var(--ddt-bg-active-soft)] text-[var(--ddt-text-on-active)]'
                        : 'hover:bg-[var(--ddt-bg-card-hover)]'
                "
                :title="
                  multiSelectMode
                    ? '单击勾选 / 取消勾选（右键或点底部批量登录）'
                    : '双击或点 ▶ 登录 · 中键后台登录 · 拖拽调整顺序 · Ctrl/Shift 多选（右键更多操作）'
                "
                @pointerdown="onAccountPointerDown($event, row.group.id, row.account.id, accountLabel(row.account.remark, row.account.username, row.account.role_nick))"
                @click="onAccountClick($event, row.account, row.group.id)"
                @dblclick="onAccountDblClick(row.account)"
                @mousedown="onAccountMiddleDown"
                @auxclick="onAccountAuxClick($event, row.account, row.group.id)"
                @contextmenu.prevent="openAccountContextMenu($event, row.account, row.group.id)"
              >
                <span
                  v-if="isAccountChecked(row.account.id) || (!isMultiSelecting && isSelectedRow(row.account.id, row.group.id))"
                  class="absolute left-0 inset-y-0.5 w-[2px] bg-[var(--ddt-accent)]"
                />

                <div class="flex items-center gap-1.5 min-w-0 flex-1">
                  <button
                    v-if="isMultiSelecting"
                    type="button"
                    class="w-[13px] h-[13px] rounded-[3px] border flex items-center justify-center shrink-0 cursor-pointer transition"
                    :class="
                      isAccountChecked(row.account.id)
                        ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)]'
                        : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] hover:border-[var(--ddt-accent)]'
                    "
                    @pointerdown.stop
                    @click.stop="toggleAccountChecked(row.account.id, row.group.id)"
                    @dblclick.stop
                  >
                    <Icon v-if="isAccountChecked(row.account.id)" name="check" :size="9" />
                  </button>
                  <span
                    class="truncate"
                    :class="isAccountChecked(row.account.id) || isSelectedRow(row.account.id, row.group.id) ? 'font-medium' : ''"
                  >{{
                    accountLabel(row.account.remark, row.account.username, row.account.role_nick)
                  }}</span>
                  <Icon
                    v-if="accountShieldState(row.account)"
                    name="shield"
                    :size="10"
                    class="shrink-0 transition-colors"
                    :class="accountShieldClass(accountShieldState(row.account))"
                    :title="accountShieldTitle(row.account, accountShieldState(row.account))"
                  />
                  <span
                    v-if="accountRecentRoleStatus(row.account.id) && !accountShieldState(row.account)"
                    class="w-1.5 h-1.5 rounded-full shrink-0"
                    :class="accountRecentRoleStatus(row.account.id)?.online ? 'bg-[var(--ddt-danger-text)]' : 'bg-emerald-500'"
                    :title="formatRoleStatusTooltip(accountRecentRoleStatus(row.account.id)!)"
                  />
                  <span v-if="showingTeams" class="px-1 rounded-[var(--ddt-radius-sm)] text-[10px] shrink-0" :class="channelBadgeClass(accountChannel(row.account))">{{ memberBadge(row.account) }}</span>
                  <span v-if="runningTeamLabel(row.account.id, row.group.id)" class="text-[10px] text-[var(--ddt-text-muted)] shrink-0" :title="runningTeamLabel(row.account.id, row.group.id)">异组</span>
                  <span
                    v-if="!showingTeams && showSubDetail && row.account.remark && row.account.role_nick && row.account.role_nick.trim() !== row.account.remark.trim()"
                    class="ddt-sidebar-muted text-[var(--ddt-text-muted)] truncate opacity-80"
                  >{{ row.account.role_nick }}</span>
                </div>

                <!-- Isolated Action Cluster: stop click & dblclick so Edit/Delete never trigger login -->
                <div class="flex items-center gap-0.5 shrink-0" @click.stop @dblclick.stop>
                  <button
                    v-if="row.account.has_secondary_password"
                    type="button"
                    class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
                    :class="
                      copiedSecKey === `acc:${row.account.id}`
                        ? 'text-[var(--ddt-success-text)] opacity-100'
                        : 'text-[var(--ddt-text-secondary)] opacity-75 group-hover:opacity-100 hover:text-[var(--ddt-accent)]'
                    "
                    title="一键复制二级密码"
                    @click="onCopyAccountSecondaryPassword(row.account)"
                  >
                    <Icon :name="copiedSecKey === `acc:${row.account.id}` ? 'check' : 'key'" :size="11" />
                  </button>
                  <button
                    v-if="sessionByAccount[row.account.id] && sessionByAccount[row.account.id].stage !== 'error'"
                    type="button"
                    class="w-4 h-4 flex items-center justify-center rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
                    :title="
                      sessionByAccount[row.account.id].stage === 'browser_login'
                        ? `${browserStageLabel(sessionByAccount[row.account.id].channel)}（左键切换至此号）`
                        : '已在线（左键切换至此号）'
                    "
                    @click="onActivateSession(sessionByAccount[row.account.id].id)"
                    @mousedown="onAccountMiddleDown"
                    @auxclick="onAccountAuxClick($event, row.account, row.group.id)"
                  >
                    <Icon v-if="sessionByAccount[row.account.id].detached" name="external" :size="11" class="text-[var(--ddt-accent)]" />
                    <span
                      v-else
                      class="w-1.5 h-1.5 rounded-full"
                      :class="stageDotClass(sessionByAccount[row.account.id])"
                    />
                  </button>
                  <button
                    v-else
                    type="button"
                    :disabled="Boolean(roleStatusCheckingIds[row.account.id])"
                    class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-accent-soft)] transition cursor-pointer disabled:opacity-70"
                    :class="
                      roleStatusCheckingIds[row.account.id]
                        ? 'text-amber-500 animate-pulse opacity-100'
                        : isSelectedRow(row.account.id, row.group.id)
                          ? 'text-[var(--ddt-accent)] opacity-100'
                          : 'text-[var(--ddt-accent)] opacity-70 group-hover:opacity-100'
                    "
                    :title="roleStatusCheckingIds[row.account.id] ? '正在检测角色在线状态…' : '单击一键登录'"
                    @click="onLaunchAccount(row.account.id, true, row.group.id)"
                  >
                    <Icon name="play" :size="11" />
                  </button>

                  <button
                    type="button"
                    class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
                    :class="isSelectedRow(row.account.id, row.group.id) ? 'opacity-90' : 'opacity-0 group-hover:opacity-100'"
                    title="编辑账号"
                    @click="openEditAccount(row.account)"
                  >
                    <Icon name="edit" :size="12" />
                  </button>
                  <button
                    v-if="!showingTeams"
                    type="button"
                    class="px-0.5 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer"
                    :class="
                      confirmDeleteKey === `account:${row.account.id}`
                        ? 'text-[var(--ddt-danger-text)] font-medium opacity-100'
                        : isSelectedRow(row.account.id, row.group.id)
                          ? 'opacity-90 text-[var(--ddt-text-secondary)]'
                          : 'opacity-0 group-hover:opacity-100 text-[var(--ddt-text-secondary)]'
                    "
                    title="删除账号"
                    @click="requestDelete('account', row.account.id)"
                  >
                    <span v-if="confirmDeleteKey === `account:${row.account.id}`">确认</span>
                    <Icon v-else name="trash" :size="12" />
                  </button>
                </div>
              </div>
            </template>
          </div>
        </div>
      </div>

      <!-- Sidebar Sticky Batch Launch Action Bar -->
      <div
        v-if="secExplorerOpen && selectedAccountIds.length >= 1 && (multiSelectMode || selectedAccountIds.length >= 2)"
        class="relative z-10 px-2 py-1.5 border-t border-[var(--ddt-border)] bg-[var(--ddt-bg-toolbar)] flex items-center justify-between gap-1.5 shrink-0 text-[11.5px]"
      >
        <div class="min-w-0 truncate">
          <span class="font-medium text-[var(--ddt-text-primary)]">已选 {{ selectedAccountIds.length }}</span>
          <span
            v-if="selectionActions.offline && selectionActions.offline < selectedAccountIds.length"
            class="ml-1 text-[10.5px] text-[var(--ddt-text-muted)]"
          >
            (可启 {{ selectionActions.offline }})
          </span>
        </div>
        <div class="flex items-center gap-1 shrink-0">
          <button type="button" class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer flex items-center gap-1 text-[11px]" title="添加到分组" :disabled="!selectedAccountIds.length"
            @click="editTeam(undefined, sortAccountIdsByVisibleOrder(selectedAccountIds))">
            <Icon name="folder-plus" :size="13" />
          </button>
          <button v-if="!isMacOS && selectionActions.running" type="button" class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer flex items-center gap-1 text-[11px]"
            title="管理已选游戏窗口" @click.stop="openSelectedWindows($event, sortAccountIdsByVisibleOrder(selectedAccountIds), selectedSectionId)">
            <Icon name="grid" :size="12" />
          </button>
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium text-[11px] flex items-center gap-1 cursor-pointer disabled:opacity-45 disabled:pointer-events-none transition"
            :disabled="batchLaunching"
            v-if="selectionActions.launch"
            :title="selectionActions.title"
            @click="onLaunchSelectedBatch(true)"
          >
            <Icon name="play" :size="10" />
            <span>{{ selectionActions.launch === 'transfer' ? '接管账号' : '批量登录' }}</span>
          </button>
          <button
            type="button"
            class="p-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer transition"
            title="取消多选 (Esc)"
            @click="clearMultiSelect"
          >
            <Icon name="close" :size="11" />
          </button>
        </div>
      </div>

      <div v-if="!secActiveOpen && !secExplorerOpen" class="relative z-10 flex-1" />

      <component
        :is="edition.SidebarExtra"
        v-if="edition.SidebarExtra"
        :state="state"
        :session-count="sessions.length"
        class="relative z-10"
        @notify="notify"
        @open-ext-drawer="openExtDrawer"
        @open-settings="openSettings"
      />

      <!-- Explicit Live Canvas Status Bar (Expanded Sidebar) -->
      <div
        v-if="liveCanvasEnabled"
        class="relative z-10 px-2 py-1.5 border-t shrink-0 flex items-center justify-between gap-1.5 text-[11px]"
        :class="
          liveCapture?.last_error
            ? 'bg-[var(--ddt-danger-bg)] border-[var(--ddt-danger-border)] text-[var(--ddt-danger-text)]'
            : 'bg-emerald-500/10 border-emerald-500/25 text-[var(--ddt-text-primary)]'
        "
      >
        <button
          type="button"
          class="flex items-center gap-1.5 min-w-0 flex-1 text-left cursor-pointer hover:opacity-85 transition"
          :title="
            liveCapture?.last_error
              ? `${liveCapture.last_error}（点击查看直播画布设置）`
              : liveCapture?.running
                ? `直播画布运行中 · ${liveCapture.canvas_width || 1000}×${liveCapture.canvas_height || 600}${liveCapture.locked_session_id ? ` · 锁定：${liveCapture.target_label || '指定账号'}` : liveCapture.target_label ? ` · 跟随：${liveCapture.target_label}` : ''}（点击打开设置）`
                : '直播画布已在后台待命（点击打开设置）'
          "
          @click="openSettings(STREAMER_ENABLED ? 'live_capture' : 'streaming')"
        >
          <span
            class="w-2 h-2 rounded-full shrink-0"
            :class="
              liveCapture?.last_error
                ? 'bg-rose-500'
                : liveCapture?.running
                  ? 'bg-emerald-500 ring-2 ring-emerald-500/30'
                  : liveCapture?.canvas_ready
                    ? 'bg-sky-500'
                    : 'bg-amber-500'
            "
          />
          <span class="truncate font-medium">
            <template v-if="liveCapture?.last_error">直播画布异常</template>
            <template v-else-if="liveCapture?.running">直播画布运行中</template>
            <template v-else-if="liveCapture?.canvas_ready">直播画布待命中</template>
            <template v-else>直播画布启动中</template>
          </span>
          <span
            v-if="!liveCapture?.last_error"
            class="text-[10px] text-[var(--ddt-text-muted)] truncate shrink-0"
          >
            {{ liveCapture?.locked_session_id ? '锁定' : `${liveCapture?.canvas_width || 1000}×${liveCapture?.canvas_height || 600}` }}
          </span>
        </button>
        <button
          type="button"
          class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-rose-500/40 bg-rose-500/15 hover:bg-rose-500/25 text-rose-600 dark:text-rose-400 text-[10.5px] font-medium shrink-0 cursor-pointer transition"
          title="下播后点击一键关闭直播画布，立即停止后台采集"
          @click="onStopLiveCanvas"
        >
          关闭
        </button>
      </div>

      <!-- Docked Flash Timeline Speed Controller (0.01x ~ 256.0x with magnetic presets & Alt+S) -->
      <div
        v-if="showSpeedModule"
        class="relative z-10 shrink-0"
        @contextmenu="openFooterContextMenu($event)"
      >
        <SpeedControl :state="state" :collapsed="false" @notify="notify" />
      </div>

      <!-- Slim Bottom Control Strip (Modular Optional Controls + Always-On ⚙ Settings) -->
      <div
        data-ddt-part="sidebar-footer"
        class="relative z-10 p-1.5 border-t border-[var(--ddt-border)] bg-[var(--ddt-bg-toolbar)] shrink-0"
        @contextmenu="openFooterContextMenu($event)"
      >
        <div class="flex items-center gap-1">
          <select
            v-if="showFlashQualityModule"
            :value="prefs?.flash_quality || 'high'"
            class="w-[54px] shrink-0 px-1 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none cursor-pointer"
            title="Flash 渲染画质（实时生效）"
            @change="onChangeQuality"
          >
            <option value="best">极高</option>
            <option value="high">高画</option>
            <option value="medium">中画</option>
            <option value="low">低画</option>
          </select>

          <select
            v-if="showWindowPresetModule"
            :value="prefs?.window_preset || 'medium'"
            class="flex-1 min-w-0 px-1 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none cursor-pointer"
            title="窗口尺寸预设"
            @change="applyPreset"
          >
            <option v-if="prefs?.window_preset === 'custom'" value="custom" disabled>自适应</option>
            <option value="compact">1000×600</option>
            <option value="medium">1250×750</option>
            <option value="large">1500×900</option>
            <option value="maximized">最大化</option>
          </select>

          <div v-if="!showWindowPresetModule && showFlashQualityModule" class="flex-1" />

          <button
            v-if="showPowerTableModule"
            type="button"
            class="p-1.5 rounded-[var(--ddt-radius-sm)] border shrink-0 cursor-pointer transition"
            :class="
              prefs?.power_table_enabled
                ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
            "
            :title="powerTableTitle"
            @click="togglePowerTable"
          >
            <Icon name="table" :size="13" />
          </button>

          <button
            v-if="showLabyrinthModule"
            type="button"
            class="relative p-1.5 rounded-[var(--ddt-radius-sm)] border shrink-0 cursor-pointer transition"
            :class="
              prefs?.labyrinth_enabled
                ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
            "
            :title="labyrinthTitle"
            @click="toggleLabyrinth"
          >
            <Icon name="layers" :size="13" />
            <span
              v-if="activeSessionLabyrinth?.has_buff_data && !prefs?.labyrinth_enabled"
              class="absolute top-0.5 right-0.5 w-[5px] h-[5px] rounded-full bg-[var(--ddt-accent)]"
            />
          </button>

          <StreamerSidebarButton :state="state" variant="sidebar" />

          <div v-if="!showWindowPresetModule && !showFlashQualityModule" class="flex-1" />

          <button
            type="button"
            data-ddt-guard="keep"
            class="bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer flex items-center gap-1"
            :class="hasAnyVisibleSidebarFooterTool ? 'p-1.5' : 'px-2 py-1 text-[11px]'"
            title="打开设置窗口（右键底栏可自定义左下角模块）"
            @click="openSettings()"
          >
            <Icon name="settings" :size="13" />
            <span v-if="!hasAnyVisibleSidebarFooterTool">设置</span>
          </button>
        </div>
      </div>
    </template>

    <!-- ==================== RIGHT-CLICK WORKBENCH MODULES CONTEXT MENU ==================== -->
    <div
      v-if="footerCtxMenu.visible"
      data-ddt-part="context-menu"
      class="fixed z-50 py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[12px]"
      :style="{ left: `${footerCtxMenu.x}px`, top: `${footerCtxMenu.y}px`, width: `${footerCtxMenu.width}px` }"
      @click.stop
      @contextmenu.prevent.stop
    >
      <div class="px-2.5 py-1 text-[10.5px] font-medium text-[var(--ddt-text-muted)]">
        自定义左下角模块
      </div>

      <button
        v-for="mod in allWorkbenchModules"
        :key="mod.id"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-between gap-2 cursor-pointer"
        @click="onToggleWorkbenchModule(mod)"
      >
        <span class="flex items-center gap-2 min-w-0">
          <Icon
            :name="mod.icon"
            :size="12"
            :class="isWorkbenchModuleVisible(prefs, mod) ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-muted)]'"
          />
          <span
            class="truncate"
            :class="isWorkbenchModuleVisible(prefs, mod) ? 'text-[var(--ddt-text-primary)]' : 'text-[var(--ddt-text-muted)]'"
          >
            {{ mod.label }}
          </span>
        </span>
        <Icon
          v-if="isWorkbenchModuleVisible(prefs, mod)"
          name="check"
          :size="12"
          class="text-[var(--ddt-accent)] shrink-0"
        />
      </button>

      <div class="my-1 border-t border-[var(--ddt-border)]" />

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 text-[var(--ddt-accent)] cursor-pointer"
        @click="closeContextMenu(); openSettings('window#sec-workbench-modules')"
      >
        <Icon name="grid" :size="12" />
        <span>管理功能模块...</span>
      </button>
    </div>

    <!-- ==================== RIGHT-CLICK RUNNING SESSION CONTEXT MENU ==================== -->
    <div
      v-if="sessCtxMenu.visible && sessCtxMenu.session && sessCtxMenu.compact"
      data-ddt-part="context-menu"
      class="fixed z-50 w-[46px] max-w-[calc(100%-8px)] max-h-[calc(100%-8px)] overflow-y-auto thin-scroll py-0.5 px-0.5 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[10px] flex flex-col gap-0.5"
      :style="{ left: `${sessCtxMenu.x}px`, top: `${sessCtxMenu.y}px` }"
      @click.stop
      @contextmenu.prevent.stop
    >
      <button
        v-if="!isMacOS && !isLaunchpad"
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        :title="sessCtxMenu.session.detached ? '收回主工作台' : '弹出独立窗口'"
        @click="windowAction(sessCtxMenu.session.detached ? 'dock' : 'detach', [sessCtxMenu.session.account_id])"
      >
        {{ sessCtxMenu.session.detached ? '收回' : '弹出' }}
      </button>
      <button
        v-if="!isMacOS && sessCtxMenu.session.detached"
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        title="最小化窗口"
        @click="windowAction('minimize', [sessCtxMenu.session.account_id])"
      >
        最小
      </button>
      <button
        v-if="!isMacOS && sessCtxMenu.session.stage !== 'browser_login' && (state?.live_capture?.supported ?? true)"
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        :class="isLiveLockedSession(sessCtxMenu.session.id) ? 'text-rose-500 font-medium' : ''"
        :title="isLiveLockedSession(sessCtxMenu.session.id) ? '取消直播锁定' : '锁定为直播画面'"
        @click="onToggleLiveCaptureLock(sessCtxMenu.session)"
      >
        {{ isLiveLockedSession(sessCtxMenu.session.id) ? '解锁' : '直播' }}
      </button>
      <button
        v-if="sessCtxMenu.session.has_secondary_password"
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        title="复制二级密码"
        @click="onCopySessionSecondaryPassword(sessCtxMenu.session)"
      >
        二密
      </button>
      <button
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        :title="sessCtxMenu.session.muted ? '取消静音' : '静音此号'"
        @click="onToggleMute(sessCtxMenu.session); closeContextMenu()"
      >
        {{ sessCtxMenu.session.muted ? '开声' : '静音' }}
      </button>
      <button
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        :title="browserReloadLabel(sessCtxMenu.session.channel, sessCtxMenu.session.stage)"
        @click="onReloadSession(sessCtxMenu.session.id); closeContextMenu()"
      >
        刷新
      </button>
      <button
        v-if="isBrowserChannel(sessCtxMenu.session.channel) || sessCtxMenu.session.stage === 'browser_login'"
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer text-amber-500"
        title="清除登录态重登"
        @click="onClearSessionLogin(sessCtxMenu.session.id)"
      >
        清登
      </button>
      <button
        v-else
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        title="完全重启进程"
        @click="onRestartSession(sessCtxMenu.session.id)"
      >
        重启
      </button>
      <button
        v-if="state?.session_order_customized && displayedSessions.length > 1"
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        title="恢复账号列表排序"
        @click="onResetSessionOrder"
      >
        排序
      </button>
      <div class="my-0.5 border-t border-[var(--ddt-border)]" />
      <button
        type="button"
        class="w-full h-[22px] px-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] flex items-center justify-center whitespace-nowrap cursor-pointer"
        title="退出账号（中键）"
        @click="onCloseSession(sessCtxMenu.session.id)"
      >
        退出
      </button>
    </div>

    <div
      v-else-if="sessCtxMenu.visible && sessCtxMenu.session"
      data-ddt-part="context-menu"
      class="fixed z-50 max-w-[calc(100%-8px)] max-h-[calc(100%-8px)] overflow-y-auto thin-scroll w-[160px] py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[12px]"
      :style="{ left: `${sessCtxMenu.x}px`, top: `${sessCtxMenu.y}px` }"
      @click.stop
      @contextmenu.prevent.stop
    >
      <button v-if="!isMacOS && !isLaunchpad" type="button" class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="windowAction(sessCtxMenu.session.detached ? 'dock' : 'detach', [sessCtxMenu.session.account_id])">
        <Icon :name="sessCtxMenu.session.detached ? 'sidebar' : 'external'" :size="12" class="text-[var(--ddt-accent)] shrink-0" />
        <span class="truncate">{{ sessCtxMenu.session.detached ? '收回主工作台' : '弹出独立窗口' }}</span>
      </button>
      <button v-if="!isMacOS && sessCtxMenu.session.detached" type="button" class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="windowAction('minimize', [sessCtxMenu.session.account_id])">
        <Icon name="dock-bottom" :size="12" class="shrink-0" />
        <span class="truncate">最小化窗口</span>
      </button>
      <button
        v-if="!isMacOS && sessCtxMenu.session.stage !== 'browser_login' && (state?.live_capture?.supported ?? true)"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onToggleLiveCaptureLock(sessCtxMenu.session)"
      >
        <Icon
          name="video"
          :size="12"
          class="shrink-0"
          :class="isLiveLockedSession(sessCtxMenu.session.id) ? 'text-rose-500' : 'text-[var(--ddt-accent)]'"
        />
        <span class="truncate">{{ isLiveLockedSession(sessCtxMenu.session.id) ? '取消直播锁定' : '锁定为直播画面' }}</span>
      </button>

      <button
        v-if="sessCtxMenu.session.has_secondary_password"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onCopySessionSecondaryPassword(sessCtxMenu.session)"
      >
        <Icon name="key" :size="12" class="text-[var(--ddt-accent)] shrink-0" />
        <span class="truncate">复制二级密码</span>
      </button>

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onToggleMute(sessCtxMenu.session); closeContextMenu()"
      >
        <Icon :name="sessCtxMenu.session.muted ? 'vol-on' : 'vol-off'" :size="12" class="text-[var(--ddt-text-secondary)] shrink-0" />
        <span class="truncate">{{ sessCtxMenu.session.muted ? '取消静音' : '静音此号' }}</span>
      </button>

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onReloadSession(sessCtxMenu.session.id); closeContextMenu()"
      >
        <Icon name="refresh" :size="12" class="text-[var(--ddt-text-secondary)] shrink-0" />
        <span class="truncate">{{ browserReloadLabel(sessCtxMenu.session.channel, sessCtxMenu.session.stage) }}</span>
      </button>

      <button
        v-if="isBrowserChannel(sessCtxMenu.session.channel) || sessCtxMenu.session.stage === 'browser_login'"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onClearSessionLogin(sessCtxMenu.session.id)"
      >
        <Icon name="trash" :size="12" class="text-amber-500 shrink-0" />
        <span class="truncate">清除登录态重登</span>
      </button>

      <button
        v-else
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onRestartSession(sessCtxMenu.session.id)"
      >
        <Icon name="play" :size="11" class="text-[var(--ddt-accent)] shrink-0" />
        <span class="truncate">完全重启进程</span>
      </button>

      <button
        v-if="state?.session_order_customized && displayedSessions.length > 1"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 whitespace-nowrap cursor-pointer"
        @click="onResetSessionOrder"
      >
        <Icon name="refresh" :size="12" class="text-[var(--ddt-accent)] shrink-0" />
        <span class="truncate">恢复账号列表排序</span>
      </button>

      <div class="my-1 border-t border-[var(--ddt-border)]" />

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] flex items-center justify-between gap-2 whitespace-nowrap cursor-pointer"
        @click="onCloseSession(sessCtxMenu.session.id)"
      >
        <span class="flex items-center gap-2 min-w-0">
          <Icon name="close" :size="12" class="shrink-0" />
          <span class="truncate">退出账号</span>
        </span>
        <span class="text-[10px] opacity-75 shrink-0">中键</span>
      </button>
    </div>

    <!-- ==================== RIGHT-CLICK ACCOUNT CONTEXT MENU ==================== -->
    <div
      v-if="ctxMenu.visible && ctxMenu.account"
      data-ddt-part="context-menu"
      class="fixed z-50 max-w-[calc(100%-8px)] max-h-[calc(100%-8px)] overflow-y-auto thin-scroll py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[12px]"
      :style="{ left: `${ctxMenu.x}px`, top: `${ctxMenu.y}px`, width: `${ctxMenu.isMulti ? 186 : 180}px` }"
      @click.stop
    >
      <button v-if="!isMacOS && ctxMenu.isMulti && selectionActions.running" type="button" class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer" @click="openSelectedWindows($event, ctxAccountIds, ctxMenu.sectionId)">
        <Icon name="grid" :size="12" class="text-[var(--ddt-accent)]" /> 窗口管理…
      </button>
      <button v-if="!ctxMenu.isMulti && sessionByAccount[ctxMenu.account.id]" type="button" class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="openSessionContextMenu($event, sessionByAccount[ctxMenu.account.id])">
        <Icon name="monitor" :size="12" /> {{ isMacOS ? '静音、刷新或退出…' : '窗口与账号操作…' }}
      </button>
      <button type="button" class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer" @click="editTeam(undefined, ctxAccountIds)">
        <Icon name="folder-plus" :size="12" /> 添加到分组…
      </button>
      <button v-if="showingTeams" type="button" class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer" @click="removeTeamMembers(ctxMenu.sectionId, ctxAccountIds)">
        <Icon name="undo" :size="12" /> 从当前分组移出
      </button>
      <div class="my-1 border-t border-[var(--ddt-border)]" />
      <template v-if="ctxMenu.isMulti">
        <div class="px-2.5 py-1 text-[10.5px] text-[var(--ddt-text-muted)] border-b border-[var(--ddt-border)] mb-1">
          已选 {{ selectedAccountIds.length }} 个账号
          <span v-if="selectionActions.offline && selectionActions.offline < selectedAccountIds.length">
            （未在线 {{ selectionActions.offline }}）
          </span>
        </div>

        <button
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-active-soft)] hover:text-[var(--ddt-text-on-active)] flex items-center gap-2 cursor-pointer font-medium"
          v-if="selectionActions.launch"
          :title="selectionActions.title"
          @click="onLaunchSelectedBatch(true)"
        >
          <Icon name="play" :size="11" class="text-[var(--ddt-accent)]" />
          <span>
            {{
              selectionActions.offline > 0
                ? `批量登录已选 (${selectionActions.offline})`
                : `接管账号 (${selectionActions.transferable})`
            }}
          </span>
        </button>

        <button
          type="button"
          v-if="selectionActions.offline"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-active-soft)] hover:text-[var(--ddt-text-on-active)] disabled:opacity-45 disabled:pointer-events-none flex items-center gap-2 cursor-pointer"
          @click="onLaunchSelectedBatch(false)"
        >
          <Icon name="sidebar" :size="12" class="text-[var(--ddt-text-secondary)]" />
          <span>后台静默批量登录 ({{ selectionActions.offline }})</span>
        </button>

        <div v-if="selectionActions.launch" class="my-1 border-t border-[var(--ddt-border)]" />

        <button
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
          @click="selectGroupAccounts(ctxMenu.sectionId)"
        >
          <Icon name="check-square" :size="12" class="text-[var(--ddt-text-secondary)]" />
          <span>选中本组全部账号</span>
        </button>

        <button
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] flex items-center gap-2 cursor-pointer"
          @click="closeContextMenu(); clearMultiSelect()"
        >
          <Icon name="close" :size="12" />
          <span>取消多选</span>
        </button>
      </template>

      <template v-else>
        <button
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-active-soft)] hover:text-[var(--ddt-text-on-active)] flex items-center gap-2 cursor-pointer"
          @click="onLaunchAccount(ctxMenu.account.id, true, ctxMenu.sectionId)"
        >
          <Icon name="play" :size="11" class="text-[var(--ddt-accent)]" />
          <span>{{ sessionByAccount[ctxMenu.account.id]?.stage === 'error' ? '重试登录' : sessionByAccount[ctxMenu.account.id] ? '切换到此账号' : '登录账号' }}</span>
        </button>

        <button
          v-if="!isBrowserChannel(accountChannel(ctxMenu.account)) && (!sessionByAccount[ctxMenu.account.id] || sessionByAccount[ctxMenu.account.id].stage === 'error')"
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-active-soft)] hover:text-[var(--ddt-text-on-active)] disabled:opacity-45 disabled:pointer-events-none flex items-center justify-between gap-2 cursor-pointer"
          @click="onLaunchAccount(ctxMenu.account.id, false, ctxMenu.sectionId)"
        >
          <span class="flex items-center gap-2">
            <Icon name="sidebar" :size="12" class="text-[var(--ddt-text-secondary)]" />
            <span>后台静默登录</span>
          </span>
          <span class="text-[10px] text-[var(--ddt-text-muted)]">中键</span>
        </button>

        <button
          v-else-if="isBrowserChannel(accountChannel(ctxMenu.account))"
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
          @click="onClearAccountProfile(ctxMenu.account.id)"
        >
          <Icon name="refresh" :size="12" class="text-amber-500" />
          <span>清除登录态缓存</span>
        </button>

        <button
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
          @click="onEnterMultiSelectFromCtx"
        >
          <Icon name="check-square" :size="12" class="text-[var(--ddt-accent)]" />
          <span>多选批量登录…</span>
        </button>

        <component
          :is="edition.AccountContextMenuExtra"
          v-if="edition.AccountContextMenuExtra"
          :account="ctxMenu.account"
          :supported="isAccountOnlineCheckSupported(ctxMenu.account)"
          :guarded="isAccountOnlineGuardMarked(ctxMenu.account)"
          :checking="Boolean(roleStatusCheckingIds[ctxMenu.account.id])"
          :running-locally="Boolean(sessionByAccount[ctxMenu.account.id] && sessionByAccount[ctxMenu.account.id].stage !== 'error')"
          @check="onCheckAccountRoleStatus(ctxMenu.account)"
          @toggle-guard="onToggleAccountOnlineGuard(ctxMenu.account)"
        />

        <div class="my-1 border-t border-[var(--ddt-border)]" />

        <button
          v-if="ctxMenu.account.has_secondary_password"
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
          @click="onCopyAccountSecondaryPassword(ctxMenu.account)"
        >
          <Icon name="key" :size="12" class="text-[var(--ddt-accent)]" />
          <span>复制二级密码</span>
        </button>

        <button
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
          @click="openEditAccount(ctxMenu.account)"
        >
          <Icon name="edit" :size="12" class="text-[var(--ddt-text-secondary)]" />
          <span>编辑账号</span>
        </button>

        <button
          v-if="!showingTeams"
          type="button"
          class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] flex items-center gap-2 cursor-pointer"
          @click="onCtxDeleteAccount"
        >
          <Icon name="trash" :size="12" />
          <span>{{ ctxMenu.confirmDelete ? '再次点击确认删除' : '删除账号' }}</span>
        </button>
      </template>
    </div>

    <TeamEditor v-if="teamEditor" v-bind="teamEditor" :teams="teams" :groups="groups" :accounts="accounts"
      :server-label="groupBadgeText" @close="teamEditor = null" @saved="onTeamSaved" />
    <TeamWindowMenu v-if="windowMenu" v-bind="windowMenu" :sessions="sessionByAccount" :grid="isLaunchpad"
      :muted="prefs?.global_mute" @toggle-mute="toggleGlobalMute" @close="closeContextMenu" @action="windowAction" />

    <component
      :is="edition.AccountGuardModal"
      v-if="edition.AccountGuardModal"
      :prompt="onlineGuardPrompt"
      @cancel="onlineGuardPrompt = null"
      @confirm="onConfirmOnlineGuardLaunch"
    />

    <!-- ==================== SAFE GUARD CONFIRMATION FOR LARGE GROUP LAUNCH ==================== -->
    <div
      v-if="launchGroupConfirm"
      class="absolute inset-0 z-40 bg-[var(--ddt-bg-overlay)] flex items-center justify-center p-4"
      @mousedown.self="launchGroupConfirm = null"
    >
      <div class="w-full max-w-[390px] bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] overflow-hidden">
        <div class="h-[32px] px-3 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-section-header)] flex items-center justify-between font-semibold">
          <span class="flex items-center gap-1.5 text-[var(--ddt-warn-text)]">
            <Icon name="alert" :size="14" />
            <span>大分组启动防误触提醒</span>
          </span>
          <button
            type="button"
            class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
            @click="launchGroupConfirm = null"
          >
            <Icon name="close" :size="14" />
          </button>
        </div>
        <div class="p-3.5 space-y-3 text-[12px]">
          <p class="text-[var(--ddt-text-primary)] leading-relaxed">
            分组「<strong>{{ launchGroupConfirm.group.name }}</strong>」共有
            <strong class="font-mono text-[var(--ddt-accent)]">{{ launchGroupConfirm.pendingCount }}</strong>
            个未登录账号。同时拉起过多游戏窗口会消耗大量内存并可能导致系统卡顿。
          </p>
          <div class="flex flex-wrap justify-end gap-1.5 pt-1">
            <button
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="launchGroupConfirm = null"
            >
              取消
            </button>
            <button
              v-if="launchGroupConfirm.pendingCount <= 16"
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="executeLaunchGroup(launchGroupConfirm.group.id)"
            >
              全部启动 ({{ launchGroupConfirm.pendingCount }})
            </button>
            <button
              type="button"
              class="px-3.5 py-1 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium rounded-[var(--ddt-radius-sm)] cursor-pointer"
              @click="executeLaunchGroup(launchGroupConfirm.group.id, SAFE_LAUNCH_GROUP_LIMIT)"
            >
              仅启动前 {{ SAFE_LAUNCH_GROUP_LIMIT }} 个
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- ==================== SAFE GUARD CONFIRMATION FOR LARGE BATCH LAUNCH ==================== -->
    <div
      v-if="launchBatchConfirm"
      class="absolute inset-0 z-40 bg-[var(--ddt-bg-overlay)] flex items-center justify-center p-4"
      @mousedown.self="launchBatchConfirm = null"
    >
      <div class="w-full max-w-[390px] bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] overflow-hidden">
        <div class="h-[32px] px-3 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-section-header)] flex items-center justify-between font-semibold">
          <span class="flex items-center gap-1.5 text-[var(--ddt-warn-text)]">
            <Icon name="alert" :size="14" />
            <span>批量启动数量提醒</span>
          </span>
          <button
            type="button"
            class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
            @click="launchBatchConfirm = null"
          >
            <Icon name="close" :size="14" />
          </button>
        </div>
        <div class="p-3.5 space-y-3 text-[12px]">
          <p class="text-[var(--ddt-text-primary)] leading-relaxed">
            本次待启动
            <strong class="font-mono text-[var(--ddt-accent)]">{{ launchBatchConfirm.pendingCount }}</strong>
            个未登录账号。同时拉起过多游戏窗口会消耗大量内存并可能导致系统卡顿。
          </p>
          <div class="flex flex-wrap justify-end gap-1.5 pt-1">
            <button
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="launchBatchConfirm = null"
            >
              取消
            </button>
            <button
              v-if="launchBatchConfirm.pendingCount <= 16"
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="executeBatchLaunch(launchBatchConfirm.accountIds, launchBatchConfirm.focusFirst, launchBatchConfirm.teamId)"
            >
              全部启动 ({{ launchBatchConfirm.pendingCount }})
            </button>
            <button
              type="button"
              class="px-3.5 py-1 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium rounded-[var(--ddt-radius-sm)] cursor-pointer"
              @click="executeLimitedBatchLaunch(launchBatchConfirm)"
            >
              仅启动前 {{ SAFE_LAUNCH_GROUP_LIMIT }} 个
            </button>
          </div>
        </div>
      </div>
    </div>

    <!-- ==================== ADAPTIVE MODAL (LAUNCHPAD) / INLINE DRAWER (SIDEBAR) ==================== -->
    <div
      v-if="drawer !== 'none'"
      data-ddt-part="drawer-backdrop"
      :class="
        isLaunchpad
          ? 'absolute inset-0 z-30 bg-[var(--ddt-bg-overlay)] flex items-center justify-center p-4'
          : 'absolute inset-0 z-30 bg-[var(--ddt-bg-menu)] flex flex-col'
      "
      @mousedown.self="!submitting && !tangoBusy && (drawer = 'none')"
    >
      <div
        data-ddt-part="drawer-panel"
        :class="
          isLaunchpad
            ? [
                'w-full max-h-[86vh] bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] flex flex-col overflow-hidden transition-[max-width] duration-150',
                drawer === 'batch-import'
                  ? batchImportTab === 'tango'
                    ? 'max-w-[780px] h-[84vh] max-h-[760px]'
                    : batchImportTab === 'channel'
                      ? 'max-w-[580px] h-[78vh] max-h-[700px]'
                      : 'max-w-[520px]'
                  : drawer === 'ext'
                    ? 'max-w-[500px]'
                    : 'max-w-[420px]',
              ]
            : 'w-full h-full flex flex-col min-h-0'
        "
      >
        <div class="h-[32px] px-3 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-section-header)] flex items-center justify-between font-semibold shrink-0">
          <span>
            {{
              drawer === 'group-create'
                ? '新建分组'
                : drawer === 'group-edit'
                  ? '编辑分组'
                  : drawer === 'account-create'
                    ? '添加账号'
                    : drawer === 'account-edit'
                      ? '编辑账号'
                      : drawer === 'batch-import'
                        ? '导入账号'
                        : edition.extraDrawerTitle
            }}
          </span>
          <button
            type="button"
            data-ddt-guard="keep"
            :disabled="submitting || tangoBusy"
            class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] disabled:opacity-40 cursor-pointer"
            @click="drawer = 'none'"
          >
            <Icon name="close" :size="14" />
          </button>
        </div>

        <!-- Group Form -->
        <form
          v-if="drawer === 'group-create' || drawer === 'group-edit'"
          class="p-3.5 space-y-3 flex-1 overflow-y-auto"
          @submit.prevent="submitGroupForm"
        >
          <div class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">游戏渠道</label>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="ch in channels"
                :key="ch.id"
                type="button"
                class="flex-1 min-w-[96px] px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
                :class="channelSelectBtnClass(ch.id, groupForm.channel === ch.id)"
                @click="selectGroupFormChannel(ch.id)"
              >
                {{ ch.name }}
              </button>
            </div>
          </div>

          <div class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">组名</label>
            <input
              v-model="groupForm.name"
              type="text"
              required
              :placeholder="
                groupForm.channel === '4399_classic'
                  ? '如：4399 主力团'
                  : groupChannelMeta.requires_server
                    ? '如：主力团'
                    : '如：QQ游戏大厅'
              "
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
            />
          </div>
          <div v-if="groupChannelMeta.requires_server" class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">区服</label>
            <select
              v-model="groupForm.server_key"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
            >
              <option v-for="srv in groupChannelServers" :key="srv.key" :value="srv.key">
                {{ srv.name }}
              </option>
            </select>
          </div>
          <div
            v-else
            class="px-2.5 py-2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-info-bg)] border border-[var(--ddt-info-border)] text-[var(--ddt-info-text)] text-[11px] leading-relaxed"
          >
            {{ groupChannelMeta.name }}采用官方统一入口，登录后在右侧选服页内直接选择区服（含全部合区），无需预设区服。
          </div>
          <div class="flex justify-end gap-1.5 pt-2">
            <button
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="drawer = 'none'"
            >
              取消
            </button>
            <button
              type="submit"
              :disabled="submitting"
              class="px-3.5 py-1 bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-accent-hover)] disabled:opacity-50 cursor-pointer"
            >
              保存
            </button>
          </div>
        </form>

        <!-- Account Form (Supports Zero-Group Auto Channel/Server Fallback) -->
        <form
          v-else-if="drawer === 'account-create' || drawer === 'account-edit'"
          class="p-3.5 space-y-2.5 flex-1 overflow-y-auto"
          @submit.prevent="submitAccountForm"
        >
          <div v-if="drawer === 'account-create'" class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">游戏渠道</label>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="ch in channels"
                :key="ch.id"
                type="button"
                class="flex-1 min-w-[96px] px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
                :class="channelSelectBtnClass(ch.id, accForm.channel === ch.id)"
                @click="selectAccFormChannel(ch.id)"
              >
                {{ ch.name }}
              </button>
            </div>
          </div>

          <div
            v-if="(drawer === 'account-create' && accChannelGroups.length > 0) || (drawer === 'account-edit' && groups.length > 0)"
            class="space-y-1"
          >
            <div class="flex items-center justify-between">
              <label class="block text-[var(--ddt-text-secondary)]">所属分组</label>
              <button
                v-if="drawer === 'account-create'"
                type="button"
                class="text-[11px] text-[var(--ddt-accent)] hover:underline cursor-pointer"
                @click="openCreateGroup(accForm.channel)"
              >
                + 新建分组
              </button>
              <span
                v-else
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px]"
                :class="channelBadgeClass(accForm.channel, { border: true, sidebar: true })"
              >
                {{ accChannelMeta.name }}
              </span>
            </div>
            <select
              v-model="accForm.group_id"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
              @change="onEditAccountGroupChange"
            >
              <option
                v-for="g in drawer === 'account-create' ? accChannelGroups : groups"
                :key="g.id"
                :value="g.id"
              >
                {{ g.name }} ({{ groupBadgeText(g) }})
              </option>
            </select>
          </div>

          <div v-else-if="accChannelMeta.requires_server" class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">所属区服（保存时自动建立分组）</label>
            <select
              v-model="accForm.server_key"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
            >
              <option v-for="srv in accChannelServers" :key="srv.key" :value="srv.key">
                {{ srv.name }}
              </option>
            </select>
          </div>

          <div
            v-else
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-info-bg)] border border-[var(--ddt-info-border)] text-[var(--ddt-info-text)] text-[11px] leading-snug"
          >
            保存时将自动创建并归入「{{ accChannelMeta.name }}」分组，登录后在官方选服页自由选区。
          </div>

          <!-- Quick Paste Auto-Fill -->
          <div class="space-y-1 pb-2.5 border-b border-[var(--ddt-border)]">
            <div class="flex items-center gap-1">
              <input
                v-model="quickPasteText"
                type="text"
                autocomplete="off"
                :placeholder="quickPastePlaceholder(accChannelMeta)"
                title="支持空格、----、Tab、|、逗号、冒号、斜杠、换行或带标签格式"
                class="flex-1 min-w-0 px-2.5 py-1.5 bg-[var(--ddt-bg-subtle)] border border-dashed border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:bg-[var(--ddt-bg-card)] focus:border-solid focus:border-[var(--ddt-accent)] focus:outline-none"
                @paste="onQuickPaste"
                @input="onQuickInput"
              />
              <button
                type="button"
                class="p-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-accent-soft)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-accent)] shrink-0 cursor-pointer"
                title="从剪贴板一键识别填入"
                @click="onReadClipboardQuick"
              >
                <Icon name="clipboard" :size="14" />
              </button>
            </div>
            <div
              v-if="quickParseHint"
              class="text-[11px] truncate"
              :class="quickParseErr ? 'text-[var(--ddt-danger-text)]' : 'text-[var(--ddt-success-text)]'"
            >
              {{ quickParseHint }}
            </div>
          </div>

          <div class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">{{ accChannelMeta.account_label }}</label>
            <input
              v-model="accForm.username"
              type="text"
              required
              autocomplete="off"
              :placeholder="accChannelMeta.account_hint"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
              @paste="onUsernamePaste"
            />
          </div>
          <div class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">
              {{
                drawer === 'account-edit'
                  ? accChannelMeta.password_optional
                    ? accForm.has_password
                      ? '新密码（留空保持当前预填密码）'
                      : '密码（选填，填写后自动预填）'
                    : '新密码（留空不改）'
                  : accChannelMeta.password_optional
                    ? '密码（选填）'
                    : '密码'
              }}
            </label>
            <div class="relative flex items-center">
              <input
                v-model="accForm.password"
                :type="showPwd ? 'text' : 'password'"
                :required="drawer === 'account-create' && !accChannelMeta.password_optional && !accFormReusesChannelPwd"
                :disabled="accForm.clear_password"
                :placeholder="accFormReusesChannelPwd ? '留空将直接复用同渠道已保存密码' : passwordInputPlaceholder(accChannelMeta)"
                autocomplete="off"
                class="w-full pl-2.5 pr-7 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] disabled:opacity-50 focus:outline-none focus:border-[var(--ddt-accent)]"
              />
              <button
                type="button"
                class="absolute right-1.5 text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
                @click="showPwd = !showPwd"
              >
                <Icon :name="showPwd ? 'eye-off' : 'eye'" :size="13" />
              </button>
            </div>
            <div v-if="accFormReusesChannelPwd" class="text-[11px] text-[var(--ddt-success-text)] leading-snug">
              已检测到同渠道保存密码，密码留空可直接复用；填写新密码则同步更新。
            </div>
            <div v-if="accFormSharedOtherGroupCount > 0" class="text-[11px] text-[var(--ddt-info-text)] leading-snug">
              修改密码将自动同步至同渠道下另外 {{ accFormSharedOtherGroupCount }} 个分组中的该账号。
            </div>
            <div v-if="accChannelMeta.password_hint" class="text-[11px] text-[var(--ddt-text-muted)] leading-snug">
              {{ accChannelMeta.password_hint }}
            </div>
            <label
              v-if="drawer === 'account-edit' && accChannelMeta.password_optional && accForm.has_password"
              class="flex items-center gap-1.5 pt-0.5 text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer select-none"
            >
              <input v-model="accForm.clear_password" type="checkbox" class="accent-[var(--ddt-accent)]" />
              <span>{{ clearPasswordLabel(accChannelMeta) }}</span>
            </label>
          </div>
          <div class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">备注（选填）</label>
            <input
              v-model="accForm.remark"
              type="text"
              placeholder="留空显示角色名或账号"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
            />
          </div>
          <div class="space-y-1">
            <label class="block text-[var(--ddt-text-secondary)]">
              {{
                drawer === 'account-edit' && accForm.has_secondary_password
                  ? '二级密码（留空保持当前，输入新值可覆盖）'
                  : '二级密码（选填，用于一键复制）'
              }}
            </label>
            <div class="relative flex items-center">
              <input
                v-model="accForm.secondary_password"
                :type="showSecPwd ? 'text' : 'password'"
                :disabled="accForm.clear_secondary_password"
                :placeholder="
                  drawer === 'account-edit' && accForm.has_secondary_password
                    ? '已加密保存，留空不改'
                    : '不在界面直接展示，列表可一键复制'
                "
                autocomplete="off"
                class="w-full pl-2.5 pr-7 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] disabled:opacity-50 focus:outline-none focus:border-[var(--ddt-accent)]"
              />
              <button
                type="button"
                class="absolute right-1.5 text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
                :title="showSecPwd ? '隐藏输入' : '显示输入'"
                @click="showSecPwd = !showSecPwd"
              >
                <Icon :name="showSecPwd ? 'eye-off' : 'eye'" :size="13" />
              </button>
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] leading-snug">
              本地加密保存且不在界面明文展示，设置后可在账号列表与已登录栏一键复制。
            </div>
            <label
              v-if="drawer === 'account-edit' && accForm.has_secondary_password"
              class="flex items-center gap-1.5 pt-0.5 text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer select-none"
            >
              <input v-model="accForm.clear_secondary_password" type="checkbox" class="accent-[var(--ddt-accent)]" />
              <span>清除已保存的二级密码</span>
            </label>
          </div>
          <component
            :is="edition.AccountEditExtra"
            v-if="drawer === 'account-edit' && edition.AccountEditExtra && editingAccount"
            :account="editingAccount"
            :supported="isAccountOnlineCheckSupported(editingAccount)"
            :guarded="isAccountOnlineGuardMarked(editingAccount)"
            :mode-off="edition.isAccountOnlineGuardModeOff(prefs)"
            @toggle-guard="onToggleAccountOnlineGuard(editingAccount, $event)"
          />
          <div class="flex justify-end gap-1.5 pt-2">
            <button
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="drawer = 'none'"
            >
              取消
            </button>
            <button
              type="submit"
              :disabled="submitting"
              class="px-3.5 py-1 bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-accent-hover)] disabled:opacity-50 cursor-pointer"
            >
              保存
            </button>
          </div>
        </form>

        <!-- Unified Import Drawer (3 Orthogonal Sources: Text Paste | Tango Browser | Same-Channel Reuse) -->
        <div
          v-else-if="drawer === 'batch-import'"
          class="flex-1 flex flex-col min-h-0 overflow-hidden"
        >
          <div class="px-3 py-1.5 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-panel)] flex items-center shrink-0">
            <div class="flex items-center w-full bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] p-0.5 rounded-[var(--ddt-radius-sm)]">
              <button
                type="button"
                class="flex-1 py-1 px-2 rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center justify-center gap-1 cursor-pointer transition whitespace-nowrap"
                :class="
                  batchImportTab === 'text'
                    ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                    : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
                "
                @click="batchImportTab = 'text'"
              >
                <Icon name="import" :size="12" />
                <span>文本批量</span>
              </button>
              <button
                v-if="!isMacOS"
                type="button"
                class="flex-1 py-1 px-2 rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center justify-center gap-1 cursor-pointer transition whitespace-nowrap"
                :class="
                  batchImportTab === 'tango'
                    ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                    : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
                "
                @click="batchImportTab = 'tango'"
              >
                <Icon name="folder-open" :size="12" />
                <span>糖果浏览器</span>
              </button>
              <button
                type="button"
                class="flex-1 py-1 px-2 rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center justify-center gap-1 cursor-pointer transition whitespace-nowrap"
                :class="
                  batchImportTab === 'channel'
                    ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                    : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
                "
                @click="batchImportTab = 'channel'"
              >
                <Icon name="layers" :size="12" />
                <span>同渠道复用</span>
              </button>
            </div>
          </div>

          <TangoImportPanel
            v-if="!isMacOS && batchImportTab === 'tango'"
            @close="drawer = 'none'"
            @notify="notify"
            @busy="tangoBusy = $event"
          />

          <ChannelImportPanel
            v-else-if="batchImportTab === 'channel'"
            :groups="groups"
            :accounts="accounts"
            :channels="channels"
            :servers="servers"
            :initial-group-id="batchForm.group_id"
            :initial-channel="batchForm.channel"
            :initial-server-key="batchForm.server_key"
            @close="drawer = 'none'"
            @notify="notify"
          />

          <form
            v-else
            class="p-3.5 space-y-2.5 flex-1 flex flex-col min-h-0 overflow-y-auto"
            @submit.prevent="submitBatchImport"
          >
          <div class="space-y-1 shrink-0">
            <label class="block text-[var(--ddt-text-secondary)]">游戏渠道</label>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="ch in channels"
                :key="ch.id"
                type="button"
                class="flex-1 min-w-[96px] px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
                :class="channelSelectBtnClass(ch.id, batchForm.channel === ch.id)"
                @click="selectBatchFormChannel(ch.id)"
              >
                {{ ch.name }}
              </button>
            </div>
          </div>

          <div v-if="batchChannelGroups.length > 0" class="space-y-1 shrink-0">
            <label class="block text-[var(--ddt-text-secondary)]">导入到分组</label>
            <select
              v-model="batchForm.group_id"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
            >
              <option v-for="g in batchChannelGroups" :key="g.id" :value="g.id">
                {{ g.name }} ({{ groupBadgeText(g) }})
              </option>
            </select>
          </div>

          <div v-else-if="batchChannelMeta.requires_server" class="space-y-1 shrink-0">
            <label class="block text-[var(--ddt-text-secondary)]">导入到区服（保存时自动建立分组）</label>
            <select
              v-model="batchForm.server_key"
              class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
            >
              <option v-for="srv in batchChannelServers" :key="srv.key" :value="srv.key">
                {{ srv.name }}
              </option>
            </select>
          </div>

          <div
            v-else
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-info-bg)] border border-[var(--ddt-info-border)] text-[var(--ddt-info-text)] text-[11px] shrink-0"
          >
            导入时将自动建立并归入「{{ batchChannelMeta.name }}」分组；密码留空时支持扫码 / 快捷登录。
          </div>

          <div class="space-y-1 flex-1 flex flex-col min-h-[150px]">
            <div class="flex items-center justify-between">
              <label class="text-[var(--ddt-text-secondary)]">账号列表（每行一个）</label>
              <button
                type="button"
                class="text-[11px] text-[var(--ddt-accent)] hover:underline flex items-center gap-1 cursor-pointer"
                @click="onReadClipboardBatch"
              >
                <Icon name="clipboard" :size="12" />
                <span>从剪贴板读取</span>
              </button>
            </div>
            <textarea
              v-model="batchForm.raw_text"
              rows="7"
              :placeholder="batchImportPlaceholder(batchChannelMeta)"
              class="w-full flex-1 min-h-[130px] p-2.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] font-mono text-[12px] leading-relaxed resize-y focus:outline-none focus:border-[var(--ddt-accent)]"
            />
          </div>

          <div class="px-2.5 py-1.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center justify-between gap-2 shrink-0">
            <span :class="batchParsed.valid.length > 0 ? 'text-[var(--ddt-success-text)] font-medium' : 'text-[var(--ddt-text-muted)]'">
              已识别 {{ batchParsed.valid.length }} 个有效账号
            </span>
            <span v-if="batchParsed.invalidLines.length > 0" class="text-[var(--ddt-warn-text)] truncate">
              {{ batchParsed.invalidLines.length }} 行未识别（第 {{ batchParsed.invalidLines.slice(0, 4).join(', ') }}{{ batchParsed.invalidLines.length > 4 ? '...' : '' }} 行）
            </span>
          </div>

          <div class="flex justify-end gap-1.5 pt-1 shrink-0">
            <button
              type="button"
              class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="drawer = 'none'"
            >
              取消
            </button>
            <button
              type="submit"
              :disabled="submitting || batchParsed.valid.length === 0"
              class="px-3.5 py-1 bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-accent-hover)] disabled:opacity-50 cursor-pointer"
            >
              {{ submitting ? '正在导入...' : `导入 ${batchParsed.valid.length || ''} 个账号` }}
            </button>
          </div>
          </form>
        </div>

        <component
          :is="edition.ExtDrawer"
          v-else-if="drawer === 'ext' && edition.ExtDrawer"
          :state="state"
          @notify="notify"
          @close="drawer = 'none'"
          @open-settings="openSettings"
        />
      </div>
    </div>

    <!-- Floating Drag Preview Badge -->
    <div
      v-if="drag.dragKind.value === 'session'"
      class="fixed z-50 px-1.5 py-1 rounded-[var(--ddt-radius-sm)] shadow-md text-[11px] font-medium flex items-center gap-1 pointer-events-none"
      :class="drag.sessionOutside.value ? 'bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)]' : 'border border-[var(--ddt-accent)] bg-[var(--ddt-bg-menu)] text-[var(--ddt-text-on-active)]'"
      :style="{ right: '4px', left: isCollapsed ? '4px' : undefined, top: `clamp(4px, ${drag.ghostPos.value.y + 12}px, calc(100% - 32px))`, maxWidth: 'calc(100% - 8px)' }"
    >
      <template v-if="isCollapsed">{{ drag.sessionOutside.value ? (draggedSession?.detached ? '显示' : '弹出') : '排序' }}</template>
      <template v-else>
        <Icon :name="drag.sessionOutside.value ? 'external' : 'grip'" :size="12" />
        <span class="truncate">{{ drag.ghostLabel.value }}</span>
        <span class="shrink-0">{{ sessionDropHint }}</span>
      </template>
    </div>
    <div
      v-else-if="drag.isDragging.value && drag.ghostLabel.value"
      class="fixed z-50 px-2.5 py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-accent)] rounded-[var(--ddt-radius-md)] shadow-md text-[12px] font-medium text-[var(--ddt-text-on-active)] flex items-center gap-1.5 pointer-events-none max-w-[220px]"
      :style="{ left: `${drag.ghostPos.value.x + 12}px`, top: `${drag.ghostPos.value.y + 12}px` }"
    >
      <Icon name="grip" :size="11" class="text-[var(--ddt-accent)] shrink-0" />
      <span class="truncate">{{ drag.ghostLabel.value }}</span>
    </div>

    <!-- 10-Second Auto-Rollback Theme Preview Confirmation Banner -->
    <div
      v-if="state?.theme?.previewing"
      data-ddt-part="theme-preview-banner"
      class="fixed bottom-3 z-50 shadow-xl border border-emerald-400/60 bg-slate-900/95 text-white rounded-[4px]"
      :class="
        isCollapsed
          ? 'left-1 right-1 p-1 flex flex-col items-center gap-1 text-[10px]'
          : isLaunchpad
            ? 'left-1/2 -translate-x-1/2 px-3.5 py-2 flex items-center gap-3 text-[12px]'
            : 'left-2 right-2 px-2.5 py-2 flex flex-col gap-1.5 text-[11px]'
      "
    >
      <div v-if="isCollapsed" class="font-mono font-semibold text-emerald-300">{{ previewRemainSec }}s</div>
      <div v-else class="flex items-center justify-between gap-2">
        <span class="font-medium truncate">预览「{{ state.theme.active_name }}」</span>
        <span class="font-mono text-emerald-300 shrink-0">{{ previewRemainSec }}s 后自动还原</span>
      </div>
      <div class="flex items-center gap-1.5" :class="isCollapsed ? 'flex-col w-full' : 'justify-end'">
        <button
          type="button"
          class="px-2 py-1 rounded-[2px] bg-emerald-600 hover:bg-emerald-500 text-white font-medium cursor-pointer"
          :class="isCollapsed ? 'w-full py-0.5 text-[10px]' : ''"
          @click="onConfirmThemePreview"
        >
          {{ isCollapsed ? '保留' : '保留样式' }}
        </button>
        <button
          type="button"
          class="px-2 py-1 rounded-[2px] bg-slate-700 hover:bg-slate-600 text-slate-100 cursor-pointer"
          :class="isCollapsed ? 'w-full py-0.5 text-[10px]' : ''"
          @click="onCancelThemePreview"
        >
          {{ isCollapsed ? '还原' : '立即还原' }}
        </button>
      </div>
    </div>

    <!-- Safe Old Data Directory Cleanup Confirmation Modal -->
    <DataDirCleanupModal
      :open="showOldDataCleanupModal"
      :notice="state?.post_migration_notice || null"
      @close="showOldDataCleanupModal = false"
      @notify="(msg, isErr) => notify(msg, isErr)"
    />

    <!-- Minimal Bottom Toast (Width-adaptive for Launchpad vs Sidebar) -->
    <div
      v-if="toastText"
      data-ddt-part="toast"
      class="absolute bottom-2.5 z-40 px-3 py-1.5 text-white rounded-[var(--ddt-radius-sm)] shadow-md pointer-events-none"
      :class="[
        toastErr
          ? 'bg-red-700 whitespace-normal [overflow-wrap:anywhere] leading-snug text-left'
          : 'bg-[var(--ddt-bg-toast)] truncate text-center',
        isLaunchpad
          ? (toastErr ? 'left-1/2 -translate-x-1/2 w-max max-w-[min(560px,calc(100vw-24px))]' : 'left-1/2 -translate-x-1/2 max-w-[440px]')
          : 'left-2 right-2',
      ]"
    >
      {{ toastText }}
    </div>
  </div>
</template>
