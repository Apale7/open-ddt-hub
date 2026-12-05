<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from './components/Icon.vue'
import SpeedControl from './components/SpeedControl.vue'
import PowerTable from './components/PowerTable.vue'
import { api } from './api'
import { edition } from './edition'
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
  es?.close()
})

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
  if (chId === 'qqgame_classic') return 'bg-white text-sky-700 font-medium shadow-xs'
  if (chId === '4399_classic') return 'bg-white text-orange-700 font-medium shadow-xs'
  return 'bg-white text-[#1f1f1f] font-medium shadow-xs'
}

function channelBadgeClass(ch?: string, opts?: { border?: boolean; sidebar?: boolean }): string {
  const id = normalizeChannel(ch)
  if (id === 'qqgame_classic') {
    return opts?.border ? 'bg-sky-50 text-sky-700 border border-sky-200/80' : 'bg-sky-50 text-sky-700'
  }
  if (id === '4399_classic') {
    return opts?.border ? 'bg-orange-50 text-orange-700 border border-orange-200/80' : 'bg-orange-50 text-orange-700'
  }
  return opts?.sidebar ? 'bg-[#e1e5eb] text-[#4b5563]' : 'bg-[#eef1f5] text-[#4b5563]'
}

function channelSelectBtnClass(chId: string, selected: boolean): string {
  if (!selected) return 'bg-white border-[#cccccc] text-[#444] hover:bg-[#f8f8f8]'
  if (chId === 'qqgame_classic') return 'bg-sky-50 border-sky-500 text-sky-800 font-medium'
  if (chId === '4399_classic') return 'bg-orange-50 border-orange-500 text-orange-800 font-medium'
  return 'bg-[#e8f3fc] border-[#0066b8] text-[#004488] font-medium'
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
  const modeLbl = prefs.value?.power_table_mode === 'float' ? '独立置顶浮窗' : '舞台底部通栏'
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
  <div class="w-full h-full flex flex-col bg-[#f3f3f3] text-[#1f1f1f] relative overflow-hidden select-none">
    <!-- ==================== FULL-WINDOW GRID LAUNCHPAD (0 RUNNING SESSIONS) ==================== -->
    <template v-if="isLaunchpad">
      <!-- Top Workbench Toolbar -->
      <div class="h-[44px] px-4 bg-[#ebebeb] border-b border-[#d4d4d4] flex items-center justify-between gap-3 shrink-0">
        <!-- Left: Brand + Account Count + Inline Search -->
        <div class="flex items-center gap-3 min-w-0">
          <div class="flex items-center gap-2 shrink-0">
            <Icon name="grid" :size="15" class="text-[#0066b8]" />
            <span class="text-[13px] font-semibold tracking-tight text-[#1f1f1f]">{{ edition.appName }}</span>
            <span class="px-1.5 py-0.5 rounded-[2px] bg-[#dde2e8] text-[#4b5563] font-mono text-[11px]">
              {{ accounts.length }} 账号
            </span>
          </div>

          <div class="relative w-[190px] sm:w-[230px] md:w-[260px] min-w-[130px]">
            <Icon
              name="search"
              :size="13"
              class="absolute left-2.5 top-1/2 -translate-y-1/2 text-[#777] pointer-events-none"
            />
            <input
              v-model="searchQuery"
              type="text"
              placeholder="搜索备注 / 角色名 / 账号..."
              class="w-full h-[28px] pl-7 pr-6 bg-white border border-[#c8c8c8] rounded-[2px] text-[12px] text-[#222] placeholder:text-[#8c8c8c] focus:outline-none focus:border-[#0066b8]"
            />
            <button
              v-if="searchQuery"
              type="button"
              class="absolute right-1.5 top-1/2 -translate-y-1/2 p-0.5 text-[#777] hover:text-[#222] cursor-pointer"
              title="清空搜索 (Esc)"
              @click="searchQuery = ''"
            >
              <Icon name="close" :size="12" />
            </button>
          </div>

          <div
            v-if="channels.length > 1"
            class="flex items-center bg-[#dfe3e8] p-0.5 rounded-[2px] shrink-0"
            title="按游戏渠道筛选分组"
          >
            <button
              type="button"
              class="h-[24px] px-2 rounded-[2px] text-[11px] cursor-pointer transition"
              :class="
                channelFilter === 'all'
                  ? 'bg-white text-[#1f1f1f] font-medium shadow-xs'
                  : 'text-[#555] hover:text-[#1f1f1f]'
              "
              @click="channelFilter = 'all'"
            >
              全部
            </button>
            <button
              v-for="ch in channels"
              :key="ch.id"
              type="button"
              class="h-[24px] px-2 rounded-[2px] text-[11px] cursor-pointer transition"
              :class="
                channelFilter === ch.id
                  ? channelFilterActiveClass(ch.id)
                  : 'text-[#555] hover:text-[#1f1f1f]'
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
            class="h-[28px] px-3 bg-[#0066b8] hover:bg-[#005499] text-white font-medium rounded-[2px] flex items-center gap-1.5 cursor-pointer transition"
            @click="openCreateAccount()"
          >
            <Icon name="plus" :size="13" />
            <span>添加账号</span>
          </button>

          <button
            type="button"
            class="h-[28px] px-2.5 bg-white hover:bg-[#f8f8f8] border border-[#c8c8c8] text-[#2b2b2b] rounded-[2px] flex items-center gap-1 cursor-pointer transition"
            title="多行粘贴批量导入账号"
            @click="openBatchImport()"
          >
            <Icon name="import" :size="13" class="text-[#555]" />
            <span>批量导入</span>
          </button>

          <button
            type="button"
            class="h-[28px] px-2.5 bg-white hover:bg-[#f8f8f8] border border-[#c8c8c8] text-[#2b2b2b] rounded-[2px] flex items-center gap-1 cursor-pointer transition"
            title="新建自定义分组"
            @click="openCreateGroup()"
          >
            <Icon name="folder-plus" :size="13" class="text-[#555]" />
            <span>新建分组</span>
          </button>

          <div class="h-4 border-l border-[#cccccc] mx-1" />

          <component
            :is="edition.LaunchpadHeaderExtra"
            v-if="edition.LaunchpadHeaderExtra"
            :state="state"
            @open-settings="openSettings"
            @open-ext-drawer="openExtDrawer"
          />

          <select
            :value="prefs?.flash_quality || 'best'"
            class="h-[28px] px-1.5 bg-white border border-[#c8c8c8] rounded-[2px] text-[#333] focus:outline-none cursor-pointer"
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
            class="h-[28px] px-1.5 bg-white border border-[#c8c8c8] rounded-[2px] text-[#333] focus:outline-none cursor-pointer"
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
            class="h-[28px] px-2 rounded-[2px] border flex items-center gap-1 cursor-pointer transition"
            :class="
              prefs?.power_table_enabled
                ? 'border-[#0066b8] bg-[#e6f2ff] text-[#004488] font-medium'
                : 'border-[#c8c8c8] bg-white hover:bg-[#f8f8f8] text-[#444]'
            "
            :title="powerTableTitle"
            @click="togglePowerTable"
          >
            <Icon name="table" :size="13" />
            <span>力度表</span>
          </button>

          <button
            type="button"
            class="w-[28px] h-[28px] rounded-[2px] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.global_mute
                ? 'border-red-300 bg-red-50 hover:bg-red-100 text-red-600'
                : 'border-[#c8c8c8] bg-white hover:bg-[#f8f8f8] text-[#555]'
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
            class="relative w-[28px] h-[28px] bg-white hover:bg-[#f8f8f8] border border-[#c8c8c8] rounded-[2px] text-[#333] flex items-center justify-center cursor-pointer transition"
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
        class="px-4 py-2 bg-amber-50 border-b border-amber-300 text-amber-900 flex items-center justify-between gap-2 shrink-0"
      >
        <div class="flex items-center gap-2 min-w-0">
          <Icon name="alert" :size="14" class="text-amber-600" />
          <span class="truncate">{{ edition.missingOcxText }}</span>
        </div>
        <button
          type="button"
          class="px-2.5 py-1 bg-amber-600 hover:bg-amber-700 text-white rounded-[2px] shrink-0 cursor-pointer"
          @click="openSettings('runtime')"
        >
          配置运行时
        </button>
      </div>

      <component
        :is="edition.LaunchpadAlerts"
        v-if="edition.LaunchpadAlerts"
        :state="state"
        @notify="notify"
        @open-ext-drawer="openExtDrawer"
        @open-settings="openSettings"
      />

      <!-- Main Tiled Grid Workspace -->
      <div
        ref="explorerRef"
        tabindex="0"
        class="flex-1 min-h-0 overflow-y-auto thin-scroll px-5 py-4 bg-[#f5f6f8] focus:outline-none"
        @keydown="onExplorerKeydown"
        @scroll="closeContextMenu"
      >
        <div class="max-w-[1440px] mx-auto space-y-5">
          <!-- Case A: User deleted ALL groups -->
          <div
            v-if="state && groups.length === 0"
            class="mt-8 mx-auto max-w-[460px] p-6 bg-white border border-[#dcdcdc] rounded-[3px] text-center space-y-3"
          >
            <div class="text-[14px] font-semibold text-[#222]">尚未创建分组或录入账号</div>
            <div class="text-[12px] text-[#666] leading-relaxed">
              可直接添加账号或批量导入，系统将根据所选经典服自动建立分组。
            </div>
            <div class="flex items-center justify-center gap-2 pt-1">
              <button
                type="button"
                class="px-3.5 py-1.5 bg-[#0066b8] hover:bg-[#005499] text-white font-medium rounded-[2px] flex items-center gap-1.5 cursor-pointer"
                @click="openCreateAccount()"
              >
                <Icon name="plus" :size="13" />
                <span>直接添加账号</span>
              </button>
              <button
                type="button"
                class="px-3 py-1.5 bg-white hover:bg-[#f8f8f8] border border-[#cccccc] text-[#333] rounded-[2px] flex items-center gap-1.5 cursor-pointer"
                @click="openBatchImport()"
              >
                <Icon name="import" :size="13" />
                <span>批量导入</span>
              </button>
              <button
                type="button"
                class="px-3 py-1.5 bg-white hover:bg-[#f8f8f8] border border-[#cccccc] text-[#333] rounded-[2px] cursor-pointer"
                @click="openCreateGroup()"
              >
                新建分组
              </button>
            </div>
          </div>

          <!-- Case B: Search or Channel Filter returned 0 matches -->
          <div
            v-else-if="visibleGroups.length === 0"
            class="mt-8 mx-auto max-w-[440px] p-5 bg-white border border-[#dcdcdc] rounded-[3px] text-center space-y-2.5"
          >
            <div class="text-[#555]">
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
                class="px-3 py-1 bg-[#0066b8] hover:bg-[#005499] text-white rounded-[2px] text-[12px] cursor-pointer"
                @click="openCreateAccount('', '', channelFilter)"
              >
                添加{{ channelMeta(channelFilter).short_name }}账号
              </button>
              <button
                type="button"
                class="px-2.5 py-1 text-[#0066b8] hover:underline cursor-pointer"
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
            class="relative space-y-2 transition-opacity"
            :class="drag.dragKind.value === 'group' && drag.dragGroupId.value === g.id ? 'opacity-50' : ''"
          >
            <div
              v-if="drag.groupDropTarget.value?.groupId === g.id"
              class="absolute inset-x-0 h-[2px] bg-[#0066b8] rounded-full pointer-events-none z-20"
              :class="drag.groupDropTarget.value.position === 'before' ? '-top-[5px]' : '-bottom-[5px]'"
            >
              <span class="absolute -left-1 -top-[3px] w-2 h-2 rounded-full bg-[#0066b8]" />
            </div>
            <!-- Group Section Header -->
            <div
              class="group flex items-center justify-between gap-2 pb-1 border-b border-[#e2e5ea]"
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
                  class="text-[#9aa1ab] opacity-60 group-hover:opacity-100 shrink-0"
                />
                <Icon
                  :name="g.collapsed && !searchQuery ? 'chev-right' : 'chev-down'"
                  :size="14"
                  class="text-[#666]"
                />
                <span class="text-[13px] font-semibold text-[#1f1f1f] truncate">{{ g.name }}</span>
                <span
                  v-if="groupChannel(g) !== '7road_classic'"
                  class="px-1.5 py-0.5 rounded-[2px] text-[11px] shrink-0"
                  :class="channelBadgeClass(groupChannel(g), { border: true })"
                >
                  {{ groupLaunchpadTagText(g) }}
                </span>
                <span
                  v-else-if="g.name !== groupFullLabel(g)"
                  class="px-1.5 py-0.5 bg-[#e2e7ee] text-[#475569] rounded-[2px] text-[11px] shrink-0"
                >
                  {{ groupBadgeText(g) }}
                </span>
                <span class="text-[11px] font-mono text-[#7a828e] shrink-0">
                  {{ accountsInGroup(g.id).length }}
                </span>
              </div>

              <div class="flex items-center gap-1 shrink-0" @click.stop>
                <button
                  v-if="accountsInGroup(g.id).length > 0"
                  type="button"
                  class="px-2 py-0.5 rounded-[2px] text-[11px] text-[#333] hover:bg-[#e5eaf0] flex items-center gap-1 cursor-pointer transition"
                  title="一键启动本组全部账号"
                  @click="onLaunchGroup(g.id)"
                >
                  <Icon name="play" :size="10" class="text-[#0066b8]" />
                  <span>全组登录</span>
                </button>
                <button
                  type="button"
                  class="px-2 py-0.5 rounded-[2px] text-[11px] text-[#333] hover:bg-[#e5eaf0] flex items-center gap-1 cursor-pointer transition"
                  title="添加账号到此分组"
                  @click="openCreateAccount(g.id, g.server_key, groupChannel(g))"
                >
                  <Icon name="plus" :size="12" />
                  <span>添加</span>
                </button>
                <button
                  type="button"
                  class="px-1.5 py-0.5 rounded-[2px] text-[11px] text-[#555] hover:bg-[#e5eaf0] flex items-center gap-1 cursor-pointer transition"
                  title="批量导入账号到此分组"
                  @click="openBatchImport(g.id, g.server_key, groupChannel(g))"
                >
                  <Icon name="import" :size="12" />
                  <span>导入</span>
                </button>
                <button
                  type="button"
                  class="p-1 rounded-[2px] text-[#666] hover:text-[#222] hover:bg-[#e5eaf0] cursor-pointer transition"
                  title="重命名或修改分组渠道/区服"
                  @click="openEditGroup(g)"
                >
                  <Icon name="edit" :size="12" />
                </button>
                <button
                  type="button"
                  class="px-1 py-0.5 rounded-[2px] hover:bg-red-500/15 hover:text-red-700 cursor-pointer transition"
                  :class="confirmDeleteKey === `group:${g.id}` ? 'text-red-700 font-medium bg-red-50' : 'text-[#666]'"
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
                class="group/card relative min-h-[84px] px-3 py-2.5 border rounded-[3px] flex flex-col justify-between gap-1.5 cursor-pointer transition"
                :class="
                  drag.dragKind.value === 'account' && drag.dragAccountId.value === a.id
                    ? 'border-dashed border-[#0066b8] bg-[#e8f3fc]/70 opacity-65'
                    : selectedAccountId === a.id
                      ? 'bg-[#f2f8ff] border-[#0066b8] shadow-[0_0_0_1px_rgba(0,102,184,0.2)]'
                      : 'bg-white border-[#dcdcdc] hover:border-[#a8c2dc] hover:shadow-[0_1px_4px_rgba(0,0,0,0.05)]'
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
                    <div class="text-[13px] font-semibold text-[#1f1f1f] truncate">
                      {{ accountCardTitle(a) }}
                    </div>
                    <div class="text-[11px] font-mono text-[#737b86] truncate mt-0.5">
                      {{ accountCardSub(a) }}
                    </div>
                  </div>
                  <span
                    class="px-1.5 py-0.5 rounded-[2px] text-[10px] font-medium shrink-0"
                    :class="channelBadgeClass(groupChannel(g), { border: true })"
                  >
                    {{ groupBadgeText(g) }}
                  </span>
                </div>

                <!-- Bottom Row: Character/Login Metadata + Quick Actions -->
                <div class="flex items-center justify-between gap-1.5 pt-1 border-t border-[#f0f2f5]">
                  <div class="flex items-center gap-1.5 text-[11px] text-[#7a828e] min-w-0 truncate">
                    <span v-if="a.role_grade" class="px-1 bg-[#f3f5f8] text-[#475569] rounded-[2px] font-mono">
                      Lv.{{ a.role_grade }}
                    </span>
                    <span v-if="a.role_fight_power" class="truncate">
                      战力 {{ formatFightPower(a.role_fight_power) }}
                    </span>
                    <span v-else-if="formatLastLogin(a.last_login_at)" class="truncate">
                      {{ formatLastLogin(a.last_login_at) }}
                    </span>
                    <span v-else-if="!a.role_grade" class="text-[#9aa1ab] truncate">
                      {{ accountCardDefaultHint(a) }}
                    </span>
                  </div>

                  <div class="flex items-center gap-0.5 shrink-0" @click.stop @dblclick.stop>
                    <button
                      type="button"
                      class="p-1 rounded-[2px] hover:bg-black/8 text-[#555] cursor-pointer transition"
                      :class="selectedAccountId === a.id ? 'opacity-90' : 'opacity-0 group-hover/card:opacity-100'"
                      title="编辑账号"
                      @click="openEditAccount(a)"
                    >
                      <Icon name="edit" :size="12" />
                    </button>
                    <button
                      type="button"
                      class="px-1 py-0.5 rounded-[2px] hover:bg-red-500/15 hover:text-red-700 cursor-pointer transition"
                      :class="
                        confirmDeleteKey === `account:${a.id}`
                          ? 'text-red-700 font-medium opacity-100 bg-red-50'
                          : selectedAccountId === a.id
                            ? 'opacity-90 text-[#666]'
                            : 'opacity-0 group-hover/card:opacity-100 text-[#666]'
                      "
                      title="删除账号"
                      @click="requestDelete('account', a.id)"
                    >
                      <span v-if="confirmDeleteKey === `account:${a.id}`" class="text-[11px]">确认</span>
                      <Icon v-else name="trash" :size="12" />
                    </button>
                    <button
                      type="button"
                      class="ml-0.5 px-2 py-0.5 rounded-[2px] text-[11px] font-medium bg-[#edf5fc] text-[#0066b8] border border-[#cbe0f5] hover:bg-[#0066b8] hover:text-white hover:border-[#0066b8] flex items-center gap-1 cursor-pointer transition"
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
                class="min-h-[84px] px-3 py-2.5 rounded-[3px] border border-dashed border-[#c7d0db] bg-white/65 hover:bg-white hover:border-[#0066b8] text-[#68707c] hover:text-[#0066b8] flex items-center justify-center gap-1.5 cursor-pointer transition"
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
        class="max-h-[260px] shrink-0"
      />
    </template>

    <!-- ==================== COLLAPSED 54px RAIL (2x2 FOUR-CHAR STAMPS) ==================== -->
    <template v-else-if="isCollapsed">
      <div class="w-full h-full flex flex-col items-center justify-between py-2 px-1">
        <div class="flex flex-col items-center gap-1.5 w-full flex-1 min-h-0 overflow-y-auto thin-scroll">
          <button
            class="w-[40px] h-[28px] rounded-[2px] border border-[#cccccc] bg-white hover:bg-[#f8f8f8] flex items-center justify-center text-[#333] cursor-pointer"
            title="展开侧栏"
            @click="toggleCollapsed"
          >
            <Icon name="sidebar" :size="14" />
          </button>

          <div class="w-7 border-t border-[#dcdcdc] my-0.5" />

          <button
            v-for="(s, idx) in displayedSessions"
            :key="s.id"
            :title="`${accountLabel(s.remark, s.username)} · ${s.server_name} (Ctrl+${idx + 1} · 中键退出)${s.stage === 'browser_login' ? ` · ${browserStageLabel(s.channel)}` : ''}${s.speed_enabled && s.effective_speed !== 1 ? ` · 变速 ${formatSpeedChip(s.effective_speed)}` : ''}${isTurnAlert(s) ? ` · 轮到出手 (${sessionTurnRemaining(s)}s)` : ''}`"
            class="relative w-[40px] h-[38px] rounded-[2px] flex flex-col items-center justify-center transition shrink-0 cursor-pointer"
            :class="[
              isTurnAlert(s)
                ? 'border-[1.5px] text-[#9a3412] font-semibold turn-alert'
                : s.active
                  ? 'bg-white border-[1.5px] border-[#0066b8] text-[#004488] font-semibold shadow-sm'
                  : 'bg-[#fafafa] hover:bg-white border border-[#d0d0d0] text-[#333333]',
            ]"
            @click="onActivateSession(s.id)"
            @mousedown="onSessionMiddleDown"
            @auxclick="onSessionAuxClick($event, s.id)"
            @contextmenu.prevent="openSessionContextMenu($event, s)"
          >
            <span v-if="s.active" class="absolute -left-[6px] inset-y-1.5 w-[3px] bg-[#0066b8]" />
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
            class="w-[40px] h-[34px] rounded-[2px] border border-dashed border-[#cccccc] text-[#777] hover:bg-white flex items-center justify-center cursor-pointer"
            title="展开选择账号"
            @click="toggleCollapsed"
          >
            <Icon name="plus" :size="14" />
          </button>
        </div>

        <div class="flex flex-col items-center gap-1.5 pt-2 border-t border-[#dcdcdc] w-full shrink-0">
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
            class="w-[40px] h-[26px] rounded-[2px] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.power_table_enabled
                ? 'border-[#0066b8] bg-[#e6f2ff] text-[#004488]'
                : 'border-[#cccccc] bg-white hover:bg-[#f8f8f8] text-[#555]'
            "
            :title="powerTableTitle"
            @click="togglePowerTable"
          >
            <Icon name="table" :size="13" />
          </button>

          <button
            class="w-[40px] h-[26px] rounded-[2px] border flex items-center justify-center cursor-pointer transition"
            :class="
              prefs?.global_mute
                ? 'border-red-300 bg-red-50 hover:bg-red-100 text-red-600'
                : 'border-[#cccccc] bg-white hover:bg-[#f8f8f8] text-[#555]'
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
            class="relative w-[40px] h-[26px] rounded-[2px] border border-[#cccccc] bg-white hover:bg-[#f8f8f8] text-[#333] flex items-center justify-center cursor-pointer"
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
        class="px-2 py-1.5 bg-amber-50 border-b border-amber-300 text-amber-900 flex items-center justify-between gap-1 shrink-0"
      >
        <div class="flex items-center gap-1 min-w-0">
          <Icon name="alert" :size="13" class="text-amber-600" />
          <span class="truncate">缺少 Flash OCX</span>
        </div>
        <button
          class="px-1.5 py-0.5 bg-amber-600 hover:bg-amber-700 text-white rounded-[2px] shrink-0 cursor-pointer"
          @click="openSettings('runtime')"
        >
          导入
        </button>
      </div>

      <!-- Section 1: 已登录 (Single-Click Direct Switch Preserved) -->
      <div
        class="h-[26px] px-1.5 border-b border-[#dcdcdc] bg-[#e7e7e7] hover:bg-[#dfdfdf] text-[#3b3b3b] flex items-center justify-between cursor-pointer shrink-0"
        @click="toggleSection('sec_active_open')"
      >
        <div class="flex items-center gap-1 font-semibold min-w-0">
          <Icon :name="secActiveOpen ? 'chev-down' : 'chev-right'" :size="13" />
          <span>已登录</span>
          <span class="px-1.5 font-mono font-normal bg-[#dadfe6] text-[#4b5563]">{{ sessions.length }}</span>
        </div>
        <div class="flex items-center gap-0.5" @click.stop>
          <button
            v-if="state?.session_order_customized && displayedSessions.length > 1"
            type="button"
            class="px-1 py-0.5 rounded-[2px] text-[10px] text-[#0066b8] hover:bg-[#0066b8]/10 cursor-pointer"
            title="已临时拖拽调序 · 点击恢复按账号列表顺序"
            @click="onResetSessionOrder"
          >
            恢复序
          </button>
          <template v-if="sessions.length > 1">
            <button
              type="button"
              class="p-1 rounded-[2px] text-[#555] hover:bg-black/10 cursor-pointer"
              title="切换到上一个已登录账号 (Ctrl+Shift+Tab / Ctrl+PageUp)"
              @click="onCycleSession(-1)"
            >
              <Icon name="chev-left" :size="13" />
            </button>
            <button
              type="button"
              class="p-1 rounded-[2px] text-[#555] hover:bg-black/10 cursor-pointer"
              title="切换到下一个已登录账号 (Ctrl+Tab / Ctrl+PageDown)"
              @click="onCycleSession(1)"
            >
              <Icon name="chev-right" :size="13" />
            </button>
          </template>
          <button
            class="p-1 rounded-[2px] cursor-pointer transition"
            :class="
              prefs?.global_mute
                ? 'bg-red-100 text-red-600 hover:bg-red-200'
                : 'text-[#6e6e6e] hover:bg-black/10'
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
            class="p-1 rounded-[2px] hover:bg-black/10 cursor-pointer"
            :class="[
              prefs?.audio_follow ? 'text-[#0066b8]' : 'text-[#6e6e6e]',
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
            class="p-1 rounded-[2px] hover:bg-black/10 text-[#555] cursor-pointer"
            title="收起为 2×2 四字栏"
            @click="toggleCollapsed"
          >
            <Icon name="sidebar" :size="13" />
          </button>
        </div>
      </div>

      <div
        v-show="secActiveOpen"
        ref="sessionsRef"
        :style="bothPanesOpen ? { height: `${localPaneHeight}px` } : { flex: '1 1 0%', minHeight: 0 }"
        class="overflow-y-auto thin-scroll py-0.5 border-b border-[#dcdcdc]"
      >
        <div v-if="displayedSessions.length === 0" class="px-3 py-3 text-[#888]">暂无运行中账号</div>
        <div
          v-for="(s, idx) in displayedSessions"
          :key="s.id"
          :data-session-id="s.id"
          class="flex flex-col"
        >
          <div
            class="group relative h-[28px] pl-3 pr-1.5 flex items-center justify-between gap-1"
            :class="[
              drag.dragKind.value === 'session' && drag.dragSessionId.value === s.id
                ? 'bg-[#e8f3fc]/80 border border-dashed border-[#0066b8] opacity-65 cursor-grabbing'
                : isTurnAlert(s)
                  ? 'turn-alert border-y border-orange-300 text-[#9a3412]'
                  : s.active
                    ? 'bg-[#d6ebff] text-[#003366]'
                    : 'hover:bg-[#e7e7e7]',
              displayedSessions.length > 1 ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
            ]"
            :title="`${accountLabel(s.remark, s.username)} · ${s.server_name} (Ctrl+${idx + 1} · ${displayedSessions.length > 1 ? '拖拽调整顺序 · ' : ''}中键直接退出)${s.stage === 'browser_login' ? ` · ${browserStageLabel(s.channel)}` : ''}${isTurnAlert(s) ? ` · 轮到出手 (${sessionTurnRemaining(s)}s)` : ''}`"
            @pointerdown="drag.onSessionPointerDown($event, s.id, accountLabel(s.remark, s.username))"
            @click="onActivateSession(s.id)"
            @mousedown="onSessionMiddleDown"
            @auxclick="onSessionAuxClick($event, s.id)"
            @contextmenu.prevent="openSessionContextMenu($event, s)"
          >
            <span v-if="s.active" class="absolute left-0 inset-y-0 w-[3px] bg-[#0066b8]" />
            <div class="flex items-center gap-1.5 min-w-0 flex-1">
              <Icon
                v-if="displayedSessions.length > 1"
                name="grip"
                :size="10"
                class="text-[#999] opacity-0 group-hover:opacity-100 shrink-0 -ml-1.5"
              />
              <span class="w-1.5 h-1.5 rounded-full shrink-0" :class="stageDotClass(s)" />
              <span class="truncate" :class="s.active ? 'font-medium' : ''">{{
                accountLabel(s.remark, s.username)
              }}</span>
              <span
                v-if="showSubDetail && s.remark"
                class="font-mono text-[#6e6e6e] truncate opacity-75"
              >{{ s.username }}</span>
            </div>

            <div class="flex items-center gap-0.5 shrink-0" @mousedown.stop @auxclick.stop>
              <span
                v-if="s.speed_enabled && s.effective_speed && s.effective_speed !== 1"
                class="px-1 rounded-[2px] font-mono text-[10px] leading-[15px]"
                :class="
                  s.effective_speed < 1
                    ? 'bg-amber-100 text-amber-800'
                    : 'bg-[#dbeafe] text-[#1d4ed8]'
                "
              >{{ formatSpeedChip(s.effective_speed) }}</span>
              <span
                v-if="isTurnAlert(s)"
                class="px-1 text-white font-mono rounded-[2px]"
                :class="sessionTurnRemaining(s) <= 3 ? 'bg-red-600' : 'bg-orange-600'"
              >{{ sessionTurnRemaining(s) }}s</span>
              <span
                v-else-if="s.stage === 'browser_login'"
                class="px-1 rounded-[2px] text-[10px] font-medium"
                :class="normalizeChannel(s.channel) === '4399_classic' ? 'bg-orange-100 text-orange-800' : 'bg-sky-100 text-sky-800'"
              >{{ browserStageLabel(s.channel) }}</span>
              <span
                v-else
                class="px-1 rounded-[2px]"
                :class="channelBadgeClass(s.channel, { sidebar: true })"
              >{{ s.server_short }}</span>

              <button
                class="p-0.5 rounded-[2px] hover:bg-black/10 cursor-pointer"
                :class="prefs?.global_mute ? 'text-red-400' : s.muted ? 'text-[#888]' : 'text-[#333]'"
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
                class="p-0.5 rounded-[2px] opacity-0 group-hover:opacity-80 hover:!opacity-100 hover:bg-black/10 text-[#444] cursor-pointer"
                :title="browserReloadLabel(s.channel, s.stage)"
                @click.stop="onReloadSession(s.id)"
              >
                <Icon name="refresh" :size="12" />
              </button>
              <button
                class="p-0.5 rounded-[2px] opacity-0 group-hover:opacity-80 hover:!opacity-100 hover:bg-red-500/15 hover:text-red-700 cursor-pointer"
                title="退出账号"
                @click.stop="onCloseSession(s.id)"
              >
                <Icon name="close" :size="13" />
              </button>
            </div>
          </div>

          <div
            v-if="s.stage === 'error' && s.error"
            class="pl-6 pr-2 py-0.5 text-[11px] text-red-700 bg-red-50 border-b border-red-200 truncate"
            :title="s.error"
          >
            {{ s.error }}
          </div>
        </div>
      </div>

      <!-- Horizontal Drag Sash when both sections are open -->
      <div
        v-if="bothPanesOpen"
        class="h-sash shrink-0"
        :class="{ dragging: draggingH }"
        title="上下拖拽调整比例"
        @mousedown="startHorizontalDrag"
      />

      <!-- Section 2: 账号列表 (Single-Click Select / Double-Click or ▶ Launch / Enter & ContextMenu) -->
      <div
        class="h-[26px] px-1.5 border-b border-[#dcdcdc] bg-[#e7e7e7] hover:bg-[#dfdfdf] text-[#3b3b3b] flex items-center justify-between cursor-pointer shrink-0"
        @click="toggleSection('sec_explorer_open')"
      >
        <div class="flex items-center gap-1 font-semibold min-w-0">
          <Icon :name="secExplorerOpen ? 'chev-down' : 'chev-right'" :size="13" />
          <span>账号</span>
          <span class="px-1.5 font-mono font-normal text-[#6e6e6e]">{{ accounts.length }}</span>
        </div>
        <div class="flex items-center gap-0.5" @click.stop>
          <template v-if="sessions.length > 1">
            <button
              type="button"
              class="p-1 rounded-[2px] text-[#555] hover:bg-black/10 cursor-pointer"
              title="切换到上一个已登录账号 (Ctrl+Shift+Tab / Ctrl+PageUp)"
              @click="onCycleSession(-1)"
            >
              <Icon name="chev-left" :size="13" />
            </button>
            <button
              type="button"
              class="p-1 rounded-[2px] text-[#555] hover:bg-black/10 cursor-pointer"
              title="切换到下一个已登录账号 (Ctrl+Tab / Ctrl+PageDown)"
              @click="onCycleSession(1)"
            >
              <Icon name="chev-right" :size="13" />
            </button>
          </template>
          <button
            class="p-1 rounded-[2px] hover:bg-black/10 cursor-pointer"
            :class="showSearch ? 'text-[#0066b8]' : 'text-[#555]'"
            title="搜索"
            @click="showSearch = !showSearch"
          >
            <Icon name="search" :size="13" />
          </button>
          <button
            class="p-1 rounded-[2px] hover:bg-black/10 text-[#555] cursor-pointer"
            title="添加账号"
            @click="openCreateAccount()"
          >
            <Icon name="plus" :size="13" />
          </button>
          <button
            class="p-1 rounded-[2px] hover:bg-black/10 text-[#555] cursor-pointer"
            title="批量导入账号"
            @click="openBatchImport()"
          >
            <Icon name="import" :size="13" />
          </button>
          <button
            class="p-1 rounded-[2px] hover:bg-black/10 text-[#555] cursor-pointer"
            title="新建分组"
            @click="openCreateGroup()"
          >
            <Icon name="folder-plus" :size="13" />
          </button>
          <button
            class="p-1 rounded-[2px] hover:bg-black/10 text-[#555] cursor-pointer"
            title="折叠 / 展开全部分组"
            @click="onCollapseAllGroups"
          >
            <Icon name="collapse-all" :size="13" />
          </button>
        </div>
      </div>

      <div v-if="secExplorerOpen && showSearch" class="p-1.5 border-b border-[#dcdcdc] shrink-0">
        <input
          v-model="searchQuery"
          type="text"
          placeholder="搜索备注 / 账号"
          class="w-full px-2 py-1 border border-[#cecece] bg-white focus:outline-none focus:border-[#0066b8]"
        />
      </div>

      <div
        v-if="secExplorerOpen && hasMultipleGroupChannels"
        class="px-1.5 py-1 border-b border-[#dcdcdc] bg-[#efefef] flex items-center gap-1 shrink-0"
      >
        <button
          type="button"
          class="flex-1 py-0.5 rounded-[2px] text-[11px] cursor-pointer transition"
          :class="channelFilter === 'all' ? 'bg-white text-[#1f1f1f] font-medium shadow-xs' : 'text-[#666] hover:text-[#1f1f1f]'"
          @click="channelFilter = 'all'"
        >
          全部
        </button>
        <button
          v-for="ch in channels"
          :key="ch.id"
          type="button"
          class="flex-1 py-0.5 rounded-[2px] text-[11px] cursor-pointer transition"
          :class="
            channelFilter === ch.id
              ? channelFilterActiveClass(ch.id)
              : 'text-[#666] hover:text-[#1f1f1f]'
          "
          @click="channelFilter = ch.id"
        >
          {{ ch.short_name }}
        </button>
      </div>

      <div
        v-show="secExplorerOpen"
        ref="explorerRef"
        tabindex="0"
        class="flex-1 min-h-0 overflow-y-auto thin-scroll py-0.5 focus:outline-none"
        @keydown="onExplorerKeydown"
        @scroll="closeContextMenu"
      >
        <div v-if="visibleGroups.length === 0" class="px-3 py-4 text-[#888] flex items-center justify-between gap-2">
          <span>{{ searchQuery.trim() ? '无匹配账号' : channelFilter !== 'all' ? `暂无${channelMeta(channelFilter).short_name}分组` : '暂无分组' }}</span>
          <button
            v-if="!searchQuery.trim()"
            class="text-[#0066b8] hover:underline cursor-pointer shrink-0"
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
            class="absolute inset-x-1 h-[2px] bg-[#0066b8] rounded-full pointer-events-none z-20"
            :class="drag.groupDropTarget.value.position === 'before' ? 'top-0' : 'bottom-0'"
          />
          <!-- Group Directory Header (Batch Launch remains Single-Click) -->
          <div
            class="group h-[26px] px-1.5 flex items-center justify-between gap-1 hover:bg-[#e7e7e7]"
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
                class="text-[#999] opacity-0 group-hover:opacity-100 shrink-0 -ml-0.5"
              />
              <Icon :name="g.collapsed && !searchQuery ? 'chev-right' : 'chev-down'" :size="13" class="text-[#6e6e6e]" />
              <span class="font-medium truncate">{{ g.name }}</span>
              <span
                class="px-1 rounded-[2px] shrink-0"
                :class="channelBadgeClass(groupChannel(g), { sidebar: true })"
              >{{ groupSidebarBadgeText(g) }}</span>
            </div>

            <div class="flex items-center gap-0.5 opacity-0 group-hover:opacity-100 shrink-0" @click.stop>
              <button
                class="p-0.5 rounded-[2px] hover:bg-black/10 text-[#333] cursor-pointer"
                title="批量登录本组"
                @click="onLaunchGroup(g.id)"
              >
                <Icon name="play" :size="11" />
              </button>
              <button
                class="p-0.5 rounded-[2px] hover:bg-black/10 text-[#333] cursor-pointer"
                title="添加账号"
                @click="openCreateAccount(g.id, g.server_key, groupChannel(g))"
              >
                <Icon name="plus" :size="13" />
              </button>
              <button
                class="p-0.5 rounded-[2px] hover:bg-black/10 text-[#333] cursor-pointer"
                title="编辑分组"
                @click="openEditGroup(g)"
              >
                <Icon name="edit" :size="12" />
              </button>
              <button
                class="px-1 py-0.5 rounded-[2px] hover:bg-red-500/15 hover:text-red-700 cursor-pointer"
                :class="confirmDeleteKey === `group:${g.id}` ? 'text-red-700 font-medium opacity-100' : 'text-[#555]'"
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
            class="ml-[12px] border-l border-[#d4d4d4]"
          >
            <div
              v-for="a in accountsInGroup(g.id)"
              :key="a.id"
              :data-acc-id="a.id"
              :data-drag-acc-group="g.id"
              class="group relative h-[26px] pl-2.5 pr-1.5 flex items-center justify-between gap-1 cursor-pointer"
              :class="
                drag.dragKind.value === 'account' && drag.dragAccountId.value === a.id
                  ? 'bg-[#e8f3fc]/80 border border-dashed border-[#0066b8] opacity-65'
                  : selectedAccountId === a.id
                    ? 'bg-[#cce4f7] text-[#002b55]'
                    : sessionByAccount[a.id]?.active
                      ? 'bg-[#e6f2ff] text-[#003366]'
                      : 'hover:bg-[#e7e7e7]'
              "
              title="单击选中 · 双击或按回车登录 · 拖拽调整组内顺序（右键更多操作）"
              @pointerdown="drag.onAccountPointerDown($event, g.id, a.id, accountLabel(a.remark, a.username))"
              @click="selectAccount(a.id)"
              @dblclick="onLaunchAccount(a.id, true)"
              @contextmenu.prevent="openAccountContextMenu($event, a)"
            >
              <span
                v-if="selectedAccountId === a.id"
                class="absolute left-0 inset-y-0.5 w-[2px] bg-[#0066b8]"
              />

              <div class="flex items-center gap-1.5 min-w-0 flex-1">
                <span class="truncate" :class="selectedAccountId === a.id ? 'font-medium' : ''">{{
                  accountLabel(a.remark, a.username)
                }}</span>
                <span
                  v-if="showSubDetail && a.remark"
                  class="font-mono text-[#6e6e6e] truncate opacity-80"
                >{{ a.username }}</span>
              </div>

              <!-- Isolated Action Cluster: stop click & dblclick so Edit/Delete never trigger login -->
              <div class="flex items-center gap-0.5 shrink-0" @click.stop @dblclick.stop>
                <button
                  v-if="sessionByAccount[a.id] && sessionByAccount[a.id].stage !== 'error'"
                  type="button"
                  class="w-4 h-4 flex items-center justify-center rounded-[2px] hover:bg-black/10 cursor-pointer"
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
                  class="px-1 py-0.5 rounded-[2px] hover:bg-[#0066b8]/15 text-[#0066b8] transition cursor-pointer"
                  :class="selectedAccountId === a.id ? 'opacity-100' : 'opacity-70 group-hover:opacity-100'"
                  title="单击一键登录"
                  @click="onLaunchAccount(a.id, true)"
                >
                  <Icon name="play" :size="11" />
                </button>

                <button
                  type="button"
                  class="p-0.5 rounded-[2px] hover:bg-black/10 text-[#444] cursor-pointer"
                  :class="selectedAccountId === a.id ? 'opacity-90' : 'opacity-0 group-hover:opacity-100'"
                  title="编辑账号"
                  @click="openEditAccount(a)"
                >
                  <Icon name="edit" :size="12" />
                </button>
                <button
                  type="button"
                  class="px-0.5 py-0.5 rounded-[2px] hover:bg-red-500/15 hover:text-red-700 cursor-pointer"
                  :class="
                    confirmDeleteKey === `account:${a.id}`
                      ? 'text-red-700 font-medium opacity-100'
                      : selectedAccountId === a.id
                        ? 'opacity-90 text-[#555]'
                        : 'opacity-0 group-hover:opacity-100 text-[#555]'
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

      <div v-if="!secActiveOpen && !secExplorerOpen" class="flex-1" />

      <component
        :is="edition.SidebarExtra"
        v-if="edition.SidebarExtra"
        :state="state"
        :session-count="sessions.length"
        @notify="notify"
        @open-ext-drawer="openExtDrawer"
        @open-settings="openSettings"
      />

      <!-- Docked Flash Timeline Speed Controller (0.01x ~ 256.0x with magnetic presets & Alt+S) -->
      <SpeedControl :state="state" :collapsed="false" @notify="notify" />

      <!-- Slim Bottom Control Strip (High-Frequency Only: Quality, Window Preset, ⚙ Settings) -->
      <div class="p-1.5 border-t border-[#dcdcdc] bg-[#ececec] shrink-0">
        <div class="flex items-center gap-1">
          <select
            :value="prefs?.flash_quality || 'best'"
            class="w-[54px] shrink-0 px-1 py-1 bg-white border border-[#cccccc] rounded-[2px] text-[#333] focus:outline-none cursor-pointer"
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
            class="flex-1 min-w-0 px-1 py-1 bg-white border border-[#cccccc] rounded-[2px] text-[#333] focus:outline-none cursor-pointer"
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
            class="p-1.5 rounded-[2px] border shrink-0 cursor-pointer transition"
            :class="
              prefs?.power_table_enabled
                ? 'bg-[#e6f2ff] border-[#0066b8] text-[#004488]'
                : 'bg-white hover:bg-[#f8f8f8] border-[#cccccc] text-[#333]'
            "
            :title="powerTableTitle"
            @click="togglePowerTable"
          >
            <Icon name="table" :size="13" />
          </button>

          <button
            type="button"
            class="p-1.5 bg-white hover:bg-[#f8f8f8] border border-[#cccccc] rounded-[2px] text-[#333] shrink-0 cursor-pointer"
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
      class="fixed z-50 w-[152px] py-1 bg-white border border-[#c8c8c8] rounded-[3px] shadow-lg text-[12px]"
      :style="{ left: `${sessCtxMenu.x}px`, top: `${sessCtxMenu.y}px` }"
      @click.stop
    >
      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="onToggleMute(sessCtxMenu.session); closeContextMenu()"
      >
        <Icon :name="sessCtxMenu.session.muted ? 'vol-on' : 'vol-off'" :size="12" class="text-[#555]" />
        <span>{{ sessCtxMenu.session.muted ? '取消静音' : '静音此号' }}</span>
      </button>

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="onReloadSession(sessCtxMenu.session.id); closeContextMenu()"
      >
        <Icon name="refresh" :size="12" class="text-[#555]" />
        <span>{{ browserReloadLabel(sessCtxMenu.session.channel, sessCtxMenu.session.stage) }}</span>
      </button>

      <button
        v-if="isBrowserChannel(sessCtxMenu.session.channel) || sessCtxMenu.session.stage === 'browser_login'"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="onClearSessionLogin(sessCtxMenu.session.id)"
      >
        <Icon name="trash" :size="12" class="text-amber-600" />
        <span>清除登录态重登</span>
      </button>

      <button
        v-else
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="onRestartSession(sessCtxMenu.session.id)"
      >
        <Icon name="play" :size="11" class="text-[#0066b8]" />
        <span>完全重启进程</span>
      </button>

      <button
        v-if="state?.session_order_customized && displayedSessions.length > 1"
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="onResetSessionOrder"
      >
        <Icon name="refresh" :size="12" class="text-[#0066b8]" />
        <span>恢复账号列表排序</span>
      </button>

      <div class="my-1 border-t border-[#e5e5e5]" />

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-red-50 text-red-700 flex items-center justify-between gap-2 cursor-pointer"
        @click="onCloseSession(sessCtxMenu.session.id)"
      >
        <span class="flex items-center gap-2">
          <Icon name="close" :size="12" />
          <span>退出账号</span>
        </span>
        <span class="text-[10px] text-red-400">中键</span>
      </button>
    </div>

    <!-- ==================== RIGHT-CLICK ACCOUNT CONTEXT MENU ==================== -->
    <div
      v-if="ctxMenu.visible && ctxMenu.account"
      class="fixed z-50 w-[158px] py-1 bg-white border border-[#c8c8c8] rounded-[3px] shadow-lg text-[12px]"
      :style="{ left: `${ctxMenu.x}px`, top: `${ctxMenu.y}px` }"
      @click.stop
    >
      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#e6f2ff] hover:text-[#003366] flex items-center gap-2 cursor-pointer"
        @click="onLaunchAccount(ctxMenu.account.id, true)"
      >
        <Icon name="play" :size="11" class="text-[#0066b8]" />
        <span>{{ sessionByAccount[ctxMenu.account.id] ? '切换到此账号' : '登录账号' }}</span>
      </button>

      <button
        v-if="!isBrowserChannel(accountChannel(ctxMenu.account))"
        type="button"
        :disabled="Boolean(sessionByAccount[ctxMenu.account.id] && sessionByAccount[ctxMenu.account.id].stage !== 'error')"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#e6f2ff] hover:text-[#003366] disabled:opacity-45 disabled:pointer-events-none flex items-center gap-2 cursor-pointer"
        @click="onLaunchAccount(ctxMenu.account.id, false)"
      >
        <Icon name="sidebar" :size="12" class="text-[#555]" />
        <span>后台静默登录</span>
      </button>

      <button
        v-else
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="onClearAccountProfile(ctxMenu.account.id)"
      >
        <Icon name="refresh" :size="12" class="text-amber-600" />
        <span>清除登录态缓存</span>
      </button>

      <div class="my-1 border-t border-[#e5e5e5]" />

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-[#f2f2f2] flex items-center gap-2 cursor-pointer"
        @click="openEditAccount(ctxMenu.account)"
      >
        <Icon name="edit" :size="12" class="text-[#555]" />
        <span>编辑账号</span>
      </button>

      <button
        type="button"
        class="w-full px-2.5 py-1.5 text-left hover:bg-red-50 text-red-700 flex items-center gap-2 cursor-pointer"
        @click="onCtxDeleteAccount"
      >
        <Icon name="trash" :size="12" />
        <span>{{ ctxMenu.confirmDelete ? '再次点击确认删除' : '删除账号' }}</span>
      </button>
    </div>

    <!-- ==================== ADAPTIVE MODAL (LAUNCHPAD) / INLINE DRAWER (SIDEBAR) ==================== -->
    <div
      v-if="drawer !== 'none'"
      :class="
        isLaunchpad
          ? 'absolute inset-0 z-30 bg-black/25 flex items-center justify-center p-4'
          : 'absolute inset-0 z-30 bg-[#f3f3f3] flex flex-col'
      "
      @mousedown.self="!submitting && (drawer = 'none')"
    >
      <div
        :class="
          isLaunchpad
            ? [
                'w-full max-h-[86vh] bg-[#f7f7f7] border border-[#c4c4c4] rounded-[4px] shadow-xl flex flex-col overflow-hidden',
                drawer === 'batch-import' || drawer === 'ext' ? 'max-w-[500px]' : 'max-w-[420px]',
              ]
            : 'w-full h-full flex flex-col min-h-0'
        "
      >
        <div class="h-[32px] px-3 border-b border-[#dcdcdc] bg-[#e7e7e7] flex items-center justify-between font-semibold shrink-0">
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
            class="p-0.5 rounded-[2px] hover:bg-black/10 cursor-pointer"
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
            <label class="block text-[#555]">游戏渠道</label>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="ch in channels"
                :key="ch.id"
                type="button"
                class="flex-1 min-w-[96px] px-2 py-1.5 rounded-[2px] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
                :class="channelSelectBtnClass(ch.id, groupForm.channel === ch.id)"
                @click="selectGroupFormChannel(ch.id)"
              >
                {{ ch.name }}
              </button>
            </div>
          </div>

          <div class="space-y-1">
            <label class="block text-[#555]">组名</label>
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
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
            />
          </div>
          <div v-if="groupChannelMeta.requires_server" class="space-y-1">
            <label class="block text-[#555]">区服</label>
            <select
              v-model="groupForm.server_key"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
            >
              <option v-for="srv in groupChannelServers" :key="srv.key" :value="srv.key">
                {{ srv.name }}
              </option>
            </select>
          </div>
          <div
            v-else
            class="px-2.5 py-2 rounded-[2px] bg-sky-50 border border-sky-200 text-sky-900 text-[11px] leading-relaxed"
          >
            {{ groupChannelMeta.name }}采用官方统一入口，登录后在右侧选服页内直接选择区服（含全部合区），无需预设区服。
          </div>
          <div class="flex justify-end gap-1.5 pt-2">
            <button
              type="button"
              class="px-3 py-1 bg-white border border-[#cccccc] rounded-[2px] hover:bg-[#f8f8f8] cursor-pointer"
              @click="drawer = 'none'"
            >
              取消
            </button>
            <button
              type="submit"
              :disabled="submitting"
              class="px-3.5 py-1 bg-[#0066b8] text-white rounded-[2px] hover:bg-[#005499] disabled:opacity-50 cursor-pointer"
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
            <label class="block text-[#555]">游戏渠道</label>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="ch in channels"
                :key="ch.id"
                type="button"
                class="flex-1 min-w-[96px] px-2 py-1.5 rounded-[2px] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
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
              <label class="block text-[#555]">所属分组</label>
              <button
                v-if="drawer === 'account-create'"
                type="button"
                class="text-[11px] text-[#0066b8] hover:underline cursor-pointer"
                @click="openCreateGroup(accForm.channel)"
              >
                + 新建分组
              </button>
              <span
                v-else
                class="px-1.5 py-0.5 rounded-[2px] text-[10px]"
                :class="channelBadgeClass(accForm.channel, { border: true, sidebar: true })"
              >
                {{ accChannelMeta.name }}
              </span>
            </div>
            <select
              v-model="accForm.group_id"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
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
            <label class="block text-[#555]">所属区服（保存时自动建立分组）</label>
            <select
              v-model="accForm.server_key"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
            >
              <option v-for="srv in accChannelServers" :key="srv.key" :value="srv.key">
                {{ srv.name }}
              </option>
            </select>
          </div>

          <div
            v-else
            class="px-2.5 py-1.5 rounded-[2px] bg-sky-50 border border-sky-200 text-sky-900 text-[11px] leading-snug"
          >
            保存时将自动创建并归入「{{ accChannelMeta.name }}」分组，登录后在官方选服页自由选区。
          </div>

          <!-- Quick Paste Auto-Fill -->
          <div class="space-y-1 pb-2.5 border-b border-[#dcdcdc]">
            <div class="flex items-center gap-1">
              <input
                v-model="quickPasteText"
                type="text"
                autocomplete="off"
                :placeholder="quickPastePlaceholder(accChannelMeta)"
                title="支持空格、----、Tab、|、逗号、冒号、斜杠、换行或带标签格式"
                class="flex-1 min-w-0 px-2.5 py-1.5 bg-[#fafafa] border border-dashed border-[#b8c4d4] rounded-[2px] focus:bg-white focus:border-solid focus:border-[#0066b8] focus:outline-none"
                @paste="onQuickPaste"
                @input="onQuickInput"
              />
              <button
                type="button"
                class="p-1.5 bg-white hover:bg-[#f0f6fc] border border-[#cccccc] rounded-[2px] text-[#0066b8] shrink-0 cursor-pointer"
                title="从剪贴板一键识别填入"
                @click="onReadClipboardQuick"
              >
                <Icon name="clipboard" :size="14" />
              </button>
            </div>
            <div
              v-if="quickParseHint"
              class="text-[11px] truncate"
              :class="quickParseErr ? 'text-red-600' : 'text-emerald-700'"
            >
              {{ quickParseHint }}
            </div>
          </div>

          <div class="space-y-1">
            <label class="block text-[#555]">{{ accChannelMeta.account_label }}</label>
            <input
              v-model="accForm.username"
              type="text"
              required
              autocomplete="off"
              :placeholder="accChannelMeta.account_hint"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
              @paste="onUsernamePaste"
            />
          </div>
          <div class="space-y-1">
            <label class="block text-[#555]">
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
                class="w-full pl-2.5 pr-7 py-1.5 bg-white border border-[#cccccc] rounded-[2px] disabled:bg-[#f0f0f0] disabled:text-[#999] focus:outline-none focus:border-[#0066b8]"
              />
              <button
                type="button"
                class="absolute right-1.5 text-[#666] hover:text-[#111] cursor-pointer"
                @click="showPwd = !showPwd"
              >
                <Icon :name="showPwd ? 'eye-off' : 'eye'" :size="13" />
              </button>
            </div>
            <div v-if="accChannelMeta.password_hint" class="text-[11px] text-[#666] leading-snug">
              {{ accChannelMeta.password_hint }}
            </div>
            <label
              v-if="drawer === 'account-edit' && accChannelMeta.password_optional && accForm.has_password"
              class="flex items-center gap-1.5 pt-0.5 text-[11px] text-[#555] cursor-pointer select-none"
            >
              <input v-model="accForm.clear_password" type="checkbox" class="accent-[#0066b8]" />
              <span>{{ clearPasswordLabel(accChannelMeta) }}</span>
            </label>
          </div>
          <div class="space-y-1">
            <label class="block text-[#555]">备注（选填）</label>
            <input
              v-model="accForm.remark"
              type="text"
              placeholder="留空显示角色名或账号"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
            />
          </div>
          <div class="flex justify-end gap-1.5 pt-2">
            <button
              type="button"
              class="px-3 py-1 bg-white border border-[#cccccc] rounded-[2px] hover:bg-[#f8f8f8] cursor-pointer"
              @click="drawer = 'none'"
            >
              取消
            </button>
            <button
              type="submit"
              :disabled="submitting"
              class="px-3.5 py-1 bg-[#0066b8] text-white rounded-[2px] hover:bg-[#005499] disabled:opacity-50 cursor-pointer"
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
            <label class="block text-[#555]">游戏渠道</label>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="ch in channels"
                :key="ch.id"
                type="button"
                class="flex-1 min-w-[96px] px-2 py-1.5 rounded-[2px] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
                :class="channelSelectBtnClass(ch.id, batchForm.channel === ch.id)"
                @click="selectBatchFormChannel(ch.id)"
              >
                {{ ch.name }}
              </button>
            </div>
          </div>

          <div v-if="batchChannelGroups.length > 0" class="space-y-1 shrink-0">
            <label class="block text-[#555]">导入到分组</label>
            <select
              v-model="batchForm.group_id"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
            >
              <option v-for="g in batchChannelGroups" :key="g.id" :value="g.id">
                {{ g.name }} ({{ groupBadgeText(g) }})
              </option>
            </select>
          </div>

          <div v-else-if="batchChannelMeta.requires_server" class="space-y-1 shrink-0">
            <label class="block text-[#555]">导入到区服（保存时自动建立分组）</label>
            <select
              v-model="batchForm.server_key"
              class="w-full px-2.5 py-1.5 bg-white border border-[#cccccc] rounded-[2px] focus:outline-none focus:border-[#0066b8]"
            >
              <option v-for="srv in batchChannelServers" :key="srv.key" :value="srv.key">
                {{ srv.name }}
              </option>
            </select>
          </div>

          <div
            v-else
            class="px-2.5 py-1.5 rounded-[2px] bg-sky-50 border border-sky-200 text-sky-900 text-[11px] shrink-0"
          >
            导入时将自动建立并归入「{{ batchChannelMeta.name }}」分组；密码留空时支持扫码 / 快捷登录。
          </div>

          <div class="space-y-1 flex-1 flex flex-col min-h-[150px]">
            <div class="flex items-center justify-between">
              <label class="text-[#555]">账号列表（每行一个）</label>
              <button
                type="button"
                class="text-[11px] text-[#0066b8] hover:underline flex items-center gap-1 cursor-pointer"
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
              class="w-full flex-1 min-h-[130px] p-2.5 bg-white border border-[#cccccc] rounded-[2px] font-mono text-[12px] leading-relaxed resize-y focus:outline-none focus:border-[#0066b8]"
            />
          </div>

          <div class="px-2.5 py-1.5 bg-white border border-[#e0e0e0] rounded-[2px] text-[11px] flex items-center justify-between gap-2 shrink-0">
            <span :class="batchParsed.valid.length > 0 ? 'text-emerald-700 font-medium' : 'text-[#777]'">
              已识别 {{ batchParsed.valid.length }} 个有效账号
            </span>
            <span v-if="batchParsed.invalidLines.length > 0" class="text-amber-700 truncate">
              {{ batchParsed.invalidLines.length }} 行未识别（第 {{ batchParsed.invalidLines.slice(0, 4).join(', ') }}{{ batchParsed.invalidLines.length > 4 ? '...' : '' }} 行）
            </span>
          </div>

          <div class="flex justify-end gap-1.5 pt-1 shrink-0">
            <button
              type="button"
              class="px-3 py-1 bg-white border border-[#cccccc] rounded-[2px] hover:bg-[#f8f8f8] cursor-pointer"
              @click="drawer = 'none'"
            >
              取消
            </button>
            <button
              type="submit"
              :disabled="submitting || batchParsed.valid.length === 0"
              class="px-3.5 py-1 bg-[#0066b8] text-white rounded-[2px] hover:bg-[#005499] disabled:opacity-50 cursor-pointer"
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
      class="fixed z-50 px-2.5 py-1 bg-white/95 border border-[#0066b8] rounded-[3px] shadow-md text-[12px] font-medium text-[#003366] flex items-center gap-1.5 pointer-events-none max-w-[220px]"
      :style="{ left: `${drag.ghostPos.value.x + 12}px`, top: `${drag.ghostPos.value.y + 12}px` }"
    >
      <Icon name="grip" :size="11" class="text-[#0066b8] shrink-0" />
      <span class="truncate">{{ drag.ghostLabel.value }}</span>
    </div>

    <!-- Minimal Bottom Toast (Width-adaptive for Launchpad vs Sidebar) -->
    <div
      v-if="toastText"
      class="absolute bottom-2.5 z-40 px-3 py-1.5 text-white rounded-[2px] shadow-md pointer-events-none"
      :class="[
        toastErr
          ? 'bg-red-700 whitespace-normal [overflow-wrap:anywhere] leading-snug text-left'
          : 'bg-[#222222]/92 truncate text-center',
        isLaunchpad
          ? (toastErr ? 'left-1/2 -translate-x-1/2 w-max max-w-[min(560px,calc(100vw-24px))]' : 'left-1/2 -translate-x-1/2 max-w-[440px]')
          : 'left-2 right-2',
      ]"
    >
      {{ toastText }}
    </div>
  </div>
</template>
