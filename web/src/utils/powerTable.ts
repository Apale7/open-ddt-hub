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

export const POWER_METHODS: ReadonlyArray<PowerMethodSpec> = [
  {
    id: 'high_lob',
    label: '高抛',
    windNote: '90-距 ±2倍风',
    powers: [95, 95, 95, 95, 95, 95, 95.5, 95.5, 95.5, 95.7, 96, 96.2, 96.5, 96.5, 96.7, 97, 97.5, 97.8, 98, 98.5],
  },
  {
    id: 'half_lob',
    label: '半抛',
    windNote: '90-2距 ±2倍风',
    powers: [61, 61, 61.5, 62, 62, 62.3, 62.8, 63, 63.5, 64, null, null, null, null, null, null, null, null, null, null],
  },
  {
    id: '75',
    label: '75°',
    windNote: '顺+逆- 0.5风1°',
    powers: [19, 29, 36.5, 43, 49, 54.5, 60.2, 65, 70, 75, 79.5, 84, 88.5, 92.5, 96.7, null, null, null, null, null],
  },
  {
    id: '70',
    label: '70°',
    windNote: '顺+逆- 0.47风1°',
    powers: [17, 25, 31.5, 37, 42, 47, 51.5, 55.8, 60, 64, 67.5, 71, 74.5, 78, 82, 85, 88.8, 92, 95, 98.5],
  },
  {
    id: '65',
    label: '65°',
    windNote: '顺+逆- 0.44风1°',
    powers: [15, 22, 28, 33.5, 38, 42, 46.5, 50, 53.5, 57, 60.5, 63.5, 66.5, 69.5, 72.5, 75.5, 78.5, 81.5, 84.3, 87],
  },
  {
    id: '60',
    label: '60°',
    windNote: '顺+逆- 0.4风1°',
    powers: [14, 21, 26, 31, 35.5, 39, 42.8, 46.2, 49.5, 52.5, 55.5, 58.5, 61.5, 64, 67, 69.5, 72.2, 74.8, 77.5, 80],
  },
  {
    id: '55',
    label: '55°',
    windNote: '',
    powers: [13, 20, 25, 29.5, 33.5, 37.5, 40.7, 44, 47, 50, 53, 55.5, 58, 61, 63.5, 65.5, 68, 70.2, 73, 75],
  },
  {
    id: '50',
    label: '50°',
    windNote: '',
    powers: [13, 19, 24.5, 28.5, 32.5, 36, 39.2, 42.2, 45.5, 48, 51, 53.5, 56, 58.5, 61, 63, 65.5, 67.5, 70, 72],
  },
  {
    id: '40',
    label: '40°',
    windNote: '',
    powers: [12, 18, 24, 28, 32, 35.5, 38.5, 41.5, 44, 47, 50, 52, 54.5, 57, 59, 61.5, 63.5, 65.8, 68, 70],
  },
  {
    id: '30',
    label: '30°',
    windNote: '',
    powers: [13, 20, 25, 29.5, 33.5, 37, 40.2, 43.3, 46.5, 49, 52, 54.5, 57, 59.5, 61.5, 64, 66, 68.2, 70.5, 72.5],
  },
  {
    id: '20',
    label: '20°',
    windNote: '顺-逆+ 3风1°',
    powers: [14, 22, 28, 33, 38, 42, 45.5, 49.2, 52.5, 56, 59, 62, 64.5, 67, 69.5, 72, 74.5, 77, 79.5, 81.5],
  },
  {
    id: '15',
    label: '15°',
    windNote: '',
    powers: [16, 24, 31, 37, 42, 47, 51, 55, 58.5, 62, 65.5, 69, 72, 75, 78, 80.5, 83.5, 87, 89, 91],
  },
  {
    id: '10',
    label: '10°',
    windNote: '',
    powers: [17, 28, 36, 43, 50, 55, 60, 65, 69.5, 74, 78, 82, 85.5, 89, 92.5, 95.5, 99, null, null, null],
  },
]

export function resolveSelectedMethods(ids?: string[]): PowerMethodSpec[] {
  const list = ids ?? DEFAULT_POWER_METHODS
  const set = new Set(list)
  return POWER_METHODS.filter((m) => set.has(m.id))
}

export function formatPowerCell(val: number | null | undefined): string {
  return val === null || val === undefined ? '—' : String(val)
}
