<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from './components/Icon.vue'
import SpeedControl from './components/SpeedControl.vue'
import PowerTable from './components/PowerTable.vue'
import { api } from './api'
import { edition } from './edition'
import { syncAppTheme } from './theme/engine'
import type { AccountView, AppState, ChannelOption, ClassicServerOption, FlashQuality, Group, SessionView } from './types'
import { accountLabel, buildFourCharStamp } from './utils/stamp'
import { parseBatchAccounts, parseQuickAccount } from './utils/parseAccount'
import { formatSpeedChip } from './utils/speed'
import { useDragReorder } from './composables/useDragReorder'

const state = ref<AppState | null>(null)
const showSearch = ref(false)
const searchQuery = ref('')
const channelFilter = ref<string>('all')
const toastText = ref('')
const toastErr = ref(false)
let toastTimer: number | undefined

// Modal / inline drawer form state (CRUD, batch import & optional extension drawer)
type DrawerMode = 'none' | 'group-create' | 'group-edit' | 'account-create' | 'account-edit' | 'batch-import' | 'ext'
const drawer = ref<DrawerMode>('none')
const submitting = ref(false)
const showPwd = ref(false)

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
})
const batchForm = ref({ group_id: '', channel: '7road_classic', server_key: 'classic_4', raw_text: '' })
const quickPasteText = ref('')
const quickParseHint = ref('')
const quickParseErr = ref(false)

// Selected account row in Explorer (single-click highlights only; double-click or ▶ launches)
const selectedAccountId = ref('')
const explorerRef = ref<HTMLElement | null>(null)
const sessionsRef = ref<HTMLElement | null>(null)

// Account & Session right-click context menu state
const ctxMenu = ref<{
  visible: boolean
  x: number
  y: number
  account: AccountView | null
  confirmDelete: boolean
}>({
  visible: false,
  x: 0,
  y: 0,
  account: null,
  confirmDelete: false,
})

const sessCtxMenu = ref<{
  visible: boolean
  x: number
  y: number
  session: SessionView | null
}>({
  visible: false,
  x: 0,
  y: 0,
  session: null,
})

// Two-click inline delete confirmation
const confirmDeleteKey = ref('')
let confirmTimer: number | undefined

// Responsive width observer for hiding/showing secondary username hints
const rootWidth = ref(244)
const draggingH = ref(false)
const localPaneHeight = ref(164)

// On-demand local clock (250ms) active ONLY when a background session is awaiting turn action
const nowMs = ref(Date.now())
let turnClockTimer: number | undefined

// Theme 10s preview countdown & emergency rollback
const previewRemainSec = ref(0)
let previewCountdownTimer: number | undefined
let lastPreviewRev = 0

let es: EventSource | null = null

function notify(msg: string, isErr = false) {
  toastText.value = msg
  toastErr.value = isErr
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastText.value = ''
  }, isErr ? 5000 : 2000)
}

function closeContextMenu() {
  if (ctxMenu.value.visible) {
    ctxMenu.value.visible = false
    ctxMenu.value.confirmDelete = false
  }
  if (sessCtxMenu.value.visible) {
    sessCtxMenu.value.visible = false
  }
}

function connectEvents() {
  es?.close()
  es = new EventSource('/api/events')
  es.addEventListener('state', (ev) => {
    try {
      const next = JSON.parse((ev as MessageEvent).data) as AppState
      state.value = next
      if (!draggingH.value && next.preferences?.active_pane_height) {
        localPaneHeight.value = next.preferences.active_pane_height
      }
    } catch {
      // ignore malformed frame
    }
  })
  es.onerror = () => {
    window.setTimeout(() => {
      if (!state.value) {
        api.getState().then((s) => (state.value = s)).catch(() => {})
      }
    }, 1000)
  }
}

function updateRootWidth() {
  rootWidth.value = window.innerWidth
  closeContextMenu()
}

function onGlobalKeydown(ev: KeyboardEvent) {
  if (ev.ctrlKey && ev.altKey && ev.shiftKey && ev.key.toLowerCase() === 'r') {
    ev.preventDefault()
    void api.resetTheme().then(() => notify('已通过急救快捷键恢复默认浅色主题')).catch(() => {})
    return
  }
  if (ev.key === 'Escape') {
    if (ctxMenu.value.visible || sessCtxMenu.value.visible) {
      closeContextMenu()
      return
    }
    if (drawer.value !== 'none' && !submitting.value) {
      drawer.value = 'none'
      return
    }
    if (isLaunchpad.value && searchQuery.value) {
      searchQuery.value = ''
    }
  }
}

onMounted(async () => {
  updateRootWidth()
  window.addEventListener('resize', updateRootWidth)
  window.addEventListener('click', closeContextMenu)
  window.addEventListener('keydown', onGlobalKeydown)
  try {
    const s = await api.getState()
    state.value = s
    localPaneHeight.value = s.preferences.active_pane_height || 164
    const viewName =
      s.sessions.length === 0
        ? 'launchpad'
        : s.preferences.sidebar_collapsed || rootWidth.value < 100
          ? 'sidebar_collapsed'
          : 'sidebar_expanded'
    edition.trackPV(viewName)
  } catch {
    // wait for SSE
  }
  connectEvents()
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', updateRootWidth)
  window.removeEventListener('click', closeContextMenu)
  window.removeEventListener('keydown', onGlobalKeydown)
  window.clearInterval(turnClockTimer)
  window.clearInterval(previewCountdownTimer)
  es?.close()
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

const prefs = computed(() => state.value?.preferences)
const isLaunchpad = computed(() => (state.value ? state.value.sessions.length === 0 : rootWidth.value > 450))
const isCollapsed = computed(() => {
  if (!state.value || isLaunchpad.value) return false
  return state.value.preferences.sidebar_collapsed || rootWidth.value < 100
})

watch([isLaunchpad, isCollapsed], ([launchpad, collapsed], [prevLaunchpad, prevCollapsed]) => {
  if (!state.value) return
  if (launchpad !== prevLaunchpad || collapsed !== prevCollapsed) {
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
const groups = computed(() => state.value?.groups || [])
const accounts = computed(() => state.value?.accounts || [])
const sessions = computed(() => state.value?.sessions || [])
const activeSessionId = computed(() => state.value?.active_session_id || '')
const turnAlertEnabled = computed(() => prefs.value?.turn_alert_enabled ?? true)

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

function channelFilterActiveClass(chId: string): string {
  if (chId === 'qqgame_classic') return 'bg-[var(--ddt-bg-card)] text-[var(--ddt-badge-qq-text)] font-medium shadow-xs'
  if (chId === '4399_classic') return 'bg-[var(--ddt-bg-card)] text-[var(--ddt-badge-4399-text)] font-medium shadow-xs'
  return 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
}

function channelBadgeClass(ch?: string, opts?: { border?: boolean; sidebar?: boolean }): string {
  const id = normalizeChannel(ch)
  if (id === 'qqgame_classic') {
    return opts?.border
      ? 'bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)] border border-[var(--ddt-badge-qq-border)]'
      : 'bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)]'
  }
  if (id === '4399_classic') {
    return opts?.border
      ? 'bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)] border border-[var(--ddt-badge-4399-border)]'
      : 'bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)]'
  }
  return opts?.border
    ? 'bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)] border border-[var(--ddt-badge-7road-border)]'
    : 'bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)]'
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
  const g = groups.value.find((grp) => grp.id === a.group_id)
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

const hasMultipleGroupChannels = computed(() => {
  const set = new Set(groups.value.map((g) => groupChannel(g)))
  return set.size > 1
})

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

function accountsInGroup(groupId: string): AccountView[] {
  const q = searchQuery.value.trim().toLowerCase()
  const filtered = accounts.value.filter((a) => {
    if (a.group_id !== groupId) return false
    if (!q) return true
    return (
      a.username.toLowerCase().includes(q) ||
      a.remark.toLowerCase().includes(q) ||
      Boolean(a.role_nick && a.role_nick.toLowerCase().includes(q))
    )
  })
  if (
    !q &&
    drag.dragKind.value === 'account' &&
    drag.dragGroupId.value === groupId &&
    drag.accPreviewIds.value
  ) {
    const byId = new Map(filtered.map((a) => [a.id, a]))
    const ordered: AccountView[] = []
    for (const id of drag.accPreviewIds.value) {
      const hit = byId.get(id)
      if (hit) ordered.push(hit)
    }
    return ordered
  }
  return filtered
}

async function commitGroupOrder(orderedIDs: string[]) {
  if (state.value) {
    const byId = new Map(state.value.groups.map((g) => [g.id, g]))
    const next: Group[] = []
    for (const id of orderedIDs) {
      const g = byId.get(id)
      if (g) next.push({ ...g, sort_order: next.length + 1 })
    }
    if (next.length === state.value.groups.length) {
      state.value = { ...state.value, groups: next }
    }
  }
  try {
    await api.reorderGroups(orderedIDs)
  } catch (e) {
    notify((e as Error).message, true)
    api.getState().then((s) => (state.value = s)).catch(() => {})
  }
}

async function commitAccountOrder(groupId: string, orderedIDs: string[]) {
  if (state.value) {
    const groupAccById = new Map(
      state.value.accounts.filter((a) => a.group_id === groupId).map((a) => [a.id, a])
    )
    const reorderedGroup: AccountView[] = []
    for (const id of orderedIDs) {
      const a = groupAccById.get(id)
      if (a) reorderedGroup.push(a)
    }
    if (reorderedGroup.length === groupAccById.size) {
      let ptr = 0
      const nextAccounts = state.value.accounts.map((a, idx) => {
        if (a.group_id !== groupId) return { ...a, sort_order: idx + 1 }
        const picked = reorderedGroup[ptr++]
        return { ...picked, sort_order: idx + 1 }
      })
      state.value = { ...state.value, accounts: nextAccounts }
    }
  }
  try {
    await api.reorderAccounts(groupId, orderedIDs)
  } catch (e) {
    notify((e as Error).message, true)
    api.getState().then((s) => (state.value = s)).catch(() => {})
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
    api.getState().then((s) => (state.value = s)).catch(() => {})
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
  getGroupIds: () => groups.value.map((g) => g.id),
  getGroupAccountIds: (groupId: string) =>
    accounts.value.filter((a) => a.group_id === groupId).map((a) => a.id),
  getSessionIds: () => sessions.value.map((s) => s.id),
  isDisabled: () => Boolean(searchQuery.value.trim()) || channelFilter.value !== 'all' || drawer.value !== 'none',
  isSessionDisabled: () => drawer.value !== 'none',
  onCommitGroups: commitGroupOrder,
  onCommitAccounts: commitAccountOrder,
  onCommitSessions: commitSessionOrder,
})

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
  if (r && nick && nick !== r) {
    return `${nick} · ${maskUsername(a.username)}`
  }
  if (r || nick) {
    return `${prefix} ${maskUsername(a.username)}`
  }
  if (ch === 'qqgame_classic') return `QQ ${a.username}`
  if (ch === '4399_classic') return `4399 ${a.username}`
  return '未设置备注'
}

function accountCardDefaultHint(a: AccountView): string {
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

const visibleGroups = computed(() => {
  const cf = channelFilter.value
  const q = searchQuery.value.trim()
  return groups.value.filter((g) => {
    if (cf !== 'all' && groupChannel(g) !== cf) return false
    if (!q) return true
    return accountsInGroup(g.id).length > 0
  })
})

// Flattened list of currently expanded & visible accounts for ArrowUp/ArrowDown/Enter keyboard navigation
const flatVisibleAccounts = computed<AccountView[]>(() => {
  const list: AccountView[] = []
  const searching = Boolean(searchQuery.value.trim())
  for (const g of visibleGroups.value) {
    if (!g.collapsed || searching) {
      list.push(...accountsInGroup(g.id))
    }
  }
  return list
})

const secActiveOpen = computed(() => prefs.value?.sec_active_open ?? true)
const secExplorerOpen = computed(() => prefs.value?.sec_explorer_open ?? true)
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
  try {
    await api.updatePreferences({ sidebar_collapsed: !isCollapsed.value })
  } catch (e) {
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

function selectAccount(accId: string) {
  if (drag.shouldSuppressClick()) return
  selectedAccountId.value = accId
}

async function onLaunchAccount(accId: string, focus = true) {
  if (drag.shouldSuppressClick()) return
  closeContextMenu()
  selectedAccountId.value = accId
  if (focus) {
    releaseSidebarFocus()
  }
  try {
    await api.launchAccount(accId, focus)
    if (!focus) {
      notify('已在后台静默启动登录')
    }
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onLaunchGroup(groupId: string) {
  try {
    const res = await api.launchGroup(groupId)
    notify(`已启动 ${res.started} 个账号`)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onActivateSession(sid: string) {
  if (drag.shouldSuppressClick()) return
  releaseSidebarFocus()
  try {
    await api.activateSession(sid)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onToggleMute(s: SessionView) {
  try {
    await api.muteSession(s.id, !s.muted)
  } catch (e) {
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
    await api.closeSession(sid)
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onRestartSession(sid: string) {
  closeContextMenu()
  if (!sid) return
  try {
    await api.restartSession(sid)
    notify('正在重启该账号...')
  } catch (e) {
    notify((e as Error).message, true)
  }
}

async function onCycleSession(delta: 1 | -1) {
  releaseSidebarFocus()
  try {
    await api.cycleSession(delta)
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
  const hk = prefs.value?.hotkey_toggle_power_table ? ` (${prefs.value.hotkey_toggle_power_table})` : ''
  const modeLbl = prefs.value?.power_table_mode === 'float' ? '独立置顶浮窗' : '底部贴靠栏'
  return prefs.value?.power_table_enabled
    ? `力度表：已开启 · ${modeLbl}${hk}（点击关闭）`
    : `力度表：已关闭 · 默认${modeLbl}${hk}（点击开启）`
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

function openSessionContextMenu(ev: MouseEvent, s: SessionView) {
  ctxMenu.value.visible = false
  const menuW = 152
  const menuH = state.value?.session_order_customized ? 160 : 128
  const x = Math.max(4, Math.min(window.innerWidth - menuW - 4, ev.clientX))
  const y = Math.max(4, Math.min(window.innerHeight - menuH - 4, ev.clientY))
  sessCtxMenu.value = {
    visible: true,
    x,
    y,
    session: s,
  }
}

async function onToggleGroupCollapse(g: Group) {
  if (drag.shouldSuppressClick()) return
  try {
    await api.updateGroup(g.id, { collapsed: !g.collapsed })
  } catch {
    // ignore
  }
}

async function onCollapseAllGroups() {
  const anyOpen = groups.value.some((g) => !g.collapsed)
  await Promise.all(groups.value.map((g) => api.updateGroup(g.id, { collapsed: anyOpen }).catch(() => {})))
}

// --- Keyboard Navigation & Right-Click Context Menu for Explorer ---
function scrollAccountIntoView(accId: string) {
  nextTick(() => {
    const el = explorerRef.value?.querySelector(`[data-acc-id="${accId}"]`) as HTMLElement | null
    el?.scrollIntoView({ block: 'nearest' })
  })
}

function onExplorerKeydown(ev: KeyboardEvent) {
  const list = flatVisibleAccounts.value
  if (list.length === 0) return

  const isPrevKey = ev.key === 'ArrowUp' || (isLaunchpad.value && ev.key === 'ArrowLeft')
  const isNextKey = ev.key === 'ArrowDown' || (isLaunchpad.value && ev.key === 'ArrowRight')

  if (isNextKey || isPrevKey) {
    ev.preventDefault()
    const idx = list.findIndex((a) => a.id === selectedAccountId.value)
    let nextIdx = 0
    if (isNextKey) {
      nextIdx = idx < 0 ? 0 : Math.min(list.length - 1, idx + 1)
    } else {
      nextIdx = idx <= 0 ? 0 : idx - 1
    }
    selectedAccountId.value = list[nextIdx].id
    scrollAccountIntoView(selectedAccountId.value)
  } else if (ev.key === 'Enter' && selectedAccountId.value) {
    ev.preventDefault()
    if (list.some((a) => a.id === selectedAccountId.value)) {
      onLaunchAccount(selectedAccountId.value, true)
    }
  }
}

function openAccountContextMenu(ev: MouseEvent, acc: AccountView) {
  selectedAccountId.value = acc.id
  const menuW = 160
  const menuH = 132
  const x = Math.max(4, Math.min(window.innerWidth - menuW - 4, ev.clientX))
  const y = Math.max(4, Math.min(window.innerHeight - menuH - 4, ev.clientY))
  ctxMenu.value = {
    visible: true,
    x,
    y,
    account: acc,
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
  const ch = normalizeChannel(defaultChannel || (channelFilter.value !== 'all' ? channelFilter.value : '7road_classic'))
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
  quickPasteText.value = ''
  quickParseHint.value = ''
  quickParseErr.value = false

  let ch = normalizeChannel(defaultChannel || (channelFilter.value !== 'all' ? channelFilter.value : '7road_classic'))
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
  }
  drawer.value = 'account-create'
}

async function openBatchImport(defaultGroupId = '', defaultServerKey = '', defaultChannel = '') {
  closeContextMenu()
  await ensureExpandedForDrawer()
  let ch = normalizeChannel(defaultChannel || (channelFilter.value !== 'all' ? channelFilter.value : '7road_classic'))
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
  batchForm.value = {
    group_id: targetGroupId,
    channel: meta.id,
    server_key: fallbackSrv,
    raw_text: '',
  }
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
  if (drawer.value === 'account-create' && !meta.password_optional && !accForm.value.password) {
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
      })
    }
    drawer.value = 'none'
  } catch (e) {
    notify((e as Error).message, true)
  } finally {
    submitting.value = false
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

    <!-- ==================== FULL-WINDOW GRID LAUNCHPAD (0 RUNNING SESSIONS) ==================== -->
    <template v-if="isLaunchpad">
      <!-- Top Workbench Toolbar -->
      <div
        data-ddt-part="topbar"
        class="relative z-10 h-[44px] px-4 bg-[var(--ddt-bg-toolbar)] border-b border-[var(--ddt-border)] flex items-center justify-between gap-3 shrink-0"
      >
        <!-- Left: Brand + Account Count + Inline Search -->
        <div class="flex items-center gap-3 min-w-0">
          <div class="flex items-center gap-2 shrink-0">
            <Icon name="grid" :size="15" class="text-[var(--ddt-accent)]" />
            <span class="text-[13px] font-semibold tracking-tight text-[var(--ddt-text-primary)]">{{ edition.appName }}</span>
            <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] font-mono text-[11px]">
              {{ accounts.length }} 账号
            </span>
          </div>

          <div class="relative w-[190px] sm:w-[230px] md:w-[260px] min-w-[130px]">
            <Icon
              name="search"
              :size="13"
              class="absolute left-2.5 top-1/2 -translate-y-1/2 text-[var(--ddt-text-muted)] pointer-events-none"
            />
            <input
              v-model="searchQuery"
              type="text"
              placeholder="搜索备注 / 角色名 / 账号..."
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

          <div
            v-if="channels.length > 1"
            class="flex items-center bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] p-0.5 rounded-[var(--ddt-radius-sm)] shrink-0"
            title="按游戏渠道筛选分组"
          >
            <button
              type="button"
              class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
              :class="
                channelFilter === 'all'
                  ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs'
                  : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
              "
              @click="channelFilter = 'all'"
            >
              全部
            </button>
            <button
              v-for="ch in channels"
              :key="ch.id"
              type="button"
              class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
              :class="
                channelFilter === ch.id
                  ? channelFilterActiveClass(ch.id)
                  : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
              "
              @click="channelFilter = ch.id"
            >
              {{ ch.short_name }}
            </button>
          </div>
        </div>

        <!-- Right: Primary Account Actions + Utility Controls -->
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            data-ddt-guard="keep"
            class="h-[28px] px-3 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium rounded-[var(--ddt-radius-sm)] flex items-center gap-1.5 cursor-pointer transition"
            @click="openCreateAccount()"
          >
            <Icon name="plus" :size="13" />
            <span>添加账号</span>
          </button>

          <button
            type="button"
            class="h-[28px] px-2.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] flex items-center gap-1 cursor-pointer transition"
            title="多行粘贴批量导入账号"
            @click="openBatchImport()"
          >
            <Icon name="import" :size="13" class="text-[var(--ddt-text-secondary)]" />
            <span>批量导入</span>
          </button>

          <button
            type="button"
            class="h-[28px] px-2.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] flex items-center gap-1 cursor-pointer transition"
            title="新建自定义分组"
            @click="openCreateGroup()"
          >
            <Icon name="folder-plus" :size="13" class="text-[var(--ddt-text-secondary)]" />
            <span>新建分组</span>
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
            :value="prefs?.flash_quality || 'best'"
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
            @click="openSettings()"
          >
            <Icon name="settings" :size="14" />
            <component :is="edition.SettingsBadge" v-if="edition.SettingsBadge" :state="state" />
          </button>
        </div>
      </div>

      <!-- Alert Banners (Missing OCX / Optional Extension Banners) -->
      <div
        v-if="state && !state.runtime.ocx_ready"
        class="relative z-10 px-4 py-2 bg-[var(--ddt-warn-bg)] border-b border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] flex items-center justify-between gap-2 shrink-0"
      >
        <div class="flex items-center gap-2 min-w-0">
          <Icon name="alert" :size="14" class="text-[var(--ddt-warn-text)]" />
          <span class="truncate">{{ edition.missingOcxText }}</span>
        </div>
        <button
          type="button"
          class="px-2.5 py-1 bg-amber-600 hover:bg-amber-700 text-white rounded-[var(--ddt-radius-sm)] shrink-0 cursor-pointer"
          @click="openSettings('runtime')"
        >
          配置运行时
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

      <!-- Main Tiled Grid Workspace -->
      <div
        ref="explorerRef"
        data-ddt-part="workbench"
        data-ddt-guard="scroll"
        tabindex="0"
        class="relative z-10 flex-1 min-h-0 overflow-y-auto thin-scroll px-5 py-4 bg-[var(--ddt-bg-workbench)] focus:outline-none"
        @keydown="onExplorerKeydown"
        @scroll="closeContextMenu"
      >
        <div class="max-w-[1440px] mx-auto space-y-5">
          <!-- Case A: User deleted ALL groups -->
          <div
            v-if="state && groups.length === 0"
            data-ddt-part="account-card"
            class="mt-8 mx-auto max-w-[460px] p-6 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-md)] text-center space-y-3"
          >
            <div class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">尚未创建分组或录入账号</div>
            <div class="text-[12px] text-[var(--ddt-text-secondary)] leading-relaxed">
              可直接添加账号或批量导入，系统将根据所选经典服自动建立分组。
            </div>
            <div class="flex items-center justify-center gap-2 pt-1">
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
                <span>批量导入</span>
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

          <!-- Case B: Search or Channel Filter returned 0 matches -->
          <div
            v-else-if="visibleGroups.length === 0"
            data-ddt-part="account-card"
            class="mt-8 mx-auto max-w-[440px] p-5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-md)] text-center space-y-2.5"
          >
            <div class="text-[var(--ddt-text-secondary)]">
              {{
                searchQuery.trim()
                  ? `未找到匹配「${searchQuery.trim()}」的账号`
                  : `尚未创建「${channelMeta(channelFilter).name}」账号分组`
              }}
            </div>
            <div class="flex items-center justify-center gap-2">
              <button
                v-if="!searchQuery.trim() && channelFilter !== 'all'"
                type="button"
                class="px-3 py-1 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] text-[12px] cursor-pointer"
                @click="openCreateAccount('', '', channelFilter)"
              >
                添加{{ channelMeta(channelFilter).short_name }}账号
              </button>
              <button
                type="button"
                class="px-2.5 py-1 text-[var(--ddt-accent)] hover:underline cursor-pointer"
                @click="searchQuery = ''; channelFilter = 'all'"
              >
                {{ searchQuery.trim() ? '清空筛选条件' : '查看全部渠道' }}
              </button>
            </div>
          </div>

          <!-- Case C: Server Group Sections & Account Card Grids -->
          <section
            v-for="g in visibleGroups"
            :key="g.id"
            :data-drag-group-el="g.id"
            data-ddt-part="group-section"
            class="relative space-y-2 transition-opacity"
            :class="drag.dragKind.value === 'group' && drag.dragGroupId.value === g.id ? 'opacity-50' : ''"
          >
            <div
              v-if="drag.groupDropTarget.value?.groupId === g.id"
              class="absolute inset-x-0 h-[2px] bg-[var(--ddt-accent)] rounded-full pointer-events-none z-20"
              :class="drag.groupDropTarget.value.position === 'before' ? '-top-[5px]' : '-bottom-[5px]'"
            >
              <span class="absolute -left-1 -top-[3px] w-2 h-2 rounded-full bg-[var(--ddt-accent)]" />
            </div>
            <!-- Group Section Header -->
            <div
              data-ddt-part="group-header"
              class="group flex items-center justify-between gap-2 pb-1 border-b border-[var(--ddt-border)]"
              @pointerdown="drag.onGroupPointerDown($event, g.id, g.name)"
            >
              <div
                class="flex items-center gap-1.5 min-w-0 py-0.5"
                :class="!searchQuery.trim() && channelFilter === 'all' && groups.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer'"
                :title="!searchQuery.trim() && channelFilter === 'all' && groups.length > 1 ? '点击折叠/展开 · 拖拽可调整分组顺序' : '点击折叠/展开'"
                @click="onToggleGroupCollapse(g)"
              >
                <Icon
                  v-if="!searchQuery.trim() && channelFilter === 'all' && groups.length > 1"
                  name="grip"
                  :size="12"
                  class="text-[var(--ddt-text-muted)] opacity-60 group-hover:opacity-100 shrink-0"
                />
                <Icon
                  :name="g.collapsed && !searchQuery ? 'chev-right' : 'chev-down'"
                  :size="14"
                  class="text-[var(--ddt-text-secondary)]"
                />
                <span class="text-[13px] font-semibold text-[var(--ddt-text-primary)] truncate">{{ g.name }}</span>
                <span
                  v-if="groupChannel(g) !== '7road_classic'"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0"
                  :class="channelBadgeClass(groupChannel(g), { border: true })"
                >
                  {{ groupLaunchpadTagText(g) }}
                </span>
                <span
                  v-else-if="g.name !== groupFullLabel(g)"
                  class="px-1.5 py-0.5 bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)] rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0"
                >
                  {{ groupBadgeText(g) }}
                </span>
                <span class="text-[11px] font-mono text-[var(--ddt-text-muted)] shrink-0">
                  {{ accountsInGroup(g.id).length }}
                </span>
              </div>

              <div class="flex items-center gap-1 shrink-0" @click.stop>
                <button
                  v-if="accountsInGroup(g.id).length > 0"
                  type="button"
                  class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-1 cursor-pointer transition"
                  title="一键启动本组全部账号"
                  @click="onLaunchGroup(g.id)"
                >
                  <Icon name="play" :size="10" class="text-[var(--ddt-accent)]" />
                  <span>全组登录</span>
                </button>
                <button
                  type="button"
                  class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-1 cursor-pointer transition"
                  title="添加账号到此分组"
                  @click="openCreateAccount(g.id, g.server_key, groupChannel(g))"
                >
                  <Icon name="plus" :size="12" />
                  <span>添加</span>
                </button>
                <button
                  type="button"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-1 cursor-pointer transition"
                  title="批量导入账号到此分组"
                  @click="openBatchImport(g.id, g.server_key, groupChannel(g))"
                >
                  <Icon name="import" :size="12" />
                  <span>导入</span>
                </button>
                <button
                  type="button"
                  class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
                  title="重命名或修改分组渠道/区服"
                  @click="openEditGroup(g)"
                >
                  <Icon name="edit" :size="12" />
                </button>
                <button
                  type="button"
                  class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer transition"
                  :class="confirmDeleteKey === `group:${g.id}` ? 'text-[var(--ddt-danger-text)] font-medium bg-[var(--ddt-danger-bg)]' : 'text-[var(--ddt-text-muted)]'"
                  title="删除分组（组内账号也会一并移除）"
                  @click="requestDelete('group', g.id)"
                >
                  <span v-if="confirmDeleteKey === `group:${g.id}`" class="text-[11px]">确认删除</span>
                  <Icon v-else name="trash" :size="12" />
                </button>
              </div>
            </div>

            <!-- Group Card Grid -->
            <div
              v-if="!g.collapsed || searchQuery"
              class="grid grid-cols-[repeat(auto-fill,minmax(232px,1fr))] gap-2.5"
            >
              <!-- Account Cards -->
              <div
                v-for="a in accountsInGroup(g.id)"
                :key="a.id"
                :data-acc-id="a.id"
                :data-drag-acc-group="g.id"
                data-ddt-part="account-card"
                :data-ddt-state="selectedAccountId === a.id ? 'selected' : undefined"
                class="group/card relative min-h-[84px] px-3 py-2.5 border rounded-[var(--ddt-radius-md)] flex flex-col justify-between gap-1.5 cursor-pointer transition"
                :class="
                  drag.dragKind.value === 'account' && drag.dragAccountId.value === a.id
                    ? 'border-dashed border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] opacity-65'
                    : selectedAccountId === a.id
                      ? 'bg-[var(--ddt-bg-active-soft)] border-[var(--ddt-accent)] shadow-[var(--ddt-shadow-card)]'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] hover:border-[var(--ddt-accent-border)] hover:shadow-[var(--ddt-shadow-card)]'
                "
                title="单击选中 · 双击或按回车登录 · 拖拽调整组内顺序（右键更多操作）"
                @pointerdown="drag.onAccountPointerDown($event, g.id, a.id, accountCardTitle(a))"
                @click="selectAccount(a.id)"
                @dblclick="onLaunchAccount(a.id, true)"
                @contextmenu.prevent="openAccountContextMenu($event, a)"
              >
                <!-- Top Row: Title + Zone Badge -->
                <div class="flex items-start justify-between gap-2 min-w-0">
                  <div class="min-w-0 flex-1">
                    <div class="text-[13px] font-semibold text-[var(--ddt-text-primary)] truncate">
                      {{ accountCardTitle(a) }}
                    </div>
                    <div class="text-[11px] font-mono text-[var(--ddt-text-muted)] truncate mt-0.5">
                      {{ accountCardSub(a) }}
                    </div>
                  </div>
                  <span
                    class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium shrink-0"
                    :class="channelBadgeClass(groupChannel(g), { border: true })"
                  >
                    {{ groupBadgeText(g) }}
                  </span>
                </div>

                <!-- Bottom Row: Character/Login Metadata + Quick Actions -->
                <div class="flex items-center justify-between gap-1.5 pt-1 border-t border-[var(--ddt-border-subtle)]">
                  <div class="flex items-center gap-1.5 text-[11px] text-[var(--ddt-text-muted)] min-w-0 truncate">
                    <span v-if="a.role_grade" class="px-1 bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] rounded-[var(--ddt-radius-sm)] font-mono">
                      Lv.{{ a.role_grade }}
                    </span>
                    <span v-if="a.role_fight_power" class="truncate">
                      战力 {{ formatFightPower(a.role_fight_power) }}
                    </span>
                    <span v-else-if="formatLastLogin(a.last_login_at)" class="truncate">
                      {{ formatLastLogin(a.last_login_at) }}
                    </span>
                    <span v-else-if="!a.role_grade" class="text-[var(--ddt-text-muted)] truncate">
                      {{ accountCardDefaultHint(a) }}
                    </span>
                  </div>

                  <div class="flex items-center gap-0.5 shrink-0" @click.stop @dblclick.stop>
                    <button
                      type="button"
                      class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer transition"
                      :class="selectedAccountId === a.id ? 'opacity-90' : 'opacity-0 group-hover/card:opacity-100'"
                      title="编辑账号"
                      @click="openEditAccount(a)"
                    >
                      <Icon name="edit" :size="12" />
                    </button>
                    <button
                      type="button"
                      class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer transition"
                      :class="
                        confirmDeleteKey === `account:${a.id}`
                          ? 'text-[var(--ddt-danger-text)] font-medium opacity-100 bg-[var(--ddt-danger-bg)]'
                          : selectedAccountId === a.id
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
                      type="button"
                      data-ddt-guard="keep-inline"
                      class="ml-0.5 px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border border-[var(--ddt-accent-border)] hover:bg-[var(--ddt-accent)] hover:text-[var(--ddt-text-on-accent)] hover:border-[var(--ddt-accent)] flex items-center gap-1 cursor-pointer transition"
                      title="一键登录此账号"
                      @click="onLaunchAccount(a.id, true)"
                    >
                      <Icon name="play" :size="10" />
                      <span>登录</span>
                    </button>
                  </div>
                </div>
              </div>

              <!-- Empty Group Actionable Placeholder Card -->
              <button
                v-if="accountsInGroup(g.id).length === 0 && !searchQuery"
                type="button"
                class="min-h-[84px] px-3 py-2.5 rounded-[var(--ddt-radius-md)] border border-dashed border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] hover:border-[var(--ddt-accent)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] flex items-center justify-center gap-1.5 cursor-pointer transition"
                @click="openCreateAccount(g.id, g.server_key, groupChannel(g))"
              >
                <Icon name="plus" :size="14" />
                <span class="font-medium">添加到 {{ g.name }}</span>
              </button>
            </div>
          </section>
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
        class="relative z-10 w-full h-full flex flex-col items-center justify-between py-2 px-1"
      >
        <div
          data-ddt-guard="scroll"
          class="flex flex-col items-center gap-1.5 w-full flex-1 min-h-0 overflow-y-auto thin-scroll"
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
            :data-ddt-part="isTurnAlert(s) ? 'turn-alert' : 'rail-session'"
            :data-ddt-state="isTurnAlert(s) ? 'turn-alert' : s.active ? 'active' : s.stage === 'error' ? 'error' : undefined"
            :title="`${accountLabel(s.remark, s.username)} · ${s.server_name} (Ctrl+${idx + 1} · 中键退出)${s.stage === 'browser_login' ? ` · ${browserStageLabel(s.channel)}` : ''}${s.speed_enabled && s.effective_speed !== 1 ? ` · 变速 ${formatSpeedChip(s.effective_speed)}` : ''}${isTurnAlert(s) ? ` · 轮到出手 (${sessionTurnRemaining(s)}s)` : ''}`"
            class="relative w-[40px] h-[38px] rounded-[var(--ddt-radius-sm)] flex flex-col items-center justify-center transition shrink-0 cursor-pointer"
            :class="[
              isTurnAlert(s)
                ? 'border-[1.5px] text-[var(--ddt-turn-text)] font-semibold turn-alert'
                : s.active
                  ? 'bg-[var(--ddt-bg-card)] border-[1.5px] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold shadow-sm'
                  : 'bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] text-[var(--ddt-text-primary)]',
            ]"
            @click="onActivateSession(s.id)"
            @mousedown="onSessionMiddleDown"
            @auxclick="onSessionAuxClick($event, s.id)"
            @contextmenu.prevent="openSessionContextMenu($event, s)"
          >
            <span v-if="s.active" class="absolute -left-[6px] inset-y-1.5 w-[3px] bg-[var(--ddt-accent)]" />
            <template v-if="buildFourCharStamp(s.remark, s.username).mode === 'short'">
              <span class="text-[12px] leading-none tracking-tight">{{
                buildFourCharStamp(s.remark, s.username).top
              }}</span>
            </template>
            <template v-else>
              <span class="text-[12px] leading-[13px] tracking-[0.5px] block">{{
                buildFourCharStamp(s.remark, s.username).top
              }}</span>
              <span class="text-[12px] leading-[13px] tracking-[0.5px] block">{{
                buildFourCharStamp(s.remark, s.username).bottom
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
        >
          <component
            :is="edition.RailExtra"
            v-if="edition.RailExtra"
            :state="state"
            @notify="notify"
            @open-ext-drawer="openExtDrawer"
            @open-settings="openSettings"
          />

          <SpeedControl :state="state" :collapsed="true" @notify="notify" />

          <button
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
      <!-- Missing OCX compact alert banner -->
      <div
        v-if="state && !state.runtime.ocx_ready"
        class="relative z-10 px-2 py-1.5 bg-[var(--ddt-warn-bg)] border-b border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] flex items-center justify-between gap-1 shrink-0"
      >
        <div class="flex items-center gap-1 min-w-0">
          <Icon name="alert" :size="13" class="text-[var(--ddt-warn-text)]" />
          <span class="truncate">Flash 未就绪</span>
        </div>
        <button
          class="px-1.5 py-0.5 bg-amber-600 hover:bg-amber-700 text-white rounded-[var(--ddt-radius-sm)] shrink-0 cursor-pointer"
          @click="openSettings('runtime')"
        >
          导入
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
        :style="bothPanesOpen ? { height: `${localPaneHeight}px` } : { flex: '1 1 0%', minHeight: 0 }"
        class="relative z-10 overflow-y-auto thin-scroll py-0.5 border-b border-[var(--ddt-border)]"
      >
        <div v-if="displayedSessions.length === 0" class="px-3 py-3 text-[var(--ddt-text-muted)]">暂无运行中账号</div>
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
              displayedSessions.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
            ]"
            :title="`${accountLabel(s.remark, s.username)} · ${s.server_name} (Ctrl+${idx + 1} · ${displayedSessions.length > 1 ? '拖拽调整顺序 · ' : ''}中键直接退出)${s.stage === 'browser_login' ? ` · ${browserStageLabel(s.channel)}` : ''}${isTurnAlert(s) ? ` · 轮到出手 (${sessionTurnRemaining(s)}s)` : ''}`"
            @pointerdown="drag.onSessionPointerDown($event, s.id, accountLabel(s.remark, s.username))"
            @click="onActivateSession(s.id)"
            @mousedown="onSessionMiddleDown"
            @auxclick="onSessionAuxClick($event, s.id)"
            @contextmenu.prevent="openSessionContextMenu($event, s)"
          >
            <span v-if="s.active" class="absolute left-0 inset-y-0 w-[3px] bg-[var(--ddt-accent)]" />
            <div class="flex items-center gap-1.5 min-w-0 flex-1">
              <Icon
                v-if="displayedSessions.length > 1"
                name="grip"
                :size="10"
                class="text-[var(--ddt-text-muted)] opacity-0 group-hover:opacity-100 shrink-0 -ml-1.5"
              />
              <span class="w-1.5 h-1.5 rounded-full shrink-0" :class="stageDotClass(s)" />
              <span class="truncate" :class="s.active ? 'font-medium' : ''">{{
                accountLabel(s.remark, s.username)
              }}</span>
              <span
                v-if="showSubDetail && s.remark"
                class="font-mono text-[var(--ddt-text-muted)] truncate opacity-75"
              >{{ s.username }}</span>
            </div>

            <div class="flex items-center gap-0.5 shrink-0" @mousedown.stop @auxclick.stop>
              <span
                v-if="s.speed_enabled && s.effective_speed && s.effective_speed !== 1"
                class="px-1 rounded-[var(--ddt-radius-sm)] font-mono text-[10px] leading-[15px]"
                :class="
                  s.effective_speed < 1
                    ? 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)]'
                    : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)]'
                "
              >{{ formatSpeedChip(s.effective_speed) }}</span>
              <span
                v-if="isTurnAlert(s)"
                data-ddt-part="turn-alert"
                class="px-1 text-white font-mono rounded-[2px]"
                :class="sessionTurnRemaining(s) <= 3 ? 'bg-red-600' : 'bg-orange-600'"
              >{{ sessionTurnRemaining(s) }}s</span>
              <span
                v-else-if="s.stage === 'browser_login'"
                class="px-1 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium"
                :class="normalizeChannel(s.channel) === '4399_classic' ? 'bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)]' : 'bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)]'"
              >{{ browserStageLabel(s.channel) }}</span>
              <span
                v-else
                class="px-1 rounded-[var(--ddt-radius-sm)]"
                :class="channelBadgeClass(s.channel, { sidebar: true })"
              >{{ s.server_short }}</span>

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
            class="pl-6 pr-2 py-0.5 text-[11px] text-[var(--ddt-danger-text)] bg-[var(--ddt-danger-bg)] border-b border-[var(--ddt-danger-border)] truncate"
            :title="s.error"
          >
            {{ s.error }}
          </div>
        </div>
      </div>

      <!-- Horizontal Drag Sash when both sections are open -->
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
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
            :class="showSearch ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-secondary)]'"
            title="搜索"
            @click="showSearch = !showSearch"
          >
            <Icon name="search" :size="13" />
          </button>
          <button
            data-ddt-guard="keep"
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="添加账号"
            @click="openCreateAccount()"
          >
            <Icon name="plus" :size="13" />
          </button>
          <button
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="批量导入账号"
            @click="openBatchImport()"
          >
            <Icon name="import" :size="13" />
          </button>
          <button
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="新建分组"
            @click="openCreateGroup()"
          >
            <Icon name="folder-plus" :size="13" />
          </button>
          <button
            class="p-1 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="折叠 / 展开全部分组"
            @click="onCollapseAllGroups"
          >
            <Icon name="collapse-all" :size="13" />
          </button>
        </div>
      </div>

      <div v-if="secExplorerOpen && showSearch" class="relative z-10 p-1.5 border-b border-[var(--ddt-border)] shrink-0">
        <input
          v-model="searchQuery"
          type="text"
          placeholder="搜索备注 / 账号"
          class="w-full px-2 py-1 border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
        />
      </div>

      <div
        v-if="secExplorerOpen && hasMultipleGroupChannels"
        class="relative z-10 px-1.5 py-1 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-panel)] flex items-center gap-1 shrink-0"
      >
        <button
          type="button"
          class="flex-1 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
          :class="channelFilter === 'all' ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-medium shadow-xs' : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'"
          @click="channelFilter = 'all'"
        >
          全部
        </button>
        <button
          v-for="ch in channels"
          :key="ch.id"
          type="button"
          class="flex-1 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
          :class="
            channelFilter === ch.id
              ? channelFilterActiveClass(ch.id)
              : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
          "
          @click="channelFilter = ch.id"
        >
          {{ ch.short_name }}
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
        @scroll="closeContextMenu"
      >
        <div v-if="visibleGroups.length === 0" class="px-3 py-4 text-[var(--ddt-text-muted)] flex items-center justify-between gap-2">
          <span>{{ searchQuery.trim() ? '无匹配账号' : channelFilter !== 'all' ? `暂无${channelMeta(channelFilter).short_name}分组` : '暂无分组' }}</span>
          <button
            v-if="!searchQuery.trim()"
            class="text-[var(--ddt-accent)] hover:underline cursor-pointer shrink-0"
            @click="openCreateAccount('', '', channelFilter !== 'all' ? channelFilter : '')"
          >
            添加账号
          </button>
        </div>

        <div
          v-for="g in visibleGroups"
          :key="g.id"
          :data-drag-group-el="g.id"
          class="relative transition-opacity"
          :class="drag.dragKind.value === 'group' && drag.dragGroupId.value === g.id ? 'opacity-50' : ''"
        >
          <div
            v-if="drag.groupDropTarget.value?.groupId === g.id"
            class="absolute inset-x-1 h-[2px] bg-[var(--ddt-accent)] rounded-full pointer-events-none z-20"
            :class="drag.groupDropTarget.value.position === 'before' ? 'top-0' : 'bottom-0'"
          />
          <!-- Group Directory Header (Batch Launch remains Single-Click) -->
          <div
            data-ddt-part="group-header"
            class="group h-[26px] px-1.5 flex items-center justify-between gap-1 hover:bg-[var(--ddt-bg-card-hover)]"
            :class="!searchQuery.trim() && channelFilter === 'all' && groups.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer'"
            :title="!searchQuery.trim() && channelFilter === 'all' && groups.length > 1 ? '点击折叠/展开 · 拖拽调整分组顺序' : ''"
            @pointerdown="drag.onGroupPointerDown($event, g.id, g.name)"
            @click="onToggleGroupCollapse(g)"
          >
            <div class="flex items-center gap-1 min-w-0 flex-1">
              <Icon
                v-if="!searchQuery.trim() && channelFilter === 'all' && groups.length > 1"
                name="grip"
                :size="11"
                class="text-[var(--ddt-text-muted)] opacity-0 group-hover:opacity-100 shrink-0 -ml-0.5"
              />
              <Icon :name="g.collapsed && !searchQuery ? 'chev-right' : 'chev-down'" :size="13" class="text-[var(--ddt-text-secondary)]" />
              <span class="font-medium truncate">{{ g.name }}</span>
              <span
                class="px-1 rounded-[var(--ddt-radius-sm)] shrink-0"
                :class="channelBadgeClass(groupChannel(g), { sidebar: true })"
              >{{ groupSidebarBadgeText(g) }}</span>
            </div>

            <div class="flex items-center gap-0.5 opacity-0 group-hover:opacity-100 shrink-0" @click.stop>
              <button
                class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] cursor-pointer"
                title="批量登录本组"
                @click="onLaunchGroup(g.id)"
              >
                <Icon name="play" :size="11" />
              </button>
              <button
                class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] cursor-pointer"
                title="添加账号"
                @click="openCreateAccount(g.id, g.server_key, groupChannel(g))"
              >
                <Icon name="plus" :size="13" />
              </button>
              <button
                class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] cursor-pointer"
                title="编辑分组"
                @click="openEditGroup(g)"
              >
                <Icon name="edit" :size="12" />
              </button>
              <button
                class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer"
                :class="confirmDeleteKey === `group:${g.id}` ? 'text-[var(--ddt-danger-text)] font-medium opacity-100' : 'text-[var(--ddt-text-secondary)]'"
                title="删除分组"
                @click="requestDelete('group', g.id)"
              >
                <span v-if="confirmDeleteKey === `group:${g.id}`">确认</span>
                <Icon v-else name="trash" :size="12" />
              </button>
            </div>
          </div>

          <!-- Accounts Tree Items with Single-Click Select & Double-Click / ▶ Launch -->
          <div
            v-if="!g.collapsed || searchQuery"
            class="ml-[12px] border-l border-[var(--ddt-border)]"
          >
            <div
              v-for="a in accountsInGroup(g.id)"
              :key="a.id"
              :data-acc-id="a.id"
              :data-drag-acc-group="g.id"
              data-ddt-part="account-row"
              :data-ddt-state="selectedAccountId === a.id ? 'selected' : sessionByAccount[a.id]?.active ? 'active' : undefined"
              class="group relative h-[26px] pl-2.5 pr-1.5 flex items-center justify-between gap-1 cursor-pointer"
              :class="
                drag.dragKind.value === 'account' && drag.dragAccountId.value === a.id
                  ? 'bg-[var(--ddt-accent-soft)] border border-dashed border-[var(--ddt-accent)] opacity-65'
                  : selectedAccountId === a.id
                    ? 'bg-[var(--ddt-bg-active)] text-[var(--ddt-text-on-active)]'
                    : sessionByAccount[a.id]?.active
                      ? 'bg-[var(--ddt-bg-active-soft)] text-[var(--ddt-text-on-active)]'
                      : 'hover:bg-[var(--ddt-bg-card-hover)]'
              "
              title="单击选中 · 双击或按回车登录 · 拖拽调整组内顺序（右键更多操作）"
              @pointerdown="drag.onAccountPointerDown($event, g.id, a.id, accountLabel(a.remark, a.username))"
              @click="selectAccount(a.id)"
              @dblclick="onLaunchAccount(a.id, true)"
              @contextmenu.prevent="openAccountContextMenu($event, a)"
            >
              <span
                v-if="selectedAccountId === a.id"
                class="absolute left-0 inset-y-0.5 w-[2px] bg-[var(--ddt-accent)]"
              />

              <div class="flex items-center gap-1.5 min-w-0 flex-1">
                <span class="truncate" :class="selectedAccountId === a.id ? 'font-medium' : ''">{{
                  accountLabel(a.remark, a.username)
                }}</span>
                <span
                  v-if="showSubDetail && a.remark"
                  class="font-mono text-[var(--ddt-text-muted)] truncate opacity-80"
                >{{ a.username }}</span>
              </div>

              <!-- Isolated Action Cluster: stop click & dblclick so Edit/Delete never trigger login -->
              <div class="flex items-center gap-0.5 shrink-0" @click.stop @dblclick.stop>
                <button
                  v-if="sessionByAccount[a.id] && sessionByAccount[a.id].stage !== 'error'"
                  type="button"
                  class="w-4 h-4 flex items-center justify-center rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
                  :title="
                    sessionByAccount[a.id].stage === 'browser_login'
                      ? `${browserStageLabel(sessionByAccount[a.id].channel)}（左键切换至此号 · 中键退出此号）`
                      : '已在线（左键切换至此号 · 中键退出此号）'
                  "
                  @click="onActivateSession(sessionByAccount[a.id].id)"
                  @mousedown="onSessionMiddleDown"
                  @auxclick="onSessionAuxClick($event, sessionByAccount[a.id].id)"
                >
                  <span
                    class="w-1.5 h-1.5 rounded-full"
                    :class="stageDotClass(sessionByAccount[a.id])"
                  />
                </button>
                <button
                  v-else
                  type="button"
                  class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)] transition cursor-pointer"
                  :class="selectedAccountId === a.id ? 'opacity-100' : 'opacity-70 group-hover:opacity-100'"
                  title="单击一键登录"
                  @click="onLaunchAccount(a.id, true)"
                >
                  <Icon name="play" :size="11" />
                </button>

                <button
                  type="button"
                  class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
                  :class="selectedAccountId === a.id ? 'opacity-90' : 'opacity-0 group-hover:opacity-100'"
                  title="编辑账号"
                  @click="openEditAccount(a)"
                >
                  <Icon name="edit" :size="12" />
                </button>
                <button
                  type="button"
                  class="px-0.5 py-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] cursor-pointer"
                  :class="
                    confirmDeleteKey === `account:${a.id}`
                      ? 'text-[var(--ddt-danger-text)] font-medium opacity-100'
                      : selectedAccountId === a.id
                        ? 'opacity-90 text-[var(--ddt-text-secondary)]'
                        : 'opacity-0 group-hover:opacity-100 text-[var(--ddt-text-secondary)]'
                  "
                  title="删除账号"
                  @click="requestDelete('account', a.id)"
                >
                  <span v-if="confirmDeleteKey === `account:${a.id}`">确认</span>
                  <Icon v-else name="trash" :size="12" />
                </button>
              </div>
            </div>
          </div>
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

      <!-- Docked Flash Timeline Speed Controller (0.01x ~ 256.0x with magnetic presets & Alt+S) -->
      <SpeedControl :state="state" :collapsed="false" class="relative z-10" @notify="notify" />

      <!-- Slim Bottom Control Strip (High-Frequency Only: Quality, Window Preset, ⚙ Settings) -->
      <div
        data-ddt-part="sidebar-footer"
        class="relative z-10 p-1.5 border-t border-[var(--ddt-border)] bg-[var(--ddt-bg-toolbar)] shrink-0"
      >
        <div class="flex items-center gap-1">
          <select
            :value="prefs?.flash_quality || 'best'"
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

          <button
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
            type="button"
            data-ddt-guard="keep"
            class="p-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
            title="打开设置窗口"
            @click="openSettings()"
          >
            <Icon name="settings" :size="13" />
          </button>
        </div>
      </div>
    </template>

    <!-- ==================== RIGHT-CLICK RUNNING SESSION CONTEXT MENU ==================== -->
    <div
      v-if="sessCtxMenu.visible && sessCtxMenu.session"
      data-ddt-part="context-menu"
      class="fixed z-50 w-[152px] py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[12px]"
      :style="{ left: `${sessCtxMenu.x}px`, top: `${sessCtxMenu.y}px` }"
      @click.stop
    >
      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="onToggleMute(sessCtxMenu.session); closeContextMenu()"
      >
        <Icon :name="sessCtxMenu.session.muted ? 'vol-on' : 'vol-off'" :size="12" class="text-[var(--ddt-text-secondary)]" />
        <span>{{ sessCtxMenu.session.muted ? '取消静音' : '静音此号' }}</span>
      </button>

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="onReloadSession(sessCtxMenu.session.id); closeContextMenu()"
      >
        <Icon name="refresh" :size="12" class="text-[var(--ddt-text-secondary)]" />
        <span>{{ browserReloadLabel(sessCtxMenu.session.channel, sessCtxMenu.session.stage) }}</span>
      </button>

      <button
        v-if="isBrowserChannel(sessCtxMenu.session.channel) || sessCtxMenu.session.stage === 'browser_login'"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="onClearSessionLogin(sessCtxMenu.session.id)"
      >
        <Icon name="trash" :size="12" class="text-amber-500" />
        <span>清除登录态重登</span>
      </button>

      <button
        v-else
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="onRestartSession(sessCtxMenu.session.id)"
      >
        <Icon name="play" :size="11" class="text-[var(--ddt-accent)]" />
        <span>完全重启进程</span>
      </button>

      <button
        v-if="state?.session_order_customized && displayedSessions.length > 1"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="onResetSessionOrder"
      >
        <Icon name="refresh" :size="12" class="text-[var(--ddt-accent)]" />
        <span>恢复账号列表排序</span>
      </button>

      <div class="my-1 border-t border-[var(--ddt-border)]" />

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] flex items-center justify-between gap-2 cursor-pointer"
        @click="onCloseSession(sessCtxMenu.session.id)"
      >
        <span class="flex items-center gap-2">
          <Icon name="close" :size="12" />
          <span>退出账号</span>
        </span>
        <span class="text-[10px] opacity-75">中键</span>
      </button>
    </div>

    <!-- ==================== RIGHT-CLICK ACCOUNT CONTEXT MENU ==================== -->
    <div
      v-if="ctxMenu.visible && ctxMenu.account"
      data-ddt-part="context-menu"
      class="fixed z-50 w-[158px] py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[12px]"
      :style="{ left: `${ctxMenu.x}px`, top: `${ctxMenu.y}px` }"
      @click.stop
    >
      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-active-soft)] hover:text-[var(--ddt-text-on-active)] flex items-center gap-2 cursor-pointer"
        @click="onLaunchAccount(ctxMenu.account.id, true)"
      >
        <Icon name="play" :size="11" class="text-[var(--ddt-accent)]" />
        <span>{{ sessionByAccount[ctxMenu.account.id] ? '切换到此账号' : '登录账号' }}</span>
      </button>

      <button
        v-if="!isBrowserChannel(accountChannel(ctxMenu.account))"
        type="button"
        :disabled="Boolean(sessionByAccount[ctxMenu.account.id] && sessionByAccount[ctxMenu.account.id].stage !== 'error')"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-active-soft)] hover:text-[var(--ddt-text-on-active)] disabled:opacity-45 disabled:pointer-events-none flex items-center gap-2 cursor-pointer"
        @click="onLaunchAccount(ctxMenu.account.id, false)"
      >
        <Icon name="sidebar" :size="12" class="text-[var(--ddt-text-secondary)]" />
        <span>后台静默登录</span>
      </button>

      <button
        v-else
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="onClearAccountProfile(ctxMenu.account.id)"
      >
        <Icon name="refresh" :size="12" class="text-amber-500" />
        <span>清除登录态缓存</span>
      </button>

      <div class="my-1 border-t border-[var(--ddt-border)]" />

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-bg-card-hover)] flex items-center gap-2 cursor-pointer"
        @click="openEditAccount(ctxMenu.account)"
      >
        <Icon name="edit" :size="12" class="text-[var(--ddt-text-secondary)]" />
        <span>编辑账号</span>
      </button>

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] flex items-center gap-2 cursor-pointer"
        @click="onCtxDeleteAccount"
      >
        <Icon name="trash" :size="12" />
        <span>{{ ctxMenu.confirmDelete ? '再次点击确认删除' : '删除账号' }}</span>
      </button>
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
      @mousedown.self="!submitting && (drawer = 'none')"
    >
      <div
        data-ddt-part="drawer-panel"
        :class="
          isLaunchpad
            ? [
                'w-full max-h-[86vh] bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] flex flex-col overflow-hidden',
                drawer === 'batch-import' || drawer === 'ext' ? 'max-w-[500px]' : 'max-w-[420px]',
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
                        ? '批量导入账号'
                        : edition.extraDrawerTitle
            }}
          </span>
          <button
            type="button"
            data-ddt-guard="keep"
            class="p-0.5 rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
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
                :required="drawer === 'account-create' && !accChannelMeta.password_optional"
                :disabled="accForm.clear_password"
                :placeholder="passwordInputPlaceholder(accChannelMeta)"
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

        <!-- Batch Import Form -->
        <form
          v-else-if="drawer === 'batch-import'"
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
      v-if="drag.isDragging.value && drag.ghostLabel.value"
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
