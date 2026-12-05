// Speed multiplier precision, piecewise slider curve, and magnetic snapping utilities.
//
// Precision rules:
//   - Range: [0.01, 256]
//   - Below 1.0 (0.01 ~ 0.99): 2 decimal places, 0.01 step
//   - At or above 1.0 (1.0 ~ 256.0): 1 decimal place, 0.1 step

export const MIN_SPEED = 0.01
export const MAX_SPEED = 256.0
export const DEFAULT_SPEED_PRESETS = [2, 5, 10, 256, 0.5, 0.25]

// Piecewise track knots:
//   [0.00 .. 0.28] -> 0.01 .. 1.00 (linear: every 0.01 step has uniform travel, 1.0x baseline at 28%)
//   [0.28 .. 0.64] -> 1.0  .. 10.0 (linear: generous 36% width for the primary 1x-10x speedup band)
//   [0.64 .. 0.84] -> 10.0 .. 50.0 (linear: 20% width)
//   [0.84 .. 1.00] -> 50.0 .. 256.0 (exponential curve to 256x)
export const SLIDER_ONE_X_POS = 0.28

const KNOT_10X = 0.64
const KNOT_50X = 0.84

export function normalizeSpeed(raw: number): number {
  if (!Number.isFinite(raw) || raw <= 0) return 2.0
  if (raw < MIN_SPEED) return MIN_SPEED
  if (raw > MAX_SPEED) return MAX_SPEED
  if (raw < 1.0) {
    const r = Math.round(raw * 100) / 100
    if (r >= 1.0) return 1.0
    return Math.max(MIN_SPEED, r)
  }
  const r = Math.round(raw * 10) / 10
  return Math.min(MAX_SPEED, r)
}

export function parseSpeedInput(text: string): number | null {
  const cleaned = text.trim().replace(/[xX×倍\s]+$/g, '')
  if (!cleaned) return null
  const val = Number(cleaned)
  if (!Number.isFinite(val) || val <= 0) return null
  return normalizeSpeed(val)
}

// Detailed readout string showing exact precision (<1: 2 decimals, >=1: 1 decimal; 100+ integer compact)
export function formatSpeedReadout(v: number): string {
  const n = normalizeSpeed(v)
  if (n < 1.0) return n.toFixed(2)
  if (n >= 100 && Number.isInteger(n)) return n.toFixed(0)
  return n.toFixed(1)
}

// Compact chip / badge string (e.g. "0.25×", "0.5×", "2×", "2.5×", "256×")
export function formatSpeedChip(v: number): string {
  const n = normalizeSpeed(v)
  if (n < 1.0) {
    return `${Number(n.toFixed(2))}×`
  }
  return Number.isInteger(n) ? `${n}×` : `${n.toFixed(1)}×`
}

export function stepSpeed(cur: number, dir: 1 | -1, coarse = false): number {
  const n = normalizeSpeed(cur)
  if (coarse) {
    if (n < 1.0) {
      const next = n + dir * 0.1
      if (dir > 0 && n < 1.0 && next > 1.0) return 1.0
      return normalizeSpeed(Math.max(MIN_SPEED, next))
    }
    if (n === 1.0 && dir < 0) return 0.9
    const delta = n < 10 ? 0.5 : 5.0
    const next = n + dir * delta
    if (dir < 0 && n > 1.0 && next < 1.0) return 1.0
    return normalizeSpeed(next)
  }

  // Fine single-unit step: 0.01 below 1.0, 0.1 at/above 1.0, seamless 0.99 <-> 1.0 crossover
  if (n < 1.0) {
    return normalizeSpeed(Math.max(MIN_SPEED, n + dir * 0.01))
  }
  if (n === 1.0 && dir < 0) {
    return 0.99
  }
  return normalizeSpeed(n + dir * 0.1)
}

export function speedToSliderT(speed: number): number {
  const v = normalizeSpeed(speed)
  if (v <= 1.0) {
    return ((v - MIN_SPEED) / (1.0 - MIN_SPEED)) * SLIDER_ONE_X_POS
  }
  if (v <= 10.0) {
    return SLIDER_ONE_X_POS + ((v - 1.0) / 9.0) * (KNOT_10X - SLIDER_ONE_X_POS)
  }
  if (v <= 50.0) {
    return KNOT_10X + ((v - 10.0) / 40.0) * (KNOT_50X - KNOT_10X)
  }
  const ratio = Math.log(v / 50.0) / Math.log(MAX_SPEED / 50.0)
  return Math.min(1.0, KNOT_50X + ratio * (1.0 - KNOT_50X))
}

export function sliderTToSpeed(rawT: number): number {
  const t = Math.max(0, Math.min(1, rawT))
  if (t <= SLIDER_ONE_X_POS) {
    const u = t / SLIDER_ONE_X_POS
    return normalizeSpeed(MIN_SPEED + u * (1.0 - MIN_SPEED))
  }
  if (t <= KNOT_10X) {
    const u = (t - SLIDER_ONE_X_POS) / (KNOT_10X - SLIDER_ONE_X_POS)
    return normalizeSpeed(1.0 + u * 9.0)
  }
  if (t <= KNOT_50X) {
    const u = (t - KNOT_10X) / (KNOT_50X - KNOT_10X)
    return normalizeSpeed(10.0 + u * 40.0)
  }
  const u = (t - KNOT_50X) / (1.0 - KNOT_50X)
  return normalizeSpeed(50.0 * Math.pow(MAX_SPEED / 50.0, u))
}

export interface SnapResult {
  speed: number
  t: number
  snapped: boolean
}

export function snapSliderT(
  rawT: number,
  presets: number[],
  disableSnap = false,
  snapRadius = 0.018
): SnapResult {
  const clamped = Math.max(0, Math.min(1, rawT))
  if (!disableSnap) {
    const anchors = [1.0, ...presets.map(normalizeSpeed)]
    let bestAnchor: number | null = null
    let bestDist = snapRadius + 1
    for (const a of anchors) {
      const at = speedToSliderT(a)
      const dist = Math.abs(clamped - at)
      if (dist <= snapRadius && dist < bestDist) {
        bestDist = dist
        bestAnchor = a
      }
    }
    if (bestAnchor !== null) {
      return {
        speed: bestAnchor,
        t: speedToSliderT(bestAnchor),
        snapped: true,
      }
    }
  }
  const speed = sliderTToSpeed(clamped)
  return {
    speed,
    t: speedToSliderT(speed),
    snapped: false,
  }
}

export function normalizePresetList(list: number[]): number[] {
  const seen = new Set<number>()
  const out: number[] = []
  for (const item of list) {
    if (!Number.isFinite(item) || item <= 0) continue
    const v = normalizeSpeed(item)
    const key = Math.round(v * 100)
    if (seen.has(key)) continue
    seen.add(key)
    out.push(v)
    if (out.length >= 9) break
  }
  return out
}

export interface SpeedHotkeyConflictPrefs {
  hotkey_toggle_speed?: string
  hotkey_toggle_guides?: string
  hotkey_toggle_power_table?: string
  hotkey_prev_session?: string
  hotkey_next_session?: string
}

// Returns a map from preset slot index (0..8, corresponding to Alt+1..Alt+9)
// to the feature label whose explicit hotkey currently occupies that Alt+digit binding.
export function getSpeedPresetHotkeyConflicts(prefs?: SpeedHotkeyConflictPrefs | null): Record<number, string> {
  const conflicts: Record<number, string> = {}
  if (!prefs) return conflicts
  const entries: Array<{ label: string; raw?: string }> = [
    { label: '变速开关', raw: prefs.hotkey_toggle_speed },
    { label: '辅助线开关', raw: prefs.hotkey_toggle_guides },
    { label: '力度表开关', raw: prefs.hotkey_toggle_power_table },
    { label: '上一个账号', raw: prefs.hotkey_prev_session },
    { label: '下一个账号', raw: prefs.hotkey_next_session },
  ]
  for (const item of entries) {
    const cleaned = (item.raw || '').replace(/\s+/g, '').toLowerCase()
    const m = /^alt\+([1-9])$/.exec(cleaned)
    if (!m) continue
    const slot = Number(m[1]) - 1
    if (!(slot in conflicts)) {
      conflicts[slot] = item.label
    }
  }
  return conflicts
}
