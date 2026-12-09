<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { syncAppTheme } from '../theme/engine'
import type { AppState, LabyrinthBuffSpec, LabyrinthState, Preferences, SessionView } from '../types'
import {
  SUIT_META,
  SUIT_ORDER,
  TIER_HIGHLIGHT,
  computeSuitProgress,
  formatPermille,
  getSingleBuffsBySuit,
  labyrinthIconUrl,
  resolveCatalog,
  stripTierPrefix,
  type SuitID,
} from '../utils/labyrinth'

const state = ref<AppState | null>(null)
const activeTab = ref<'live' | 'guide'>('live')
const showZeroSingles = ref(false)
const singlesExpanded = ref(true)
const brokenIcons = ref<Record<number, boolean>>({})

let es: EventSource | null = null

function disconnectSSE() {
  es?.close()
  es = null
}

function connectSSE() {
  if (document.hidden) return
  disconnectSSE()
  es = new EventSource('/api/events?lite=1')
  es.addEventListener('state', (ev) => {
    try {
      state.value = JSON.parse((ev as MessageEvent).data) as AppState
    } catch {
      // ignore malformed event
    }
  })
  es.onerror = () => {
    window.setTimeout(() => {
      if (!document.hidden && !state.value) {
        api.getState().then((s) => (state.value = s)).catch(() => {})
      }
    }, 1000)
  }
}

function onLabyrinthVisibilityChange() {
  if (document.hidden) {
    disconnectSSE()
  } else {
    connectSSE()
  }
}

onMounted(async () => {
  document.addEventListener('visibilitychange', onLabyrinthVisibilityChange)
  try {
    state.value = await api.getState()
  } catch {
    // wait for SSE
  }
  connectSSE()
})

watch(
  () => state.value,
  (next) => {
    if (next) {
      void syncAppTheme(next, { allowCustomCSS: true, allowWallpaper: false })
    }
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', onLabyrinthVisibilityChange)
  disconnectSSE()
})

const prefs = computed<Preferences | undefined>(() => state.value?.preferences)
const floatTopmost = computed(() => prefs.value?.labyrinth_float_topmost ?? true)
const autoOpen = computed(() => prefs.value?.labyrinth_auto_open ?? false)

const sessions = computed<SessionView[]>(() => state.value?.sessions ?? [])

const activeSession = computed<SessionView | null>(() => {
  const list = sessions.value
  if (list.length === 0) return null
  const actId = state.value?.active_session_id
  const exact = list.find((s) => s.id === actId)
  if (exact) return exact
  return list.find((s) => s.active) ?? list[0]
})

const lab = computed<LabyrinthState | null>(() => activeSession.value?.labyrinth ?? null)
const hasData = computed(() => !!lab.value?.has_data)
const hasBuffData = computed(() => !!lab.value?.has_buff_data)

const catalog = computed<LabyrinthBuffSpec[]>(() => resolveCatalog(lab.value?.catalog_overrides))
const catalogById = computed(() => {
  const m = new Map<number, LabyrinthBuffSpec>()
  for (const it of catalog.value) m.set(it.id, it)
  return m
})

const suitCounts = computed<[number, number, number]>(() => lab.value?.suit_counts ?? [0, 0, 0])
const remainingPicks = computed(() => (lab.value ? lab.value.remaining_picks : 59))
const curFloor = computed(() => lab.value?.cur_floor ?? 0)
const pickedTotal = computed(() => lab.value?.picked_total ?? 0)

const suitProgressList = computed(() =>
  SUIT_ORDER.map((sid) => computeSuitProgress(sid, suitCounts.value[sid - 1] ?? 0, remainingPicks.value, catalog.value))
)

const singleCountsMap = computed<Record<number, number>>(() => {
  const out: Record<number, number> = {}
  const raw = lab.value?.single_counts
  if (!raw) return out
  for (const [k, v] of Object.entries(raw)) {
    const id = Number(k)
    if (Number.isFinite(id) && v > 0) out[id] = v
  }
  return out
})

const offerCards = computed(() => {
  if (!lab.value?.selecting || !lab.value.offer_buff_ids?.length) return []
  const selIdx = lab.value.selected_index ?? 0
  return lab.value.offer_buff_ids.map((bid, idx) => {
    const spec = catalogById.value.get(bid)
    const suitId = (spec?.suit_id ?? 1) as SuitID
    const meta = SUIT_META[suitId] ?? SUIT_META[1]
    const curCnt = suitCounts.value[suitId - 1] ?? 0
    // If already selected, curCnt was already incremented for the chosen card; show actual state cleanly
    const isChosen = selIdx === idx + 1
    const projectedCnt = selIdx > 0 ? curCnt : curCnt + 1
    const unlockTier =
      selIdx === 0
        ? catalog.value.find(
            (c) => c.skill_type === 2 && c.suit_id === suitId && c.need_suit_count === projectedCnt
          ) ?? null
        : null
    const nextTier =
      catalog.value
        .filter((c) => c.skill_type === 2 && c.suit_id === suitId && c.need_suit_count > projectedCnt)
        .sort((a, b) => a.need_suit_count - b.need_suit_count)[0] ?? null
    const needAfter = nextTier ? nextTier.need_suit_count - projectedCnt : 0
    const remAfter = Math.max(0, remainingPicks.value - (selIdx > 0 ? 0 : 1))
    return {
      index: idx + 1,
      buffId: bid,
      spec,
      suitId,
      meta,
      isChosen,
      curCnt,
      projectedCnt,
      unlockTier,
      nextTier,
      needAfter,
      reachableAfter: !nextTier || remAfter >= needAfter,
    }
  })
})

const statItems = computed(() => {
  const t = lab.value?.totals
  if (!t) return []
  const items: Array<{ label: string; main: string; sub?: string; accent?: boolean; muted?: boolean }> = [
    {
      label: '攻击',
      main: `+${t.attack_flat}`,
      sub: `+${t.attack_rate}%`,
      muted: t.attack_flat === 0 && t.attack_rate === 0,
    },
    {
      label: '副本增伤',
      main: `+${t.add_damage_rate}%`,
      accent: t.add_damage_rate > 0,
      muted: t.add_damage_rate === 0,
    },
    {
      label: '副本减伤',
      main: `+${t.reduce_damage_rate}%`,
      muted: t.reduce_damage_rate === 0,
    },
    {
      label: '伤害',
      main: `+${t.damage_flat}`,
      sub: `+${t.damage_rate}%`,
      accent: t.damage_flat > 0 || t.damage_rate > 0,
      muted: t.damage_flat === 0 && t.damage_rate === 0,
    },
    {
      label: '暴击率',
      main: `+${t.crit_rate}%`,
      accent: t.crit_rate > 0,
      muted: t.crit_rate === 0,
    },
    {
      label: '暴击伤害',
      main: `+${t.crit_damage}%`,
      accent: t.crit_damage > 0,
      muted: t.crit_damage === 0,
    },
    {
      label: '敏捷',
      main: `+${t.agility_flat}`,
      sub: `+${t.agility_rate}%`,
      muted: t.agility_flat === 0 && t.agility_rate === 0,
    },
    {
      label: '幸运',
      main: `+${t.luck_flat}`,
      sub: `+${t.luck_rate}%`,
      muted: t.luck_flat === 0 && t.luck_rate === 0,
    },
    {
      label: '最大血量',
      main: `+${t.hp_flat}`,
      sub: `+${t.hp_rate}%`,
      muted: t.hp_flat === 0 && t.hp_rate === 0,
    },
    {
      label: '吸血',
      main: `+${formatPermille(t.vampire_permille)}`,
      sub: '隐含属性',
      accent: t.vampire_permille > 0,
      muted: t.vampire_permille === 0,
    },
    {
      label: '回合回血',
      main: `+${formatPermille(t.turn_recover_permille)}`,
      sub: '隐含属性',
      muted: t.turn_recover_permille === 0,
    },
    {
      label: '护甲',
      main: `+${t.armor_flat}`,
      sub: `+${t.armor_rate}%`,
      muted: t.armor_flat === 0 && t.armor_rate === 0,
    },
  ]
  return items
})

const groupedSingles = computed(() =>
  SUIT_ORDER.map((sid) => {
    const all = getSingleBuffsBySuit(catalog.value, sid).map((spec) => ({
      spec,
      count: singleCountsMap.value[spec.id] ?? 0,
    }))
    const visible = showZeroSingles.value ? all : all.filter((x) => x.count > 0)
    return {
      suitId: sid,
      meta: SUIT_META[sid],
      all,
      visible,
      pickedCount: all.reduce((acc, x) => acc + x.count, 0),
    }
  })
)

const totalPickedSingles = computed(() =>
  groupedSingles.value.reduce((acc, g) => acc + g.pickedCount, 0)
)

const sourceBadge = computed(() => {
  const src = lab.value?.suit_count_source
  if (src === 'server_select') return { text: '实时直连', cls: 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)]' }
  if (src === 'exact_deduced') return { text: '精确还原', cls: 'bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)]' }
  if (src === 'estimated') return { text: '估算校准中', cls: 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)]' }
  return null
})

const sessionLabel = computed(() => {
  const s = activeSession.value
  if (!s) return '未登录账号'
  const name = s.role_nick || s.remark || s.username
  return s.server_short ? `${name} · ${s.server_short}` : name
})

const hpPercent = computed(() => {
  if (!lab.value?.max_hp || lab.value.max_hp <= 0) return 0
  return Math.max(0, Math.min(100, Math.round(((lab.value.cur_hp ?? 0) / lab.value.max_hp) * 100)))
})

function onIconErr(iconId: number) {
  brokenIcons.value = { ...brokenIcons.value, [iconId]: true }
}

async function patchPref(patch: Partial<Preferences>) {
  try {
    await api.updatePreferences(patch)
  } catch {
    // ignore transient error
  }
}

function toggleTopmost() {
  patchPref({ labyrinth_float_topmost: !floatTopmost.value })
}

function toggleAutoOpen() {
  patchPref({ labyrinth_auto_open: !autoOpen.value })
}
</script>

<template>
  <div
    data-ddt-part="labyrinth"
    class="w-full h-full flex flex-col bg-[var(--ddt-bg-panel)] text-[var(--ddt-text-primary)] select-none overflow-hidden"
  >
    <!-- Top Compact Toolbar -->
    <div
      data-ddt-part="labyrinth-toolbar"
      class="h-[34px] px-2.5 bg-[var(--ddt-bg-toolbar)] border-b border-[var(--ddt-border)] flex items-center justify-between gap-2 shrink-0"
    >
      <div class="flex items-center gap-2 min-w-0">
        <Icon name="layers" :size="14" class="text-[var(--ddt-accent)] shrink-0" />
        <span class="font-semibold text-[12px] text-[var(--ddt-text-primary)] shrink-0">秘境助手</span>
        <span
          class="text-[11px] text-[var(--ddt-text-muted)] truncate max-w-[140px]"
          :title="sessionLabel"
        >
          {{ sessionLabel }}
        </span>
      </div>

      <div class="flex items-center gap-1.5 shrink-0">
        <!-- Segmented Tab Control -->
        <div
          class="inline-flex rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] p-[1px]"
        >
          <button
            type="button"
            class="h-[20px] px-2 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
            :class="
              activeTab === 'live'
                ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-semibold shadow-xs'
                : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            @click="activeTab = 'live'"
          >
            实时追踪
          </button>
          <button
            type="button"
            class="h-[20px] px-2 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
            :class="
              activeTab === 'guide'
                ? 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] font-semibold shadow-xs'
                : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            @click="activeTab = 'guide'"
          >
            羁绊图鉴
          </button>
        </div>

        <button
          type="button"
          class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
          :class="
            autoOpen
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
              : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
          "
          :title="autoOpen ? '进入秘境或过关选 Buff 时自动弹出浮窗：开' : '进入秘境或过关选 Buff 时自动弹出浮窗：关（默认手动开关）'"
          @click="toggleAutoOpen"
        >
          自动弹出
        </button>

        <button
          type="button"
          class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] flex items-center gap-1 cursor-pointer transition"
          :class="
            floatTopmost
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
              : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
          "
          :title="floatTopmost ? '窗口置顶：开（点击取消置顶）' : '窗口置顶：关（点击始终置顶）'"
          @click="toggleTopmost"
        >
          <Icon name="pin" :size="11" />
          <span>置顶</span>
        </button>
      </div>
    </div>

    <!-- Main Scrollable Body -->
    <div class="flex-1 min-h-0 overflow-y-auto thin-scroll p-2.5 space-y-2.5">
      <!-- ==================== TAB 1: LIVE TRACKER ==================== -->
      <template v-if="activeTab === 'live'">
        <!-- Run Status Header Card -->
        <div
          class="px-3 py-2 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] flex flex-wrap items-center justify-between gap-2"
        >
          <div class="flex items-center gap-2.5 flex-wrap">
            <div class="flex items-baseline gap-1 tabular-nums">
              <span class="text-[11px] text-[var(--ddt-text-muted)]">当前层数</span>
              <span class="text-[16px] font-bold text-[var(--ddt-text-primary)]">{{ curFloor }}</span>
              <span class="text-[11px] text-[var(--ddt-text-muted)]">/ 60</span>
            </div>

            <span
              class="px-2 py-0.5 rounded-full text-[11px] font-medium tabular-nums"
              :class="
                !hasData
                  ? 'bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-muted)]'
                  : remainingPicks > 0
                    ? 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)]'
                    : 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)]'
              "
            >
              {{ !hasData ? '等待同步' : remainingPicks > 0 ? `剩余 ${remainingPicks} 次选 Buff` : '已满 59 选' }}
            </span>

            <span
              v-if="sourceBadge"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium"
              :class="sourceBadge.cls"
              :title="
                lab?.suit_count_source === 'server_select'
                  ? '来自过关三选一服务端权威套组计数'
                  : '由打开秘境面板时的全量 Buff 包数学精确还原'
              "
            >
              {{ sourceBadge.text }}
            </span>
          </div>

          <div class="flex items-center gap-2.5 text-[11px] text-[var(--ddt-text-secondary)] tabular-nums">
            <div v-if="lab?.max_hp" class="flex items-center gap-1.5" :title="`当前血量 ${lab.cur_hp ?? 0} / ${lab.max_hp}`">
              <span class="text-[var(--ddt-text-muted)]">血量</span>
              <div class="w-[56px] h-[6px] rounded-full bg-[var(--ddt-bg-subtle)] overflow-hidden border border-[var(--ddt-border)]">
                <div class="h-full bg-[#16a34a] transition-all" :style="{ width: `${hpPercent}%` }" />
              </div>
              <span class="font-mono text-[10px]">{{ hpPercent }}%</span>
            </div>
            <span v-if="lab?.max_floor" class="text-[var(--ddt-text-muted)]">最高 {{ lab.max_floor }}层</span>
          </div>
        </div>

        <!-- Waiting Hint Banner when not synced yet -->
        <div
          v-if="!hasBuffData"
          class="px-3 py-2 rounded-[var(--ddt-radius-md)] border border-dashed border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] text-[11px] text-[var(--ddt-text-secondary)] flex items-center justify-between gap-2"
        >
          <span>
            进入游戏内「<strong>勇士秘境</strong>」面板或过关选 Buff 时将自动同步实时套组计数与总属性。
          </span>
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
            @click="activeTab = 'guide'"
          >
            先看图鉴
          </button>
        </div>

        <!-- Live 3-Choice Buff Selection Helper (appears when post-stage popup is active) -->
        <div
          v-if="offerCards.length > 0"
          class="p-2.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] space-y-2"
        >
          <div class="flex items-center justify-between text-[11px]">
            <span class="font-semibold text-[var(--ddt-text-on-active)]">
              当前三选一参考（第 {{ curFloor }} 层）
            </span>
            <span class="text-[10px] text-[var(--ddt-text-secondary)]">
              {{ lab?.selected_index ? '已确认选择，计数已即时更新' : '标注了选后各套组变化' }}
            </span>
          </div>
          <div class="grid grid-cols-3 gap-2">
            <div
              v-for="card in offerCards"
              :key="card.index"
              class="p-2 rounded-[var(--ddt-radius-sm)] border bg-[var(--ddt-bg-card)] flex flex-col gap-1.5 transition"
              :class="
                card.isChosen
                  ? 'border-[#16a34a] ring-1 ring-[#16a34a]'
                  : card.unlockTier
                    ? 'border-[var(--ddt-accent)]'
                    : 'border-[var(--ddt-border)]'
              "
            >
              <div class="flex items-center gap-1.5 min-w-0">
                <img
                  v-if="card.spec && !brokenIcons[card.spec.skill_icon]"
                  :src="labyrinthIconUrl(card.spec.skill_icon)"
                  class="w-[26px] h-[26px] rounded-[4px] object-contain bg-[var(--ddt-bg-subtle)] shrink-0"
                  alt=""
                  @error="onIconErr(card.spec.skill_icon)"
                />
                <div class="min-w-0 flex-1">
                  <div class="text-[11px] font-semibold text-[var(--ddt-text-primary)] truncate">
                    {{ card.spec?.skill_desc || `Buff #${card.buffId}` }}
                  </div>
                  <div class="flex items-center gap-1 mt-0.5">
                    <span
                      class="px-1 py-0 rounded text-[10px] font-medium"
                      :style="{ background: card.meta.softBg, color: card.meta.accentColor }"
                    >
                      {{ card.meta.shortName }}
                    </span>
                    <span class="text-[10px] font-mono text-[var(--ddt-text-secondary)] tabular-nums">
                      {{ card.isChosen ? `${card.curCnt}/30` : `${card.curCnt}→${card.projectedCnt}` }}
                    </span>
                  </div>
                </div>
              </div>

              <div
                v-if="card.isChosen"
                class="text-[10px] font-semibold text-[#16a34a]"
              >
                ✓ 本关已选
              </div>
              <div
                v-else-if="card.unlockTier"
                class="text-[10px] font-semibold text-[var(--ddt-text-on-active)]"
              >
                ★ 选后立即激活 {{ card.meta.shortName }}{{ card.unlockTier.need_suit_count }}
              </div>
              <div
                v-else-if="card.nextTier"
                class="text-[10px] tabular-nums"
                :class="card.reachableAfter ? 'text-[var(--ddt-text-secondary)]' : 'text-[var(--ddt-text-muted)] line-through'"
              >
                选后距 {{ card.nextTier.need_suit_count }} 差 {{ card.needAfter }}{{ card.reachableAfter ? '' : '（剩关不够）' }}
              </div>
              <div v-else class="text-[10px] text-[var(--ddt-text-muted)]">
                该套组已满 30 档
              </div>
            </div>
          </div>
        </div>

        <!-- Core Hero: 3 Suit Synergy Counter Cards -->
        <div class="grid grid-cols-3 gap-2">
          <div
            v-for="sp in suitProgressList"
            :key="sp.suitId"
            class="p-2.5 rounded-[var(--ddt-radius-md)] border bg-[var(--ddt-bg-card)] flex flex-col gap-2"
            :style="{
              borderColor: sp.activeTier ? sp.meta.softBorder : 'var(--ddt-border)',
            }"
          >
            <!-- Top Row: Official Crest + Name + Big Count -->
            <div class="flex items-center gap-2 min-w-0">
              <div
                class="w-[34px] h-[34px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center shrink-0 overflow-hidden"
                :style="{ background: sp.meta.softBg, borderColor: sp.meta.softBorder }"
              >
                <img
                  v-if="!brokenIcons[sp.displayIcon]"
                  :src="labyrinthIconUrl(sp.displayIcon)"
                  class="w-[30px] h-[30px] object-contain"
                  :class="sp.activeTier ? '' : 'opacity-60 grayscale-[35%]'"
                  alt=""
                  @error="onIconErr(sp.displayIcon)"
                />
                <span v-else class="text-[12px] font-bold" :style="{ color: sp.meta.accentColor }">
                  {{ sp.meta.shortName.slice(0, 1) }}
                </span>
              </div>

              <div class="min-w-0 flex-1">
                <div class="flex items-center justify-between gap-1">
                  <span class="text-[12px] font-semibold text-[var(--ddt-text-primary)]">{{ sp.meta.shortName }}</span>
                  <span
                    class="text-[10px] px-1.5 py-[1px] rounded-full font-medium shrink-0"
                    :style="
                      sp.activeTier
                        ? { background: sp.meta.softBg, color: sp.meta.accentColor }
                        : { background: 'var(--ddt-bg-subtle)', color: 'var(--ddt-text-muted)' }
                    "
                  >
                    {{ sp.activeTier ? `${sp.activeTier.need_suit_count}档` : '未激活' }}
                  </span>
                </div>
                <div class="flex items-baseline gap-0.5 tabular-nums mt-0.5">
                  <span class="text-[20px] leading-none font-bold" :style="{ color: sp.count > 0 ? sp.meta.accentColor : 'var(--ddt-text-primary)' }">
                    {{ sp.count }}
                  </span>
                  <span class="text-[11px] text-[var(--ddt-text-muted)]">/ 30</span>
                </div>
              </div>
            </div>

            <!-- 5-Milestone Segmented Track (10 / 15 / 20 / 25 / 30) -->
            <div class="space-y-1">
              <div class="h-[5px] w-full rounded-full bg-[var(--ddt-bg-subtle)] overflow-hidden">
                <div
                  class="h-full rounded-full transition-all duration-300"
                  :style="{
                    width: `${Math.min(100, Math.round((sp.count / 30) * 100))}%`,
                    background: sp.meta.accentColor,
                  }"
                />
              </div>
              <div class="grid grid-cols-5 gap-0.5 text-center tabular-nums">
                <span
                  v-for="t in sp.tiers"
                  :key="t.spec.id"
                  class="text-[10px] leading-[15px] rounded-[3px] font-mono transition"
                  :style="
                    t.reached
                      ? { background: sp.meta.accentColor, color: '#ffffff', fontWeight: 700 }
                      : t.isNext && t.reachable
                        ? { background: sp.meta.softBg, color: sp.meta.accentColor, fontWeight: 600 }
                        : {}
                  "
                  :class="
                    !t.reached && !(t.isNext && t.reachable)
                      ? t.reachable
                        ? 'text-[var(--ddt-text-muted)] bg-[var(--ddt-bg-subtle)]'
                        : 'text-[var(--ddt-text-muted)] opacity-40 line-through'
                      : ''
                  "
                  :title="`${sp.meta.shortName}${t.spec.need_suit_count}：${t.highlight}`"
                >
                  {{ t.spec.need_suit_count }}
                </span>
              </div>
            </div>

            <!-- Strategy Callout -->
            <div class="pt-1 border-t border-[var(--ddt-border-subtle)] text-[11px] leading-snug min-h-[32px]">
              <template v-if="sp.nextTier">
                <div
                  class="font-medium tabular-nums"
                  :style="sp.canReachNext && sp.needForNext <= 3 ? { color: sp.meta.accentColor } : undefined"
                  :class="
                    !sp.canReachNext
                      ? 'text-[var(--ddt-text-muted)]'
                      : sp.needForNext > 3
                        ? 'text-[var(--ddt-text-primary)]'
                        : ''
                  "
                >
                  <template v-if="sp.canReachNext">
                    差 <strong>{{ sp.needForNext }}</strong> 个激活 {{ sp.meta.shortName }}{{ sp.nextTier.need_suit_count }}
                  </template>
                  <template v-else>
                    距 {{ sp.nextTier.need_suit_count }} 差 {{ sp.needForNext }}（剩关不足）
                  </template>
                </div>
                <div class="text-[10px] text-[var(--ddt-text-muted)] truncate" :title="TIER_HIGHLIGHT[sp.nextTier.id]">
                  {{ TIER_HIGHLIGHT[sp.nextTier.id] }}
                </div>
              </template>
              <template v-else>
                <div class="font-semibold text-[#16a34a]">已满 30 档终极羁绊</div>
                <div class="text-[10px] text-[var(--ddt-text-muted)] truncate">
                  {{ TIER_HIGHLIGHT[sp.activeTier!.id] }}
                </div>
              </template>
            </div>
          </div>
        </div>

        <!-- Total Accumulated Buff Effects -->
        <div class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] overflow-hidden">
          <div class="px-3 py-1.5 bg-[var(--ddt-bg-section-header)] border-b border-[var(--ddt-border)] flex items-center justify-between">
            <span class="text-[11px] font-semibold text-[var(--ddt-text-primary)]">当前总 Buff 效果（单选 + 羁绊合计）</span>
            <span class="text-[10px] text-[var(--ddt-text-muted)] tabular-nums">已统计 {{ pickedTotal }} 项</span>
          </div>
          <div class="p-2 grid grid-cols-3 gap-1.5 tabular-nums">
            <div
              v-for="item in statItems"
              :key="item.label"
              class="px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-subtle)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-1"
              :class="item.muted ? 'opacity-50' : ''"
            >
              <span class="text-[11px] text-[var(--ddt-text-secondary)] shrink-0">{{ item.label }}</span>
              <div class="flex items-baseline gap-1 font-mono text-[11px] font-semibold text-right min-w-0">
                <span :class="item.accent ? 'text-[var(--ddt-accent)]' : 'text-[var(--ddt-text-primary)]'">
                  {{ item.main }}
                </span>
                <span
                  v-if="item.sub && item.sub !== '隐含属性'"
                  class="text-[10px] text-[#16a34a]"
                >
                  {{ item.sub }}
                </span>
              </div>
            </div>
          </div>
        </div>

        <!-- Picked Individual Buff Breakdown (16 types) -->
        <div class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] overflow-hidden">
          <div
            class="px-3 py-1.5 bg-[var(--ddt-bg-section-header)] border-b border-[var(--ddt-border)] flex items-center justify-between gap-2 cursor-pointer"
            @click="singlesExpanded = !singlesExpanded"
          >
            <div class="flex items-center gap-1.5">
              <Icon :name="singlesExpanded ? 'chev-down' : 'chev-right'" :size="12" class="text-[var(--ddt-text-muted)]" />
              <span class="text-[11px] font-semibold text-[var(--ddt-text-primary)]">
                各单选 Buff 计数明细（16 种）
              </span>
            </div>
            <label
              class="flex items-center gap-1 text-[10px] text-[var(--ddt-text-secondary)] cursor-pointer"
              @click.stop
            >
              <input v-model="showZeroSingles" type="checkbox" class="accent-[var(--ddt-accent)] cursor-pointer" />
              <span>显示 0 次项</span>
            </label>
          </div>

          <div v-if="singlesExpanded" class="p-2.5 space-y-2">
            <div
              v-if="totalPickedSingles === 0 && !showZeroSingles"
              class="py-3 text-center text-[11px] text-[var(--ddt-text-muted)]"
            >
              暂无单选明细（打开秘境面板后自动解析，或勾选右上角「显示 0 次项」）
            </div>
            <template v-else>
              <div
                v-for="grp in groupedSingles"
                :key="grp.suitId"
                v-show="grp.visible.length > 0"
                class="space-y-1"
              >
                <div class="flex items-center justify-between text-[11px]">
                  <span class="font-semibold" :style="{ color: grp.meta.accentColor }">{{ grp.meta.shortName }}</span>
                  <span class="text-[10px] text-[var(--ddt-text-muted)] tabular-nums">共 {{ grp.pickedCount }} 个</span>
                </div>
                <div class="flex flex-wrap gap-1.5">
                  <div
                    v-for="entry in grp.visible"
                    :key="entry.spec.id"
                    class="px-1.5 py-1 rounded-[var(--ddt-radius-sm)] border flex items-center gap-1.5 text-[11px] tabular-nums"
                    :class="
                      entry.count > 0
                        ? 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)]'
                        : 'bg-[var(--ddt-bg-panel)] border-[var(--ddt-border-subtle)] text-[var(--ddt-text-muted)] opacity-55'
                    "
                  >
                    <img
                      v-if="!brokenIcons[entry.spec.skill_icon]"
                      :src="labyrinthIconUrl(entry.spec.skill_icon)"
                      class="w-[18px] h-[18px] rounded-[3px] object-contain shrink-0"
                      alt=""
                      @error="onIconErr(entry.spec.skill_icon)"
                    />
                    <span>{{ entry.spec.skill_desc }}</span>
                    <span
                      class="px-1 rounded text-[10px] font-mono font-bold"
                      :style="entry.count > 0 ? { background: grp.meta.softBg, color: grp.meta.accentColor } : undefined"
                    >
                      ×{{ entry.count }}
                    </span>
                  </div>
                </div>
              </div>
            </template>
          </div>
        </div>
      </template>

      <!-- ==================== TAB 2: SYNERGY GUIDE ==================== -->
      <template v-else>
        <div
          v-for="sp in suitProgressList"
          :key="sp.suitId"
          class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] overflow-hidden"
        >
          <!-- Suit Section Header -->
          <div
            class="px-3 py-2 border-b border-[var(--ddt-border)] flex items-center justify-between gap-2"
            :style="{ background: sp.meta.softBg }"
          >
            <div class="flex items-center gap-2">
              <img
                v-if="!brokenIcons[sp.meta.crestIcon]"
                :src="labyrinthIconUrl(sp.meta.crestIcon)"
                class="w-[24px] h-[24px] object-contain shrink-0"
                alt=""
                @error="onIconErr(sp.meta.crestIcon)"
              />
              <span class="font-bold text-[13px]" :style="{ color: sp.meta.accentColor }">
                {{ sp.meta.name }}
              </span>
            </div>
            <div class="flex items-center gap-2 text-[11px] tabular-nums">
              <span v-if="hasBuffData" class="font-mono font-bold" :style="{ color: sp.meta.accentColor }">
                当前 {{ sp.count }} / 30
              </span>
              <span class="text-[var(--ddt-text-secondary)]">
                {{ getSingleBuffsBySuit(catalog, sp.suitId).length }} 种基础 Buff · 5 档羁绊
              </span>
            </div>
          </div>

          <!-- Two-Column Layout: Left Base Buffs | Right 10/15/20/25/30 Tiers -->
          <div class="grid grid-cols-[158px_1fr] divide-x divide-[var(--ddt-border)]">
            <!-- Left: Base Single Buffs -->
            <div class="p-2 bg-[var(--ddt-bg-subtle)] space-y-1">
              <div class="text-[10px] font-semibold text-[var(--ddt-text-muted)] px-1 pb-0.5">
                基础单选 Buff
              </div>
              <div
                v-for="b in getSingleBuffsBySuit(catalog, sp.suitId)"
                :key="b.id"
                class="px-1.5 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-subtle)] flex items-center justify-between gap-1 text-[11px]"
              >
                <div class="flex items-center gap-1.5 min-w-0">
                  <img
                    v-if="!brokenIcons[b.skill_icon]"
                    :src="labyrinthIconUrl(b.skill_icon)"
                    class="w-[18px] h-[18px] rounded-[3px] object-contain shrink-0"
                    alt=""
                    @error="onIconErr(b.skill_icon)"
                  />
                  <span class="text-[var(--ddt-text-primary)] truncate" :title="b.skill_desc">{{ b.skill_desc }}</span>
                </div>
                <span
                  v-if="hasBuffData && (singleCountsMap[b.id] ?? 0) > 0"
                  class="px-1 rounded text-[10px] font-mono font-bold shrink-0 tabular-nums"
                  :style="{ background: sp.meta.softBg, color: sp.meta.accentColor }"
                >
                  ×{{ singleCountsMap[b.id] }}
                </span>
              </div>
            </div>

            <!-- Right: 10 / 15 / 20 / 25 / 30 Synergy Tiers -->
            <div class="p-2 space-y-1.5">
              <div class="text-[10px] font-semibold text-[var(--ddt-text-muted)] px-1 pb-0.5 flex items-center justify-between">
                <span>套组羁绊效果（累积生效）</span>
                <span>每档新增亮点</span>
              </div>
              <div
                v-for="t in sp.tiers"
                :key="t.spec.id"
                class="px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border transition flex items-start gap-2"
                :style="
                  t.reached
                    ? { background: sp.meta.softBg, borderColor: sp.meta.softBorder }
                    : undefined
                "
                :class="
                  t.reached
                    ? ''
                    : t.isNext && hasBuffData && t.reachable
                      ? 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)]'
                      : 'bg-[var(--ddt-bg-panel)] border-[var(--ddt-border-subtle)]'
                "
              >
                <img
                  v-if="!brokenIcons[t.spec.skill_icon]"
                  :src="labyrinthIconUrl(t.spec.skill_icon)"
                  class="w-[22px] h-[22px] rounded-[3px] object-contain shrink-0 mt-0.5"
                  :class="hasBuffData && !t.reached ? 'opacity-65' : ''"
                  alt=""
                  @error="onIconErr(t.spec.skill_icon)"
                />
                <div class="min-w-0 flex-1 space-y-0.5">
                  <div class="flex items-center justify-between gap-1.5">
                    <div class="flex items-center gap-1.5 min-w-0">
                      <span
                        class="px-1.5 py-[1px] rounded text-[10px] font-mono font-bold shrink-0"
                        :style="
                          t.reached
                            ? { background: sp.meta.accentColor, color: '#ffffff' }
                            : { background: 'var(--ddt-bg-subtle)', color: 'var(--ddt-text-primary)' }
                        "
                      >
                        {{ sp.meta.shortName }}{{ t.spec.need_suit_count }}
                      </span>
                      <span class="text-[11px] font-semibold text-[var(--ddt-text-primary)] truncate">
                        {{ t.highlight }}
                      </span>
                    </div>

                    <span
                      v-if="hasBuffData"
                      class="text-[10px] font-medium shrink-0 tabular-nums"
                      :style="t.reached ? { color: sp.meta.accentColor } : undefined"
                      :class="!t.reached ? 'text-[var(--ddt-text-muted)]' : ''"
                    >
                      {{ t.reached ? '已激活' : t.reachable ? `差 ${t.need}` : '剩关不足' }}
                    </span>
                  </div>
                  <div class="text-[10px] text-[var(--ddt-text-secondary)] leading-relaxed break-words">
                    总效：{{ stripTierPrefix(t.spec.tips_desc) }}
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>
