import type { AppState, Preferences } from '../types'
import { formatSpeedReadout } from './speed'

export type WorkbenchModuleGroup = 'panel' | 'toolbar'

export type WorkbenchModuleIcon =
  | 'zap'
  | 'table'
  | 'layers'
  | 'monitor'
  | 'maximize'
  | 'crown'
  | 'swords'
  | 'grid'
  | 'ruler'
  | 'video'

export interface WorkbenchModuleDef {
  /** Unique module identifier stored in preferences.sidebar_modules (unless prefKey is set). */
  id: string
  /** Display title in settings & context menu. */
  label: string
  /** Concise explanation of what this module shows and how to access the capability when hidden. */
  description: string
  /** Layout category: 'panel' = docked vertical panel in bottom-left; 'toolbar' = footer/header quick controls. */
  group: WorkbenchModuleGroup
  /** Placement badges shown in the settings list. */
  placements: string[]
  /** Icon name rendered via Icon.vue. */
  icon: WorkbenchModuleIcon
  /** Default visibility when no explicit user override is saved. */
  defaultVisible: boolean
  /**
   * Optional direct binding to an existing boolean preference key instead of sidebar_modules[id],
   * keeping backward compatibility and two-way sync with existing dedicated tabs.
   */
  prefKey?: string
  /** Optional settings tab key for quick jump to detailed configuration. */
  settingsTab?: string
  /** Optional label for the jump button (defaults to '配置'). */
  settingsTabLabel?: string
  /** Optional live status badge (e.g. '已打开' / '加速中 2.0×') shown alongside the title. */
  getActiveBadge?: (state: AppState | null) => string | null
}

function getSpeedActiveBadge(state: AppState | null): string | null {
  const prefs = state?.preferences
  if (!prefs) return null
  const scope = prefs.speed_scope || 'all'
  let enabled = Boolean(prefs.speed_enabled)
  let mult = prefs.speed_multiplier || 1
  if (scope === 'active' && state?.active_session_id) {
    const act = state.sessions.find((s) => s.id === state.active_session_id)
    if (act) {
      enabled = Boolean(act.speed_enabled)
      mult = act.effective_speed || act.speed_multiplier || 1
    }
  }
  if (!enabled || Math.abs(mult - 1) < 0.001) return null
  return mult < 1 ? `减速中 ${formatSpeedReadout(mult)}×` : `加速中 ${formatSpeedReadout(mult)}×`
}

export const CORE_WORKBENCH_MODULES: WorkbenchModuleDef[] = [
  {
    id: 'speed',
    label: '游戏变速控制',
    description: '默认隐藏；开启后在侧栏左下角显示无级变速滑条与档位，以及收起窄栏的快捷变速按钮（与「画面与性能」同步）',
    group: 'panel',
    placements: ['侧栏左下角', '窄栏按钮'],
    icon: 'zap',
    defaultVisible: false,
    settingsTab: 'hotkeys',
    settingsTabLabel: '快捷键',
    getActiveBadge: getSpeedActiveBadge,
  },
  {
    id: 'power_table',
    label: '平地力度速查表',
    description: '一键展开或收起底部贴靠栏 / 独立置顶力度表；隐藏入口后仍可在「实战辅助」或用快捷键呼出',
    group: 'toolbar',
    placements: ['底条图标', '窄栏按钮', '顶栏按钮'],
    icon: 'table',
    defaultVisible: true,
    settingsTab: 'measure#sec-power-table',
    settingsTabLabel: '配置',
    getActiveBadge: (state) => (state?.preferences?.power_table_enabled ? '已显示' : null),
  },
  {
    id: 'labyrinth',
    label: '秘境助手',
    description: '60 层秘境 Buff 追踪与羁绊统计浮窗入口；不常打秘境可关闭，需要时可在「实战辅助」开启',
    group: 'toolbar',
    placements: ['底条图标', '窄栏按钮', '顶栏按钮'],
    icon: 'layers',
    defaultVisible: true,
    settingsTab: 'measure#sec-labyrinth',
    settingsTabLabel: '配置',
    getActiveBadge: (state) => (state?.preferences?.labyrinth_enabled ? '已打开' : null),
  },
  {
    id: 'flash_quality',
    label: '画质快速切换',
    description: '底部控制条与启动台顶栏的 Flash 画质下拉菜单；固定画质后可隐藏，随时可在「画面与性能」调整',
    group: 'toolbar',
    placements: ['底条下拉', '顶栏下拉'],
    icon: 'monitor',
    defaultVisible: true,
    settingsTab: 'performance#sec-flash-quality',
    settingsTabLabel: '画质',
  },
  {
    id: 'window_preset',
    label: '窗口尺寸预设',
    description: '底部控制条与启动台顶栏的窗口尺寸下拉菜单；习惯自由拖拽窗口后可隐藏省出底栏宽度',
    group: 'toolbar',
    placements: ['底条下拉', '顶栏下拉'],
    icon: 'maximize',
    defaultVisible: true,
    settingsTab: 'window#sec-window-preset',
    settingsTabLabel: '窗口',
  },
]

const CORE_MODULE_BY_ID = new Map<string, WorkbenchModuleDef>(CORE_WORKBENCH_MODULES.map((m) => [m.id, m]))

export function isWorkbenchModuleVisible(
  prefs: Preferences | null | undefined,
  mod: Pick<WorkbenchModuleDef, 'id' | 'defaultVisible' | 'prefKey'>
): boolean {
  if (!prefs) return mod.defaultVisible
  if (mod.prefKey) {
    const val = (prefs as unknown as Record<string, unknown>)[mod.prefKey]
    return typeof val === 'boolean' ? val : mod.defaultVisible
  }
  const map = prefs.sidebar_modules
  if (map && typeof map[mod.id] === 'boolean') {
    return map[mod.id]
  }
  return mod.defaultVisible
}

export function isCoreModuleVisible(prefs: Preferences | null | undefined, id: string): boolean {
  const mod = CORE_MODULE_BY_ID.get(id)
  if (!mod) return true
  return isWorkbenchModuleVisible(prefs, mod)
}

export function buildModuleVisibilityPatch(
  mod: Pick<WorkbenchModuleDef, 'id' | 'prefKey'>,
  visible: boolean
): Partial<Preferences> {
  if (mod.prefKey) {
    return { [mod.prefKey]: visible } as Partial<Preferences>
  }
  return { sidebar_modules: { [mod.id]: visible } }
}

export function buildBulkModuleVisibilityPatch(
  modules: WorkbenchModuleDef[],
  resolver: (mod: WorkbenchModuleDef) => boolean
): Partial<Preferences> {
  const sidebarModules: Record<string, boolean> = {}
  const patch: Record<string, unknown> = {}
  for (const mod of modules) {
    const next = resolver(mod)
    if (mod.prefKey) {
      patch[mod.prefKey] = next
    } else {
      sidebarModules[mod.id] = next
    }
  }
  if (Object.keys(sidebarModules).length > 0) {
    patch.sidebar_modules = sidebarModules
  }
  return patch as Partial<Preferences>
}

export function resolveAllWorkbenchModules(
  editionModules: WorkbenchModuleDef[] = [],
  streamerModules: WorkbenchModuleDef[] = []
): WorkbenchModuleDef[] {
  const seen = new Set<string>()
  const out: WorkbenchModuleDef[] = []
  const pushUnique = (list: WorkbenchModuleDef[]) => {
    for (const item of list) {
      if (seen.has(item.id)) continue
      seen.add(item.id)
      out.push(item)
    }
  }
  pushUnique(CORE_WORKBENCH_MODULES)
  pushUnique(editionModules)
  pushUnique(streamerModules)
  return out
}
