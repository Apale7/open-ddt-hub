import methods from './powerMethods.json'
import type { PowerMethodConfig, Preferences } from '../types'

export interface PowerMethodSpec {
  id: string
  label: string
  /**
   * 仅保留 ≤10 字即可讲清的近似变角定力公式；
   * 顺逆风不对称、存在风力上限陷阱或无变角公式的打法一律置空。
   */
  windNote: string
  /** 1~20 整距无风无高差力度（刘海测距法），超出 100 力或不适用记为 null */
  powers: ReadonlyArray<number | null>
}

export interface ResolvedPowerMethod extends PowerMethodSpec {
  isBuiltin: boolean
  isModified: boolean
  isHidden: boolean
  factory?: PowerMethodSpec
}

export interface PowerCatalog {
  visibleMethods: ResolvedPowerMethod[]
  hiddenBuiltins: ResolvedPowerMethod[]
  byId: Map<string, ResolvedPowerMethod>
}

export const DEFAULT_POWER_METHODS: string[] = ['70', '65', '60', '50', '30', '20']

export const POWER_METHODS: ReadonlyArray<PowerMethodSpec> = methods

export const BUILTIN_POWER_METHOD_BY_ID: ReadonlyMap<string, PowerMethodSpec> = new Map(
  POWER_METHODS.map((m) => [m.id, m])
)

export function normalizePowerArray(raw?: ReadonlyArray<number | null> | null): Array<number | null> {
  const out: Array<number | null> = Array.from({ length: 20 }, () => null)
  if (!raw) return out
  for (let i = 0; i < 20 && i < raw.length; i++) {
    const v = raw[i]
    if (typeof v === 'number' && Number.isFinite(v) && v >= 0 && v <= 100) {
      out[i] = Math.round(v * 100) / 100
    }
  }
  return out
}

export function isSameAsFactoryPowerMethod(
  cfg: { label: string; windNote: string; powers: ReadonlyArray<number | null> },
  factory: PowerMethodSpec
): boolean {
  if (cfg.label.trim() !== factory.label.trim()) return false
  if (cfg.windNote.trim() !== factory.windNote.trim()) return false
  const norm = normalizePowerArray(cfg.powers)
  for (let i = 0; i < 20; i++) {
    const a = norm[i]
    const b = factory.powers[i] ?? null
    if (a === null && b === null) continue
    if (a === null || b === null) return false
    if (Math.abs(a - b) > 0.001) return false
  }
  return true
}

export function resolvePowerCatalog(prefs?: Preferences | null): PowerCatalog {
  const hiddenSet = new Set((prefs?.power_table_hidden_builtins || []).map((id) => id.trim().toLowerCase()))
  const overrides = prefs?.power_table_overrides || {}
  const customList = prefs?.power_table_custom_methods || []

  const visibleMethods: ResolvedPowerMethod[] = []
  const hiddenBuiltins: ResolvedPowerMethod[] = []
  const byId = new Map<string, ResolvedPowerMethod>()

  for (const base of POWER_METHODS) {
    const ov = overrides[base.id]
    const mergedLabel = ov?.label?.trim() || base.label
    const mergedNote = ov ? (ov.wind_note ?? '').trim() : base.windNote
    const mergedPowers = ov ? normalizePowerArray(ov.powers) : [...base.powers]
    const isModified = Boolean(
      ov && !isSameAsFactoryPowerMethod({ label: mergedLabel, windNote: mergedNote, powers: mergedPowers }, base)
    )
    const isHidden = hiddenSet.has(base.id)
    const item: ResolvedPowerMethod = {
      id: base.id,
      label: mergedLabel,
      windNote: mergedNote,
      powers: mergedPowers,
      isBuiltin: true,
      isModified,
      isHidden,
      factory: base,
    }
    byId.set(item.id, item)
    if (isHidden) {
      hiddenBuiltins.push(item)
    } else {
      visibleMethods.push(item)
    }
  }

  for (const cm of customList) {
    const id = (cm.id || '').trim().toLowerCase()
    if (!id || byId.has(id)) continue
    const item: ResolvedPowerMethod = {
      id,
      label: (cm.label || '').trim() || id,
      windNote: (cm.wind_note || '').trim(),
      powers: normalizePowerArray(cm.powers),
      isBuiltin: false,
      isModified: false,
      isHidden: false,
    }
    byId.set(item.id, item)
    visibleMethods.push(item)
  }

  return { visibleMethods, hiddenBuiltins, byId }
}

export function resolveSelectedMethods(prefs?: Preferences | null): ResolvedPowerMethod[] {
  const catalog = resolvePowerCatalog(prefs)
  const rawIds = prefs?.power_table_methods
  const idList = rawIds !== undefined ? rawIds : DEFAULT_POWER_METHODS
  const set = new Set(idList)
  return catalog.visibleMethods.filter((m) => set.has(m.id))
}

export function resolveCoreDefaultMethodIds(prefs?: Preferences | null): string[] {
  const catalog = resolvePowerCatalog(prefs)
  const visibleIds = new Set(catalog.visibleMethods.map((m) => m.id))
  const core = DEFAULT_POWER_METHODS.filter((id) => visibleIds.has(id))
  if (core.length > 0) return core
  return catalog.visibleMethods.slice(0, 6).map((m) => m.id)
}

export function formatPowerCell(val: number | null | undefined): string {
  return val === null || val === undefined ? '—' : String(val)
}

export function parsePowerCellInput(raw: string): number | null | 'invalid' {
  const s = raw.trim()
  if (!s || s === '-' || s === '—' || s === '--' || s.toLowerCase() === 'null' || s.toLowerCase() === 'x') {
    return null
  }
  const n = Number(s)
  if (!Number.isFinite(n) || n < 0 || n > 100) {
    return 'invalid'
  }
  return Math.round(n * 100) / 100
}

export function parseBulkPowersText(raw: string): { powers: Array<number | null>; count: number } | { error: string } {
  const trimmed = raw.trim()
  if (!trimmed) {
    return { error: '请输入 1–20 距的力度数值（空格、逗号或制表符分隔）' }
  }
  const tokens = trimmed.split(/[\s,，、;；|]+/).filter(Boolean)
  if (tokens.length === 0) {
    return { error: '未识别到有效力度数值' }
  }
  const powers: Array<number | null> = Array.from({ length: 20 }, () => null)
  const limit = Math.min(20, tokens.length)
  for (let i = 0; i < limit; i++) {
    const parsed = parsePowerCellInput(tokens[i])
    if (parsed === 'invalid') {
      return { error: `第 ${i + 1} 距「${tokens[i]}」不是 0–100 之间的有效数值（空缺请用 - 或 — 表示）` }
    }
    powers[i] = parsed
  }
  return { powers, count: limit }
}

export function createCustomPowerMethodId(existingIds: Iterable<string>): string {
  const used = new Set<string>()
  for (const id of existingIds) used.add(id.toLowerCase())
  const base = `custom_${Date.now().toString(36)}`
  if (!used.has(base)) return base
  for (let i = 1; i < 1000; i++) {
    const cand = `${base}_${i}`
    if (!used.has(cand)) return cand
  }
  return `custom_${Math.random().toString(36).slice(2, 10)}`
}

export function toPowerMethodConfig(spec: {
  id: string
  label: string
  windNote: string
  powers: ReadonlyArray<number | null>
}): PowerMethodConfig {
  return {
    id: spec.id,
    label: spec.label.trim(),
    wind_note: spec.windNote.trim(),
    powers: normalizePowerArray(spec.powers),
  }
}
