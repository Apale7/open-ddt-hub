import type {
  AccountView,
  AppState,
  ChannelImportItem,
  ChannelImportResult,
  ChatAnchorRect,
  ChatBubbleItem,
  ChatBubbleSnapshot,
  DataDirInspection,
  OldDataDirCleanupResult,
  LiveCaptureStatus,
  NativePopupMenuItem,
  PerfOverview,
  PluginAPIStatus,
  Preferences,
  RuntimeStatus,
  SpeedScope,
  TangoDetectResult,
  TangoImportCommitRequest,
  TangoImportResult,
  TangoPreviewResponse,
  ThemeInfo,
  ThemeState,
  WallpaperInfo,
  WindowAction,
} from './types'
import { editionApi } from './edition/api'

export class ApiError extends Error {
  status: number
  code?: string
  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

export function isSpeedDisclaimerRequiredError(err: unknown): boolean {
  return err instanceof ApiError && err.code === 'speed_disclaimer_required'
}

async function req<T = unknown>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    headers: { 'Content-Type': 'application/json', ...(init?.headers || {}) },
    ...init,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    const body = data as { error?: string; code?: string }
    throw new ApiError(body.error || `HTTP ${res.status}`, res.status, body.code)
  }
  return data as T
}

export const api = {
  getState: () => req<AppState>('/api/state'),

  updateTeams: (payload:
    | { action: 'save'; id?: string; name: string; account_ids: string[] }
    | { action: 'delete'; id: string }
    | { action: 'collapse'; id: string; collapsed: boolean }
    | { action: 'collapse_all'; collapsed: boolean }
    | { action: 'reorder'; ids: string[] }
  ) => req('/api/teams', { method: 'POST', body: JSON.stringify(payload) }),

  manageWindows: (action: WindowAction, account_ids: string[], team_id?: string, atCursor = false) =>
    req<{ ok: boolean; count: number; skipped?: number }>('/api/windows', {
      method: 'POST',
      body: JSON.stringify({ action, account_ids, team_id, at_cursor: atCursor || undefined }),
    }),

  createGroup: (name: string, server_key: string, channel = '7road_classic') =>
    req('/api/groups', { method: 'POST', body: JSON.stringify({ name, channel, server_key }) }),

  updateGroup: (id: string, payload: { name?: string; channel?: string; server_key?: string; collapsed?: boolean }) =>
    req(`/api/groups/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(payload) }),

  deleteGroup: (id: string) =>
    req(`/api/groups/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  reorderGroups: (ids: string[]) =>
    req<{ ok: boolean }>('/api/groups/reorder', { method: 'POST', body: JSON.stringify({ ids }) }),

  collapseAllGroups: (collapsed: boolean) =>
    req<{ ok: boolean }>('/api/groups/collapse-all', { method: 'POST', body: JSON.stringify({ collapsed }) }),

  createAccount: (payload: {
    group_id: string
    channel?: string
    server_key?: string
    username: string
    password: string
    remark: string
    secondary_password?: string
  }) => req<AccountView>('/api/accounts', { method: 'POST', body: JSON.stringify(payload) }),

  batchCreateAccounts: (payload: {
    group_id: string
    channel?: string
    server_key?: string
    accounts: Array<{ username: string; password: string; remark: string }>
  }) =>
    req<{ imported: number; accounts: AccountView[] }>('/api/accounts/batch', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  importChannelAccounts: (payload: {
    group_id: string
    channel?: string
    server_key?: string
    items: ChannelImportItem[]
    skip_existing?: boolean
  }) =>
    req<ChannelImportResult>('/api/accounts/import-channel', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  detectTangoConfig: () => req<TangoDetectResult>('/api/import/tango/detect'),

  pickTangoConfig: () => req<{ cancelled: boolean; path?: string }>('/api/import/tango/pick', { method: 'POST' }),

  previewTangoConfig: (path = '') =>
    req<TangoPreviewResponse>('/api/import/tango/preview', {
      method: 'POST',
      body: JSON.stringify({ path }),
    }),

  commitTangoImport: (payload: TangoImportCommitRequest) =>
    req<TangoImportResult>('/api/import/tango/commit', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  updateAccount: (
    id: string,
    payload: {
      group_id?: string
      username?: string
      password?: string
      remark?: string
      clear_remark?: boolean
      clear_password?: boolean
      secondary_password?: string
      clear_secondary_password?: boolean
    }
  ) => req(`/api/accounts/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(payload) }),

  copyAccountSecondaryPassword: (id: string) =>
    req<{ ok: boolean }>(`/api/accounts/${encodeURIComponent(id)}/copy-secondary-password`, { method: 'POST' }),

  deleteAccount: (id: string) =>
    req(`/api/accounts/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  clearAccountProfile: (id: string) =>
    req<{ ok: boolean }>(`/api/accounts/${encodeURIComponent(id)}/clear-profile`, { method: 'POST' }),

  reorderAccounts: (group_id: string, ids: string[]) =>
    req<{ ok: boolean }>('/api/accounts/reorder', {
      method: 'POST',
      body: JSON.stringify({ group_id, ids }),
    }),

  launchAccount: (account_id: string, focus = true, team_id?: string) =>
    req('/api/sessions/launch', { method: 'POST', body: JSON.stringify({ account_id, focus, team_id }) }),

  launchAccountsBatch: (account_ids: string[], focus_first = true, team_id?: string) =>
    req<{ started: number; skipped: number; skipped_guarded?: number; transferred?: number; failed: number }>('/api/sessions/launch-batch', {
      method: 'POST',
      body: JSON.stringify({ account_ids, focus_first, team_id }),
    }),

  launchGroup: (group_id: string, limit?: number) =>
    req<{ started: number; skipped_guarded?: number }>('/api/sessions/launch-group', {
      method: 'POST',
      body: JSON.stringify(limit && limit > 0 ? { group_id, limit } : { group_id }),
    }),

  reorderSessions: (ids: string[]) =>
    req<{ ok: boolean }>('/api/sessions/reorder', { method: 'POST', body: JSON.stringify({ ids }) }),

  resetSessionOrder: () =>
    req<{ ok: boolean }>('/api/sessions/reset-order', { method: 'POST' }),

  activateSession: (id: string) =>
    req(`/api/sessions/${encodeURIComponent(id)}/activate`, { method: 'POST' }),

  muteSession: (id: string, muted: boolean) =>
    req(`/api/sessions/${encodeURIComponent(id)}/mute`, { method: 'POST', body: JSON.stringify({ muted }) }),

  reloadSession: (id: string) =>
    req(`/api/sessions/${encodeURIComponent(id)}/reload`, { method: 'POST' }),

  restartSession: (id: string) =>
    req(`/api/sessions/${encodeURIComponent(id)}/restart`, { method: 'POST' }),

  clearSessionLogin: (id: string) =>
    req<{ ok: boolean }>(`/api/sessions/${encodeURIComponent(id)}/clear-login`, { method: 'POST' }),

  copySessionSecondaryPassword: (id: string) =>
    req<{ ok: boolean }>(`/api/sessions/${encodeURIComponent(id)}/copy-secondary-password`, { method: 'POST' }),

  closeSession: (id: string) =>
    req<{ ok: boolean; already_closed?: boolean }>(`/api/sessions/${encodeURIComponent(id)}/close`, { method: 'POST' }),

  cycleSession: (delta: 1 | -1) =>
    req<{ ok: boolean }>('/api/sessions/cycle', { method: 'POST', body: JSON.stringify({ delta }) }),

  updateSpeed: (payload: {
    enabled?: boolean
    multiplier?: number
    scope?: SpeedScope
    toggle?: boolean
    toggle_multiplier?: number
    preset_index?: number
    accept_disclaimer?: boolean
    prompt_native?: boolean
  }) => req<Preferences>('/api/speed', { method: 'POST', body: JSON.stringify(payload) }),

  updatePreferences: (patch: Partial<Preferences>) =>
    req<Preferences>('/api/preferences', { method: 'POST', body: JSON.stringify(patch) }),

  setLiveCaptureLock: (session_id: string) =>
    req<{ ok: boolean; live_capture: LiveCaptureStatus }>('/api/live-capture/lock', {
      method: 'POST',
      body: JSON.stringify({ session_id }),
    }),

  applyWindowPreset: (preset: string) =>
    req('/api/window/preset', { method: 'POST', body: JSON.stringify({ preset }) }),

  openSettingsWindow: (tab = '') =>
    req('/api/window/settings', { method: 'POST', body: JSON.stringify({ tab }) }),

  showPopupMenu: (payload: {
    items: NativePopupMenuItem[]
    client_x?: number
    client_y?: number
    use_cursor?: boolean
  }) =>
    req<{ selected: string }>('/api/window/popup-menu', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  submitCloseDecision: (payload: { action: 'tray' | 'exit' | 'cancel'; remember?: boolean }) =>
    req<{ ok: boolean }>('/api/window/close-decision', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  pickOCX: () =>
    req<{ cancelled: boolean; path?: string; runtime?: RuntimeStatus }>('/api/dialog/pick-ocx', {
      method: 'POST',
    }),

  pickDataDir: () =>
    req<{ cancelled: boolean; inspection?: DataDirInspection }>('/api/dialog/pick-datadir', {
      method: 'POST',
    }),

  inspectDataDir: (payload: { target_dir?: string; target_mode: 'custom' | 'portable' | 'standard' }) =>
    req<DataDirInspection>('/api/runtime/datadir/inspect', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  migrateDataDir: (payload: {
    target_dir?: string
    target_mode: 'custom' | 'portable' | 'standard'
    action: 'migrate' | 'use_existing'
    keep_old?: boolean
    expected_target_dir?: string
    expected_existing_sha256?: string
    allow_overwrite_existing?: boolean
  }) =>
    req<{ ok: boolean }>('/api/runtime/datadir/migrate', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  cleanupOldDataDir: () =>
    req<OldDataDirCleanupResult>('/api/runtime/datadir/cleanup-old', {
      method: 'POST',
    }),

  dismissPostMigrationNotice: (scope: 'banner' | 'all' = 'banner') =>
    req<{ ok: boolean }>('/api/runtime/datadir/dismiss-migration-notice', {
      method: 'POST',
      body: JSON.stringify({ scope }),
    }),

  openExternalURL: (url: string) =>
    req('/api/actions/open-url', { method: 'POST', body: JSON.stringify({ url }) }),

  openDataDir: () => req('/api/actions/open-datadir', { method: 'POST' }),

  openInstallDir: () => req('/api/actions/open-installdir', { method: 'POST' }),

  dismissSetupNotice: () => req('/api/actions/dismiss-setup-notice', { method: 'POST' }),

  testTurnSound: () =>
    req<{
      ok: boolean
      source?: 'game' | 'fallback'
      volume?: number
      volume_source?: 'game' | 'default'
      game_sound_muted?: boolean
    }>('/api/actions/test-turn-sound', { method: 'POST' }),

  getChatAlertState: (side = '') =>
    req<ChatBubbleSnapshot>(`/api/chat-alert/state${side ? `?side=${encodeURIComponent(side)}` : ''}`),

  updateChatAnchors: (collapsed: boolean, anchors: ChatAnchorRect[]) =>
    req<{ ok: boolean }>('/api/chat-alert/anchors', {
      method: 'POST',
      body: JSON.stringify({ collapsed, anchors }),
    }),

  setChatHover: (session_id: string, from_bubble = false) =>
    req<{ ok: boolean }>('/api/chat-alert/hover', {
      method: 'POST',
      body: JSON.stringify({ session_id, from_bubble }),
    }),

  dismissChatBubble: (session_id = '') =>
    req<{ ok: boolean }>('/api/chat-alert/dismiss', {
      method: 'POST',
      body: JSON.stringify({ session_id }),
    }),

  clearChatUnread: (session_id = '') =>
    req<{ ok: boolean }>('/api/chat-alert/clear', {
      method: 'POST',
      body: JSON.stringify({ session_id }),
    }),

  testChatAlert: (session_id = '') =>
    req<ChatBubbleItem>('/api/chat-alert/test', {
      method: 'POST',
      body: JSON.stringify({ session_id }),
    }),

  setChatAlertCustomCSS: (css: string) =>
    req<{ ok: boolean; preferences: Preferences }>('/api/chat-alert/custom-css', {
      method: 'POST',
      body: JSON.stringify({ css }),
    }),

  clearCache: () => req<{ removed: number }>('/api/actions/clear-cache', { method: 'POST' }),

  getDiagnostics: () => req<{ text: string }>('/api/diagnostics'),

  getDiagnosticsReport: () => req<{ text: string }>('/api/diagnostics/report'),

  exportErrorLog: () =>
    req<{ cancelled: boolean; path?: string; size?: number }>('/api/diagnostics/export', {
      method: 'POST',
    }),

  getPerfOverview: () => req<PerfOverview>('/api/perf'),

  resetPerfTelemetry: () => req<PerfOverview>('/api/perf/reset', { method: 'POST' }),

  rotatePluginAPIToken: () =>
    req<{ ok: boolean; plugin_api: PluginAPIStatus }>('/api/plugin-api/rotate-token', { method: 'POST' }),

  importOCX: (path: string) =>
    req('/api/runtime/import-ocx', { method: 'POST', body: JSON.stringify({ path }) }),

  refreshRuntime: () => req<RuntimeStatus>('/api/runtime/refresh', { method: 'POST' }),

  getThemeState: () => req<ThemeState>('/api/theme'),

  getThemeSource: (id: string) =>
    req<{ id: string; filename: string; css: string }>(`/api/theme/source/${encodeURIComponent(id)}`),

  selectTheme: (id: string, preview = false) =>
    req<ThemeState>('/api/theme/select', { method: 'POST', body: JSON.stringify({ id, preview }) }),

  confirmThemePreview: () => req<ThemeState>('/api/theme/confirm', { method: 'POST' }),

  cancelThemePreview: () => req<ThemeState>('/api/theme/cancel', { method: 'POST' }),

  resetTheme: () => req<ThemeState>('/api/theme/reset', { method: 'POST' }),

  importTheme: (payload: { name?: string; text: string; target_id?: string; apply?: boolean; preview?: boolean }) =>
    req<{ theme: ThemeInfo; state: ThemeState }>('/api/theme/import', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  deleteTheme: (id: string) =>
    req<ThemeState>('/api/theme/delete', { method: 'POST', body: JSON.stringify({ id }) }),

  reloadThemes: () => req<ThemeState>('/api/theme/reload', { method: 'POST' }),

  openThemesDir: () => req<{ ok: boolean }>('/api/theme/open-dir', { method: 'POST' }),

  pickThemeCSS: () =>
    req<{ cancelled: boolean; theme?: ThemeInfo; state?: ThemeState }>('/api/theme/pick-css', { method: 'POST' }),

  pickWallpaper: () =>
    req<{ cancelled: boolean; wallpaper?: WallpaperInfo; state?: ThemeState }>('/api/theme/wallpaper/pick', {
      method: 'POST',
    }),

  uploadWallpaper: async (file: File) => {
    const fd = new FormData()
    fd.append('file', file)
    const res = await fetch('/api/theme/wallpaper/upload', { method: 'POST', body: fd })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) {
      throw new Error((data as { error?: string }).error || `HTTP ${res.status}`)
    }
    return data as { wallpaper: WallpaperInfo; state: ThemeState }
  },

  clearWallpaper: () => req<ThemeState>('/api/theme/wallpaper', { method: 'DELETE' }),

  ...editionApi,
}
