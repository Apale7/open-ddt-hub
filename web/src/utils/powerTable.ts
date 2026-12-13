import methods from './powerMethods.json'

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

export const DEFAULT_POWER_METHODS: string[] = ['70', '65', '60', '50', '30', '20']

export const POWER_METHODS: ReadonlyArray<PowerMethodSpec> = methods

export function resolveSelectedMethods(ids?: string[]): PowerMethodSpec[] {
  const list = ids ?? DEFAULT_POWER_METHODS
  const set = new Set(list)
  return POWER_METHODS.filter((m) => set.has(m.id))
}

export function formatPowerCell(val: number | null | undefined): string {
  return val === null || val === undefined ? '—' : String(val)
}
