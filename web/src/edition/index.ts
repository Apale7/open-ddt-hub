import type { Component } from 'vue'
import type {
  AccountOnlineStatusResult,
  AccountView,
  AppState,
  ChannelOption,
  ClassicServerOption,
  Group,
  Preferences,
} from '../types'
import type { SettingsSearchEntry } from '../utils/settingsSearch'
import type { WorkbenchModuleDef } from '../utils/workbenchModules'

export interface EditionConfig {
  appName: string
  missingOcxText: string
  runtimeSubtitle: string
  runtimeAutoOptionLabel: string
  isRuntimeSyncing: (state: AppState | null) => boolean
  getMissingOcxText: (state: AppState | null) => string
  getRuntimeNotice: (state: AppState | null) => { tone: 'info' | 'warn'; text: string } | null
  extraDrawerTitle: string
  extraSettingsTabs: Array<{
    key: string
    label: string
    icon: 'monitor' | 'bell' | 'grid' | 'ruler' | 'keyboard' | 'crown' | 'folder-open' | 'info'
    insertBefore?: string
  }>
  extraSettingsSearchEntries: SettingsSearchEntry[]
  extraWorkbenchModules: WorkbenchModuleDef[]
  buildFallbackChannels: (servers4399: ClassicServerOption[]) => ChannelOption[]
  trackPV: (view: string) => void
  settingsButtonTitle: (state: AppState | null, fallback: string) => string
  settingsButtonTargetTab: (state: AppState | null) => string
  getAboutNavBadge: (
    state: AppState | null,
    isMacOS?: boolean
  ) => { label: string; tone: 'danger' | 'warn' | 'accent' } | null
  getSettingsFooterMeta: (
    state: AppState | null,
    isMacOS?: boolean
  ) => { version: string; statusText: string; highlight: boolean }
  LaunchpadHeaderExtra: Component | null
  SettingsBadge: Component | null
  LaunchpadAlerts: Component | null
  RailExtra: Component | null
  SidebarExtra: Component | null
  ExtDrawer: Component | null
  SettingsExtraTab: Component | null
  SettingsVersionCard: Component | null
  AboutCommunityCard: Component | null
  RuntimeSetupAction: Component | null
  RuntimeFooterSection: Component | null
  MeasureExtra: Component | null
  supportsAccountOnlineCheck: boolean
  isAccountOnlineCheckSupported: (acc: AccountView, group: Group | undefined) => boolean
  isAccountOnlineGuarded: (prefs: Preferences | undefined, acc: AccountView, group: Group | undefined) => boolean
  isAccountOnlineGuardMarked: (prefs: Preferences | undefined, acc: AccountView, group: Group | undefined) => boolean
  isAccountOnlineGuardModeOff: (prefs: Preferences | undefined) => boolean
  shouldCheckAccountBeforeLogin: (
    prefs: Preferences | undefined,
    acc: AccountView,
    group: Group | undefined
  ) => { shouldCheck: boolean; explicitMarked: boolean }
  checkAccountOnlineStatus?: (accountId: string) => Promise<AccountOnlineStatusResult>
  setAccountOnlineGuard?: (accountId: string, enabled: boolean) => Promise<{ ok: boolean; preferences: Preferences }>
  GeneralSettingsExtra: Component | null
  AccountGuardModal: Component | null
  AccountContextMenuExtra: Component | null
  AccountEditExtra: Component | null
}

export const edition: EditionConfig = {
  appName: 'Open DDT Hub',
  missingOcxText: '尚未检测到可用的 64 位 Flash 运行时，启动游戏前请先安装系统版 Flash 或在设置中导入本地 .ocx 文件。',
  runtimeSubtitle: '本地数据存储位置、Flash 缓存清理、本地 / 系统级 Flash 切换及问题排查与性能诊断',
  runtimeAutoOptionLabel: '自动选择（优先本地导入，默认复用系统 Flash）',
  isRuntimeSyncing: () => false,
  getMissingOcxText: () => edition.missingOcxText,
  getRuntimeNotice: (state: AppState | null) =>
    state?.runtime.ocx_source === 'system'
      ? {
          tone: 'info',
          text: '当前正在使用本机系统级 Flash。若进服画面只显示感叹号图标，说明系统安装的是已停更的海外旧版，请更换国内维护版或导入其他本地 Flash 控件。',
        }
      : null,
  extraDrawerTitle: '',
  extraSettingsTabs: [],
  extraSettingsSearchEntries: [],
  extraWorkbenchModules: [],
  buildFallbackChannels: (servers4399: ClassicServerOption[]) => [
    {
      id: '7road_classic',
      name: '第七大道经典服',
      short_name: '七道',
      auth_mode: 'browser_login',
      requires_server: true,
      default_server_key: 'classic_4',
      password_optional: true,
      account_label: '用户名',
      account_hint: '输入第七大道官网账号',
      password_hint: '选填：填密码将由本机加密保存并在官网登录页自动预填；留空支持扫码或手动登录',
    },
    {
      id: 'qqgame_classic',
      name: 'QQ游戏大厅',
      short_name: '腾讯',
      auth_mode: 'browser_login',
      requires_server: false,
      default_server_key: 'qqgame_classic',
      password_optional: true,
      account_label: 'QQ 号',
      account_hint: '输入 QQ 号或标识，用于区分多开账号',
      password_hint: '留空支持扫码 / 快捷登录；填密码将由本机加密保存并在 QQ 登录页自动预填',
    },
    {
      id: '4399_classic',
      name: '4399怀旧版',
      short_name: '4399',
      auth_mode: 'browser_login',
      requires_server: true,
      default_server_key: '4399_s3',
      password_optional: true,
      account_label: '4399 账号',
      account_hint: '输入 4399 用户名 / 手机号，用于区分多开账号',
      password_hint: '选填：填密码将由本机加密保存并在 4399 登录页自动预填；留空支持二维码 / 短信登录',
      servers: servers4399,
    },
  ],
  trackPV: () => {},
  settingsButtonTitle: (_state: AppState | null, fallback: string) => fallback,
  settingsButtonTargetTab: () => '',
  getAboutNavBadge: () => null,
  getSettingsFooterMeta: (state: AppState | null) => ({
    version: state?.app_version || '1.0.0',
    statusText: '关于 ›',
    highlight: false,
  }),
  LaunchpadHeaderExtra: null,
  SettingsBadge: null,
  LaunchpadAlerts: null,
  RailExtra: null,
  SidebarExtra: null,
  ExtDrawer: null,
  SettingsExtraTab: null,
  SettingsVersionCard: null,
  AboutCommunityCard: null,
  RuntimeSetupAction: null,
  RuntimeFooterSection: null,
  MeasureExtra: null,
  supportsAccountOnlineCheck: false,
  isAccountOnlineCheckSupported: () => false,
  isAccountOnlineGuarded: () => false,
  isAccountOnlineGuardMarked: () => false,
  isAccountOnlineGuardModeOff: () => true,
  shouldCheckAccountBeforeLogin: () => ({ shouldCheck: false, explicitMarked: false }),
  GeneralSettingsExtra: null,
  AccountGuardModal: null,
  AccountContextMenuExtra: null,
  AccountEditExtra: null,
}
