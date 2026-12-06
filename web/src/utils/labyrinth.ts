import type { LabyrinthBuffSpec } from '../types'

export type SuitID = 1 | 2 | 3

export interface SuitMeta {
  id: SuitID
  name: string
  shortName: string
  crestIcon: number
  accentColor: string
  softBg: string
  softBorder: string
  badgeText: string
}

export const SUIT_MILESTONES = [10, 15, 20, 25, 30] as const

export const SUIT_META: Record<SuitID, SuitMeta> = {
  1: {
    id: 1,
    name: '强体套组',
    shortName: '强体',
    crestIcon: 31,
    accentColor: '#2563eb',
    softBg: 'rgba(37, 99, 235, 0.10)',
    softBorder: 'rgba(37, 99, 235, 0.34)',
    badgeText: '#1d4ed8',
  },
  2: {
    id: 2,
    name: '狂热套组',
    shortName: '狂热',
    crestIcon: 22,
    accentColor: '#d97706',
    softBg: 'rgba(217, 119, 6, 0.11)',
    softBorder: 'rgba(217, 119, 6, 0.36)',
    badgeText: '#b45309',
  },
  3: {
    id: 3,
    name: '血战套组',
    shortName: '血战',
    crestIcon: 36,
    accentColor: '#dc2626',
    softBg: 'rgba(220, 38, 38, 0.10)',
    softBorder: 'rgba(220, 38, 38, 0.34)',
    badgeText: '#b91c1c',
  },
}

export const SUIT_ORDER: SuitID[] = [1, 2, 3]

export const DEFAULT_LABYRINTH_CATALOG: LabyrinthBuffSpec[] = [
  // Suit 1: 强体 (7)
  { id: 1, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 1, skill_desc: '攻击+80', tips_desc: '可以用于组建强体技能套组' },
  { id: 3, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 3, skill_desc: '敏捷+80', tips_desc: '可以用于组建强体技能套组' },
  { id: 4, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 4, skill_desc: '幸运+80', tips_desc: '可以用于组建强体技能套组' },
  { id: 5, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 5, skill_desc: '攻击+5%', tips_desc: '可以用于组建强体技能套组' },
  { id: 6, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 38, skill_desc: '副本减伤+4%', tips_desc: '可以用于组建强体技能套组' },
  { id: 7, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 7, skill_desc: '敏捷+5%', tips_desc: '可以用于组建强体技能套组' },
  { id: 8, suit_id: 1, skill_type: 1, need_suit_count: 0, skill_icon: 8, skill_desc: '幸运+5%', tips_desc: '可以用于组建强体技能套组' },
  // Suit 2: 狂热 (4)
  { id: 9, suit_id: 2, skill_type: 1, need_suit_count: 0, skill_icon: 9, skill_desc: '伤害+45', tips_desc: '可以用于组建狂热技能套组' },
  { id: 10, suit_id: 2, skill_type: 1, need_suit_count: 0, skill_icon: 10, skill_desc: '暴击率+6%', tips_desc: '可以用于组建狂热技能套组' },
  { id: 11, suit_id: 2, skill_type: 1, need_suit_count: 0, skill_icon: 11, skill_desc: '伤害+4%', tips_desc: '可以用于组建狂热技能套组' },
  { id: 12, suit_id: 2, skill_type: 1, need_suit_count: 0, skill_icon: 12, skill_desc: '暴击伤害+8%', tips_desc: '可以用于组建狂热技能套组' },
  // Suit 3: 血战 (5)
  { id: 13, suit_id: 3, skill_type: 1, need_suit_count: 0, skill_icon: 37, skill_desc: '副本增伤+3%', tips_desc: '可以用于组建血战技能套组' },
  { id: 15, suit_id: 3, skill_type: 1, need_suit_count: 0, skill_icon: 15, skill_desc: '最大血量+800', tips_desc: '可以用于组建血战技能套组' },
  { id: 16, suit_id: 3, skill_type: 1, need_suit_count: 0, skill_icon: 16, skill_desc: '最大血量+8%', tips_desc: '可以用于组建血战技能套组' },
  { id: 17, suit_id: 3, skill_type: 1, need_suit_count: 0, skill_icon: 17, skill_desc: '回合恢复0.5%血量', tips_desc: '可以用于组建血战技能套组' },
  { id: 18, suit_id: 3, skill_type: 1, need_suit_count: 0, skill_icon: 18, skill_desc: '吸血+0.3%', tips_desc: '可以用于组建血战技能套组' },
  // Suit 2 tiers: 狂热
  { id: 19, suit_id: 2, skill_type: 2, need_suit_count: 10, skill_icon: 19, skill_desc: '狂热', tips_desc: '狂热10：伤害+225' },
  { id: 20, suit_id: 2, skill_type: 2, need_suit_count: 15, skill_icon: 20, skill_desc: '狂热', tips_desc: '狂热15：暴击率+30%,伤害+225' },
  { id: 21, suit_id: 2, skill_type: 2, need_suit_count: 20, skill_icon: 21, skill_desc: '狂热', tips_desc: '狂热20：伤害+25%,暴击率+30%,伤害+225' },
  { id: 22, suit_id: 2, skill_type: 2, need_suit_count: 25, skill_icon: 21, skill_desc: '狂热', tips_desc: '狂热25：暴击伤害+40%,伤害+25%,暴击率+30%,伤害+225' },
  { id: 23, suit_id: 2, skill_type: 2, need_suit_count: 30, skill_icon: 22, skill_desc: '狂热', tips_desc: '狂热30：暴击伤害+40%,伤害+50%,暴击率+30%,伤害+225' },
  // Suit 3 tiers: 血战
  { id: 24, suit_id: 3, skill_type: 2, need_suit_count: 10, skill_icon: 32, skill_desc: '血战', tips_desc: '血战10：吸血+1.5%' },
  { id: 25, suit_id: 3, skill_type: 2, need_suit_count: 15, skill_icon: 33, skill_desc: '血战', tips_desc: '血战15：副本增伤18%，吸血+1.5%' },
  { id: 26, suit_id: 3, skill_type: 2, need_suit_count: 20, skill_icon: 34, skill_desc: '血战', tips_desc: '血战20：血量上限+40%，副本增伤18%，吸血+1.5%' },
  { id: 27, suit_id: 3, skill_type: 2, need_suit_count: 25, skill_icon: 35, skill_desc: '血战', tips_desc: '血战25：开场扣除60%最大生命值，获得22%副本增伤，血量上限+40%，副本增伤18%，吸血+1.5%' },
  { id: 28, suit_id: 3, skill_type: 2, need_suit_count: 30, skill_icon: 36, skill_desc: '血战', tips_desc: '血战30：开场扣除60%最大生命值，获得22%副本增伤，该伤害每扣除1000点血量，额外增加50点伤害值。血量上限+40%，副本增伤18%，吸血+1.5%' },
  // Suit 1 tiers: 强体
  { id: 29, suit_id: 1, skill_type: 2, need_suit_count: 10, skill_icon: 27, skill_desc: '强体', tips_desc: '强体10：攻击+25%' },
  { id: 30, suit_id: 1, skill_type: 2, need_suit_count: 15, skill_icon: 28, skill_desc: '强体', tips_desc: '强体15：减伤+20%,攻击+25%' },
  { id: 31, suit_id: 1, skill_type: 2, need_suit_count: 20, skill_icon: 29, skill_desc: '强体', tips_desc: '强体20：敏捷+25%,减伤+20%,攻击+25%' },
  { id: 32, suit_id: 1, skill_type: 2, need_suit_count: 25, skill_icon: 30, skill_desc: '强体', tips_desc: '强体25：幸运+25%,敏捷+25%,减伤+20%,攻击+25%' },
  { id: 33, suit_id: 1, skill_type: 2, need_suit_count: 30, skill_icon: 31, skill_desc: '强体', tips_desc: '强体30：幸运+25%,敏捷+25%,减伤+20%,攻击+65%' },
]

// Concise incremental highlight for each synergy tier (what specifically unlocks/upgrades at this threshold)
export const TIER_HIGHLIGHT: Record<number, string> = {
  29: '攻击 +25%',
  30: '副本减伤 +20%',
  31: '敏捷 +25%',
  32: '幸运 +25%',
  33: '攻击 +25% → +65%（额外 +40%）',
  19: '伤害 +225',
  20: '暴击率 +30%',
  21: '伤害 +25%',
  22: '暴击伤害 +40%',
  23: '伤害 +25% → +50%（额外 +25%）',
  24: '吸血 +1.5%',
  25: '副本增伤 +18%',
  26: '血量上限 +40%',
  27: '开场扣 60% 最大血量，换 +22% 副本增伤',
  28: '开场扣血每 1000 点，额外 +50 伤害',
}

export function labyrinthIconUrl(iconId: number): string {
  return `/api/labyrinth/icon/${iconId}.png`
}

export function resolveCatalog(overrides?: LabyrinthBuffSpec[]): LabyrinthBuffSpec[] {
  if (!overrides || overrides.length === 0) return DEFAULT_LABYRINTH_CATALOG
  const map = new Map<number, LabyrinthBuffSpec>()
  for (const item of DEFAULT_LABYRINTH_CATALOG) map.set(item.id, item)
  for (const item of overrides) map.set(item.id, item)
  return Array.from(map.values()).sort((a, b) => a.id - b.id)
}

export function getSingleBuffsBySuit(catalog: LabyrinthBuffSpec[], suitId: SuitID): LabyrinthBuffSpec[] {
  return catalog.filter((c) => c.skill_type === 1 && c.suit_id === suitId)
}

export function getTierBuffsBySuit(catalog: LabyrinthBuffSpec[], suitId: SuitID): LabyrinthBuffSpec[] {
  return catalog
    .filter((c) => c.skill_type === 2 && c.suit_id === suitId)
    .sort((a, b) => a.need_suit_count - b.need_suit_count)
}

export interface SuitProgressInfo {
  suitId: SuitID
  meta: SuitMeta
  count: number
  activeTier: LabyrinthBuffSpec | null
  nextTier: LabyrinthBuffSpec | null
  needForNext: number
  canReachNext: boolean
  displayIcon: number
  tiers: Array<{
    spec: LabyrinthBuffSpec
    reached: boolean
    isNext: boolean
    need: number
    reachable: boolean
    highlight: string
  }>
}

export function computeSuitProgress(
  suitId: SuitID,
  count: number,
  remainingPicks: number,
  catalog: LabyrinthBuffSpec[]
): SuitProgressInfo {
  const meta = SUIT_META[suitId]
  const tiersRaw = getTierBuffsBySuit(catalog, suitId)

  let activeTier: LabyrinthBuffSpec | null = null
  let nextTier: LabyrinthBuffSpec | null = null
  for (const t of tiersRaw) {
    if (count >= t.need_suit_count) {
      activeTier = t
    } else if (!nextTier) {
      nextTier = t
    }
  }

  const needForNext = nextTier ? Math.max(0, nextTier.need_suit_count - count) : 0
  const canReachNext = nextTier ? remainingPicks >= needForNext : false
  const displayIcon = activeTier ? activeTier.skill_icon : (tiersRaw[0]?.skill_icon ?? meta.crestIcon)

  const tiers = tiersRaw.map((spec) => {
    const reached = count >= spec.need_suit_count
    const need = Math.max(0, spec.need_suit_count - count)
    return {
      spec,
      reached,
      isNext: nextTier?.id === spec.id,
      need,
      reachable: reached || remainingPicks >= need,
      highlight: TIER_HIGHLIGHT[spec.id] || stripTierPrefix(spec.tips_desc),
    }
  })

  return {
    suitId,
    meta,
    count,
    activeTier,
    nextTier,
    needForNext,
    canReachNext,
    displayIcon,
    tiers,
  }
}

export function stripTierPrefix(tipsDesc: string): string {
  const idx = tipsDesc.indexOf('：')
  return idx >= 0 ? tipsDesc.slice(idx + 1) : tipsDesc
}

export function formatPermille(val: number): string {
  const pct = val / 10
  return Number.isInteger(pct) ? `${pct}%` : `${pct.toFixed(1)}%`
}
