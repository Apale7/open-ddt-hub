import type {
  EditionAppStateFields,
  EditionChannelOptionFields,
  EditionPreferencesFields,
  EditionSessionViewFields,
} from './edition/types'

export * from './edition/types'

export interface ClassicServerOption {
  key: string
  name: string
  short_name: string
  endpoint_id: string
  play_url: string
}

export interface ChannelOption extends EditionChannelOptionFields {
  id: string
  name: string
  short_name: string
  auth_mode: string
  entry_url?: string
  requires_server: boolean
  default_server_key: string
  password_optional: boolean
  account_label: string
  account_hint?: string
  password_hint?: string
  servers?: ClassicServerOption[]
}

export interface Group {
  id: string
  name: string
  channel?: string
  server_key: string
  collapsed: boolean
  sort_order: number
}

export interface AccountView {
  id: string
  group_id: string
  channel?: string
  username: string
  has_password: boolean
  has_secondary_password?: boolean
  remark: string
  role_id?: string
  role_nick?: string
  role_grade?: number
  role_fight_power?: number
  last_login_at?: string
  sort_order: number
}

export type FlashQuality = 'low' | 'medium' | 'high' | 'best'
export type LoadingAccelMode = 'standard' | 'fast' | 'turbo'
export type BackgroundSyncMode = 'off' | 'smart' | 'always'
export type SpeedScope = 'all' | 'active'
export type PowerTableMode = 'dock' | 'float'
export type PowerTableFloatLayout = 'split' | 'wide'

export type LiveCaptureResolution = '1000x600' | '1250x750' | '1500x900'

export type HomeLayout = 'launchpad' | 'sidebar'
export type CloseAction = 'ask' | 'tray' | 'exit'
export type ChatAlertDirection = 'auto' | 'right' | 'left'
export type ChatAlertStyle = 'native' | 'graphite' | 'slim' | 'fluent'
export type ChatAlertClickMode = 'switch' | 'passthrough'

export interface Preferences extends EditionPreferencesFields {
  flash_quality: FlashQuality
  flash_ocx_path?: string
  loading_accel_mode?: LoadingAccelMode
  background_sync_mode: BackgroundSyncMode
  background_capture: boolean
  live_capture_enabled: boolean
  live_capture_resolution?: LiveCaptureResolution
  live_capture_cursor: boolean
  live_capture_backdrop: boolean
  live_capture_compat?: boolean
  font_enhance: boolean
  window_preset: string
  window_width: number
  window_height: number
  window_maximized: boolean
  sidebar_width: number
  sidebar_collapsed: boolean
  home_layout?: HomeLayout
  close_action?: CloseAction
  active_pane_height: number
  sec_active_open: boolean
  sec_explorer_open: boolean
  global_mute: boolean
  audio_follow: boolean
  turn_alert_enabled: boolean
  turn_alert_sound: boolean
  chat_alert_enabled: boolean
  chat_alert_direction?: ChatAlertDirection
  chat_alert_style?: ChatAlertStyle
  chat_alert_width?: number
  chat_alert_opacity?: number
  chat_alert_blur?: number
  chat_alert_contrast?: number
  chat_alert_duration_sec?: number
  chat_alert_click_mode?: ChatAlertClickMode
  chat_alert_include_room?: boolean
  chat_alert_include_guild?: boolean
  chat_alert_custom_css?: string
  ruler_enabled: boolean
  guides_enabled: boolean
  guides_show_labels: boolean
  guides_color: string
  guides_opacity: number
  hotkey_toggle_guides: string
  height_guides_enabled: boolean
  height_guides_divisions: 3 | 4 | 5 | 6
  power_table_enabled: boolean
  power_table_mode: PowerTableMode
  power_table_methods: string[]
  power_table_show_notes: boolean
  power_table_float_topmost: boolean
  power_table_float_layout: PowerTableFloatLayout
  hotkey_toggle_power_table: string
  labyrinth_enabled: boolean
  labyrinth_float_topmost: boolean
  labyrinth_auto_open: boolean
  speed_enabled: boolean
  speed_multiplier: number
  speed_scope: SpeedScope
  speed_presets: number[]
  speed_preset_hotkeys: boolean
  sec_speed_open: boolean
  perf_telemetry_enabled: boolean
  hotkey_toggle_speed: string
  hotkey_prev_session: string
  hotkey_next_session: string
  theme_id: string
  theme_wallpaper_scope: 'global' | 'sidebar'
  theme_wallpaper_blur: number
  theme_wallpaper_dim: number
  theme_surface_opacity: number
  sidebar_modules?: Record<string, boolean>
}

export interface NativeTheme {
  sash_color: string
  sash_hot_color: string
  stage_bg_color: string
  stage_title_color: string
  stage_sub_color: string
  ruler_bg_color: string
  ruler_border_color: string
  ruler_tick_color: string
  ruler_text_color: string
  ruler_center_color: string
  dark_titlebar: boolean
}

export interface ThemeInfo {
  id: string
  name: string
  author?: string
  description?: string
  builtin: boolean
  mode: 'light' | 'dark'
  filename?: string
  updated_at?: number
}

export interface WallpaperInfo {
  exists: boolean
  filename?: string
  size?: number
  version?: number
}

export interface ThemeState {
  active_id: string
  active_name: string
  active_mode: 'light' | 'dark'
  revision: number
  themes_dir: string
  native: NativeTheme
  wallpaper: WallpaperInfo
  themes: ThemeInfo[]
  previewing: boolean
  previous_id?: string
  preview_expire_ms?: number
}

export interface OCXCandidate {
  id: string
  source: 'builtin' | 'imported' | 'system'
  label: string
  path: string
  version?: string
}

export interface RuntimeStatus {
  ocx_ready: boolean
  ocx_path?: string
  ocx_source?: 'builtin' | 'imported' | 'system'
  ocx_version?: string
  selected_ocx: string
  candidates: OCXCandidate[]
  has_system_ocx: boolean
  has_builtin_ocx: boolean
  data_dir: string
  portable: boolean
  bundled_ocx: boolean
  ocx_expect_dir: string
}

export interface SessionView extends EditionSessionViewFields {
  id: string
  account_id: string
  channel?: string
  username: string
  remark: string
  has_secondary_password?: boolean
  server_key: string
  server_name: string
  server_short: string
  stage: 'browser_login' | 'logging_in' | 'resolving' | 'loading' | 'online' | 'error'
  error?: string
  error_code?: string
  muted: boolean
  active: boolean
  role_nick?: string
  role_grade?: number
  role_fight_power?: number
  tcp_key_ready: boolean
  channel_no?: number
  channel_name?: string
  in_room: boolean
  in_battle?: boolean
  room_no?: number
  dungeon_name?: string
  difficulty?: string
  room_started?: boolean
  attention?: string
  turn_countdown?: number
  turn_deadline_ms?: number
  speed_enabled: boolean
  speed_multiplier: number
  effective_speed: number
  labyrinth?: LabyrinthState
  unread_chat_count?: number
  unread_chats?: ChatMessage[]
}

export interface ChatMessage {
  id: string
  channel: 'private' | 'friend' | 'room' | 'guild' | string
  sender_id?: number
  sender: string
  content: string
  timestamp_ms: number
}

export interface ChatAnchorRect {
  session_id: string
  top_dip: number
  height_dip: number
}

export interface ChatBubbleItem {
  session_id: string
  account_label: string
  server_short?: string
  unread_count: number
  messages: ChatMessage[]
  anchor_top_dip: number
  is_hover_peek?: boolean
  is_test?: boolean
  opened_at_ms: number
  expires_at_ms?: number
  duration_ms?: number
}

export interface ChatBubbleSnapshot {
  rev: number
  enabled: boolean
  direction: 'left' | 'right'
  collapsed: boolean
  style: ChatAlertStyle
  width_dip: number
  opacity: number
  blur: number
  contrast: number
  duration_sec: number
  click_mode: ChatAlertClickMode
  theme_mode: 'light' | 'dark'
  custom_css?: string
  items: ChatBubbleItem[]
}

export interface LabyrinthBuffSpec {
  id: number
  suit_id: number
  skill_type: number
  need_suit_count: number
  skill_icon: number
  skill_desc: string
  tips_desc: string
}

export interface LabyrinthTotals {
  attack_flat: number
  defence_flat?: number
  agility_flat: number
  luck_flat: number
  attack_rate: number
  defence_rate?: number
  agility_rate: number
  luck_rate: number
  reduce_damage_rate: number
  damage_flat: number
  damage_rate: number
  crit_rate: number
  crit_damage: number
  armor_flat: number
  armor_rate: number
  hp_flat: number
  hp_rate: number
  turn_recover_permille: number
  vampire_permille: number
  add_damage_rate: number
  extra_20?: number
  extra_21?: number
}

export interface LabyrinthState {
  has_data: boolean
  has_buff_data: boolean
  site_url?: string
  open_state?: number
  in_labyrinth?: boolean
  cur_floor: number
  max_floor?: number
  max_floor_turn_count?: number
  cur_hp?: number
  max_hp?: number
  fight_count?: number
  continue_used?: number
  my_rank?: number
  suit_counts: [number, number, number]
  suit_count_source?: 'server_select' | 'exact_deduced' | 'estimated' | ''
  picked_total: number
  remaining_picks: number
  active_suit_ids?: number[]
  single_counts?: Record<string, number>
  totals: LabyrinthTotals
  selecting?: boolean
  offer_buff_ids?: number[]
  selected_index?: number
  selected_buff_id?: number
  catalog_overrides?: LabyrinthBuffSpec[]
  auto_open_seq?: number
  updated_at_ms?: number
}

export interface LiveCaptureStatus {
  supported: boolean
  borderless: boolean
  running: boolean
  canvas_ready: boolean
  canvas_title?: string
  canvas_width?: number
  canvas_height?: number
  cursor_active: boolean
  target_session_id?: string
  target_label?: string
  locked_session_id?: string
  compat_mode?: boolean
  compat_override?: boolean
  last_error?: string
}

export interface AppState extends EditionAppStateFields {
  app_version?: string
  state_rev?: number
  catalog_rev?: number
  catalog_unchanged?: boolean
  groups: Group[]
  accounts: AccountView[]
  servers: ClassicServerOption[]
  channels?: ChannelOption[]
  preferences: Preferences
  runtime: RuntimeStatus
  sessions: SessionView[]
  active_session_id: string
  session_order_customized?: boolean
  theme?: ThemeState
  live_capture?: LiveCaptureStatus
}

export interface ChannelImportItem {
  username: string
  remark: string
}

export interface ChannelImportResult {
  group_id: string
  imported: number
  skipped: number
  accounts: AccountView[]
}

export interface TangoDetectResult {
  path: string
  exists: boolean
  size?: number
  mod_time_ms?: number
}

export interface TangoUnsupportedURL {
  base_url: string
  count: number
  sample_groups?: string[]
}

export interface TangoPreviewAccount {
  key: string
  username: string
  remark: string
  has_password: boolean
  already_in_target: boolean
  exists_in_channel: boolean
  duplicate_merged?: number
}

export interface TangoPreviewGroup {
  key: string
  name: string
  channel: string
  server_key: string
  server_name: string
  server_short: string
  matched_group_id?: string
  matched_group_name?: string
  raw_count: number
  dedup_removed: number
  existing_in_target_count: number
  accounts: TangoPreviewAccount[]
}

export interface TangoPreviewResponse {
  preview_id: string
  file_path: string
  total_raw_rows: number
  total_dedup_removed: number
  total_valid_accounts: number
  unique_channel_accounts: number
  invalid_count: number
  unsupported_count: number
  unsupported_urls?: TangoUnsupportedURL[]
  groups: TangoPreviewGroup[]
}

export interface TangoImportCommitRequest {
  preview_id: string
  selected_account_keys: string[]
  merge_existing_groups: boolean
  skip_existing_in_group: boolean
  update_existing_password: boolean
  collapse_imported_groups: boolean
}

export type AccountOnlineStatusKind =
  | 'online'
  | 'offline'
  | 'ambiguous'
  | 'not_found'
  | 'rate_limited'
  | 'error'
  | 'unsupported'
  | 'missing_role_id'
  | 'local_running'

export interface AccountOnlineStatusResult {
  account_id?: string
  server_key?: string
  area?: string
  area_name?: string
  role_id?: string
  status: AccountOnlineStatusKind
  online: boolean
  nick_name?: string
  grade?: string
  fight_power?: string
  consortia_name?: string
  vip_level?: string
  gender?: string
  marriage?: string
  total?: number
  returned_count?: number
  cached?: boolean
  retry_after_sec?: number
  message?: string
  checked_at?: string
}

export interface TangoImportResult {
  groups_created: number
  groups_merged: number
  accounts_imported: number
  accounts_skipped: number
  credentials_saved: number
  credentials_updated: number
}
