<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import type { AccountView, ChannelOption, ClassicServerOption, Group } from '../types'

const props = defineProps<{
  groups: Group[]
  accounts: AccountView[]
  channels: ChannelOption[]
  servers: ClassicServerOption[]
  initialGroupId?: string
  initialChannel?: string
  initialServerKey?: string
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'notify', msg: string, isErr?: boolean): void
  (e: 'imported'): void
}>()

const ROW_H = 34
const OVERSCAN = 8

function normalizeCh(ch?: string): string {
  return (ch || '').trim().toLowerCase() || '7road_classic'
}

const targetChannel = ref(normalizeCh(props.initialChannel))
const targetGroupId = ref(props.initialGroupId || '')
const targetServerKey = ref(props.initialServerKey || '')
const sourceGroupFilter = ref<string>('all')
const searchQuery = ref('')
const copyRemark = ref(true)
const submitting = ref(false)

const selectedUsers = shallowRef<Set<string>>(new Set())
const selTick = ref(0)

const listRef = ref<HTMLElement | null>(null)
const scrollTop = ref(0)
const viewportH = ref(240)
let resizeObs: ResizeObserver | null = null
let scrollRaf: number | undefined

const groupById = computed(() => {
  const m = new Map<string, Group>()
  for (const g of props.groups) m.set(g.id, g)
  return m
})

const channelMeta = computed<ChannelOption>(() => {
  return props.channels.find((c) => c.id === targetChannel.value) || props.channels[0]
})

const channelServers = computed<ClassicServerOption[]>(() => {
  const meta = channelMeta.value
  if (!meta || !meta.requires_server) return []
  if (meta.servers && meta.servers.length > 0) return meta.servers
  if (meta.id === '7road_classic') return props.servers
  return []
})

const channelGroups = computed(() =>
  props.groups.filter((g) => normalizeCh(g.channel) === targetChannel.value)
)

function serverShortForGroup(g: Group): string {
  const ch = normalizeCh(g.channel)
  const meta = props.channels.find((c) => c.id === ch)
  if (meta?.requires_server) {
    const list = meta.servers?.length ? meta.servers : ch === '7road_classic' ? props.servers : []
    const hit = list.find((s) => s.key.toLowerCase() === g.server_key.toLowerCase())
    if (hit) return hit.short_name
    return g.server_key
  }
  return meta?.short_name || ch
}

function initTargetDefaults() {
  if (props.initialGroupId) {
    const g = groupById.value.get(props.initialGroupId)
    if (g) {
      targetChannel.value = normalizeCh(g.channel)
      targetGroupId.value = g.id
      targetServerKey.value = g.server_key
      return
    }
  }
  const ch = normalizeCh(props.initialChannel)
  targetChannel.value = ch
  const matching = props.groups.filter((g) => normalizeCh(g.channel) === ch)
  if (matching.length > 0) {
    const bySrv = props.initialServerKey ? matching.find((g) => g.server_key === props.initialServerKey) : undefined
    const chosen = bySrv || matching[0]
    targetGroupId.value = chosen.id
    targetServerKey.value = chosen.server_key
  } else {
    targetGroupId.value = ''
    targetServerKey.value = props.initialServerKey || channelMeta.value?.default_server_key || ''
  }
}

initTargetDefaults()

function selectChannel(chId: string) {
  targetChannel.value = normalizeCh(chId)
  const matching = props.groups.filter((g) => normalizeCh(g.channel) === targetChannel.value)
  targetGroupId.value = matching[0]?.id || ''
  targetServerKey.value = matching[0]?.server_key || channelMeta.value?.default_server_key || ''
  sourceGroupFilter.value = 'all'
  selectedUsers.value = new Set()
  selTick.value++
}

watch(targetGroupId, () => {
  sourceGroupFilter.value = 'all'
  selectedUsers.value = new Set()
  selTick.value++
})

interface CandidateAccount {
  lowerUser: string
  username: string
  remark: string
  roleNick: string
  hasPassword: boolean
  sourceGroupIds: string[]
  sourceGroupNames: string[]
  sourceSummary: string
}

// Unique same-channel accounts NOT already present in targetGroupId
const allCandidates = computed<CandidateAccount[]>(() => {
  const ch = targetChannel.value
  const tgtId = targetGroupId.value
  const pwdOptional = channelMeta.value?.password_optional ?? false
  const gMap = groupById.value

  const existingInTarget = new Set<string>()
  if (tgtId) {
    for (const a of props.accounts) {
      if (a.group_id === tgtId) {
        existingInTarget.add(a.username.trim().toLowerCase())
      }
    }
  }

  const byUser = new Map<string, CandidateAccount>()
  for (const a of props.accounts) {
    const g = gMap.get(a.group_id)
    const aCh = g ? normalizeCh(g.channel) : normalizeCh(a.channel)
    if (aCh !== ch) continue
    if (tgtId && a.group_id === tgtId) continue
    const lu = a.username.trim().toLowerCase()
    if (!lu || existingInTarget.has(lu)) continue
    if (!pwdOptional && !a.has_password) continue

    let item = byUser.get(lu)
    const gName = g?.name || '其他分组'
    if (!item) {
      item = {
        lowerUser: lu,
        username: a.username,
        remark: a.remark || '',
        roleNick: a.role_nick || '',
        hasPassword: a.has_password,
        sourceGroupIds: [a.group_id],
        sourceGroupNames: [gName],
        sourceSummary: gName,
      }
      byUser.set(lu, item)
    } else {
      if (!item.remark && a.remark) item.remark = a.remark
      if (!item.roleNick && a.role_nick) item.roleNick = a.role_nick
      if (a.has_password) item.hasPassword = true
      if (!item.sourceGroupIds.includes(a.group_id)) {
        item.sourceGroupIds.push(a.group_id)
        item.sourceGroupNames.push(gName)
        item.sourceSummary =
          item.sourceGroupNames.length <= 2
            ? item.sourceGroupNames.join(' / ')
            : `${item.sourceGroupNames[0]} 等 ${item.sourceGroupNames.length} 组`
      }
    }
  }
  return Array.from(byUser.values())
})

// Source group filter chips with counts
const sourceGroupChips = computed(() => {
  const counts = new Map<string, number>()
  for (const c of allCandidates.value) {
    for (const gid of c.sourceGroupIds) {
      counts.set(gid, (counts.get(gid) || 0) + 1)
    }
  }
  return channelGroups.value
    .filter((g) => g.id !== targetGroupId.value && (counts.get(g.id) || 0) > 0)
    .map((g) => ({
      id: g.id,
      name: g.name,
      badge: serverShortForGroup(g),
      count: counts.get(g.id) || 0,
    }))
})

const filteredCandidates = computed(() => {
  const srcFilter = sourceGroupFilter.value
  const q = searchQuery.value.trim().toLowerCase()
  return allCandidates.value.filter((c) => {
    if (srcFilter !== 'all' && !c.sourceGroupIds.includes(srcFilter)) return false
    if (!q) return true
    return (
      c.lowerUser.includes(q) ||
      c.remark.toLowerCase().includes(q) ||
      c.roleNick.toLowerCase().includes(q) ||
      c.sourceGroupNames.some((n) => n.toLowerCase().includes(q))
    )
  })
})

const selectedCount = computed(() => {
  void selTick.value
  return selectedUsers.value.size
})

const totalHeight = computed(() => filteredCandidates.value.length * ROW_H)

const visibleSlice = computed(() => {
  const list = filteredCandidates.value
  const clampedTop = Math.min(scrollTop.value, Math.max(0, list.length * ROW_H - viewportH.value))
  const start = Math.max(0, Math.floor(clampedTop / ROW_H) - OVERSCAN)
  const count = Math.ceil(viewportH.value / ROW_H) + OVERSCAN * 2
  const end = Math.min(list.length, start + count)
  return {
    offsetY: start * ROW_H,
    items: list.slice(start, end),
  }
})

watch([searchQuery, sourceGroupFilter, targetGroupId], () => {
  scrollTop.value = 0
  if (listRef.value) listRef.value.scrollTop = 0
})

watch(
  listRef,
  (el) => {
    resizeObs?.disconnect()
    resizeObs = null
    if (!el) return
    viewportH.value = el.clientHeight || 240
    resizeObs = new ResizeObserver(() => {
      if (listRef.value) viewportH.value = listRef.value.clientHeight || 240
    })
    resizeObs.observe(el)
  },
  { flush: 'post' }
)

onBeforeUnmount(() => {
  resizeObs?.disconnect()
  if (scrollRaf !== undefined) window.cancelAnimationFrame(scrollRaf)
})

function onScroll(ev: Event) {
  const target = ev.target as HTMLElement
  if (scrollRaf !== undefined) return
  scrollRaf = window.requestAnimationFrame(() => {
    scrollRaf = undefined
    scrollTop.value = target.scrollTop
  })
}

function isSelected(lu: string): boolean {
  void selTick.value
  return selectedUsers.value.has(lu)
}

function toggleSelect(lu: string) {
  const sel = selectedUsers.value
  if (sel.has(lu)) sel.delete(lu)
  else sel.add(lu)
  selTick.value++
}

function selectFiltered() {
  const sel = selectedUsers.value
  for (const c of filteredCandidates.value) sel.add(c.lowerUser)
  selTick.value++
}

function deselectFiltered() {
  const sel = selectedUsers.value
  for (const c of filteredCandidates.value) sel.delete(c.lowerUser)
  selTick.value++
}

function clearSelection() {
  selectedUsers.value = new Set()
  selTick.value++
}

function channelBtnClass(chId: string, active: boolean): string {
  if (!active) {
    return 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
  }
  if (chId === 'qqgame_classic') {
    return 'bg-[var(--ddt-badge-qq-bg)] border-[var(--ddt-badge-qq-border)] text-[var(--ddt-badge-qq-text)] font-medium'
  }
  if (chId === '4399_classic') {
    return 'bg-[var(--ddt-badge-4399-bg)] border-[var(--ddt-badge-4399-border)] text-[var(--ddt-badge-4399-text)] font-medium'
  }
  return 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
}

async function onSubmit() {
  if (selectedCount.value === 0) return
  const chosenMap = new Map(allCandidates.value.map((c) => [c.lowerUser, c]))
  const items = Array.from(selectedUsers.value)
    .map((lu) => chosenMap.get(lu))
    .filter((c): c is CandidateAccount => Boolean(c))
    .map((c) => ({
      username: c.username,
      remark: copyRemark.value ? c.remark : '',
    }))

  if (items.length === 0) return

  submitting.value = true
  try {
    const hasGroup = channelGroups.value.length > 0 && Boolean(targetGroupId.value)
    const meta = channelMeta.value
    const res = await api.importChannelAccounts({
      group_id: hasGroup ? targetGroupId.value : '',
      channel: meta?.id || targetChannel.value,
      server_key: hasGroup ? undefined : meta?.requires_server ? targetServerKey.value : meta?.default_server_key,
      items,
      skip_existing: true,
    })
    const skipHint = res.skipped > 0 ? `，跳过已存在 ${res.skipped} 个` : ''
    emit('notify', `已从同渠道导入 ${res.imported} 个账号（自动共享原密码）${skipHint}`)
    emit('imported')
    emit('close')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <form class="p-3.5 space-y-2.5 flex-1 flex flex-col min-h-0 overflow-hidden" @submit.prevent="onSubmit">
    <!-- Channel Picker -->
    <div class="space-y-1 shrink-0">
      <label class="block text-[var(--ddt-text-secondary)]">渠道（同渠道不同区服自动共享密码）</label>
      <div class="flex flex-wrap gap-1.5">
        <button
          v-for="ch in channels"
          :key="ch.id"
          type="button"
          class="flex-1 min-w-[92px] px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[12px] text-center whitespace-nowrap cursor-pointer transition"
          :class="channelBtnClass(ch.id, targetChannel === ch.id)"
          @click="selectChannel(ch.id)"
        >
          {{ ch.name }}
        </button>
      </div>
    </div>

    <!-- Target Group Picker -->
    <div v-if="channelGroups.length > 0" class="space-y-1 shrink-0">
      <label class="block text-[var(--ddt-text-secondary)]">导入到目标分组</label>
      <select
        v-model="targetGroupId"
        class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
      >
        <option v-for="g in channelGroups" :key="g.id" :value="g.id">
          {{ g.name }} ({{ serverShortForGroup(g) }})
        </option>
      </select>
    </div>

    <div v-else-if="channelMeta?.requires_server" class="space-y-1 shrink-0">
      <label class="block text-[var(--ddt-text-secondary)]">导入到区服（保存时自动建立分组）</label>
      <select
        v-model="targetServerKey"
        class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
      >
        <option v-for="srv in channelServers" :key="srv.key" :value="srv.key">
          {{ srv.name }}
        </option>
      </select>
    </div>

    <!-- Source Group Filter Chips -->
    <div v-if="sourceGroupChips.length > 1" class="flex items-center gap-1 overflow-x-auto thin-scroll pb-0.5 shrink-0">
      <button
        type="button"
        class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] whitespace-nowrap cursor-pointer transition shrink-0"
        :class="
          sourceGroupFilter === 'all'
            ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
            : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
        "
        @click="sourceGroupFilter = 'all'"
      >
        全部来源 ({{ allCandidates.length }})
      </button>
      <button
        v-for="chip in sourceGroupChips"
        :key="chip.id"
        type="button"
        class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] whitespace-nowrap cursor-pointer transition shrink-0"
        :class="
          sourceGroupFilter === chip.id
            ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
            : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
        "
        @click="sourceGroupFilter = chip.id"
      >
        {{ chip.name }} · {{ chip.count }}
      </button>
    </div>

    <!-- Search & Select Controls -->
    <div class="flex flex-wrap items-center justify-between gap-1.5 shrink-0">
      <div class="relative flex-1 min-w-[140px]">
        <Icon name="search" :size="12" class="absolute left-2 top-1/2 -translate-y-1/2 text-[var(--ddt-text-muted)] pointer-events-none" />
        <input
          v-model="searchQuery"
          type="text"
          placeholder="搜索账号 / 备注 / 来源组..."
          class="w-full h-[26px] pl-6 pr-6 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
        />
        <button
          v-if="searchQuery"
          type="button"
          class="absolute right-1.5 top-1/2 -translate-y-1/2 text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
          @click="searchQuery = ''"
        >
          <Icon name="close" :size="11" />
        </button>
      </div>
      <div class="flex items-center gap-1 text-[11px] shrink-0">
        <button
          type="button"
          class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-primary)] cursor-pointer"
          @click="selectFiltered"
        >
          全选当前 ({{ filteredCandidates.length }})
        </button>
        <button
          type="button"
          class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
          @click="deselectFiltered"
        >
          取消当前
        </button>
        <button
          v-if="selectedCount > 0"
          type="button"
          class="px-1.5 py-0.5 text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
          @click="clearSelection"
        >
          清空
        </button>
      </div>
    </div>

    <!-- Virtualized Candidate List -->
    <div
      ref="listRef"
      class="flex-1 min-h-[160px] overflow-y-auto thin-scroll border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-workbench)] relative"
      @scroll="onScroll"
    >
      <div v-if="allCandidates.length === 0" class="p-6 text-center text-[12px] text-[var(--ddt-text-muted)] leading-relaxed">
        当前「{{ channelMeta?.name }}」渠道下暂无可从其他分组复用的新账号（全部已存在于目标分组，或尚未录入账号）。
      </div>
      <div v-else-if="filteredCandidates.length === 0" class="p-6 text-center text-[12px] text-[var(--ddt-text-muted)]">
        未找到匹配的同渠道账号
      </div>
      <div v-else :style="{ height: `${totalHeight}px`, position: 'relative' }">
        <div :style="{ transform: `translateY(${visibleSlice.offsetY}px)` }">
          <div
            v-for="c in visibleSlice.items"
            :key="c.lowerUser"
            class="h-[34px] px-2.5 border-b border-[var(--ddt-border-subtle)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-between gap-2 cursor-pointer select-none"
            @click="toggleSelect(c.lowerUser)"
          >
            <div class="flex items-center gap-2 min-w-0 flex-1">
              <input
                type="checkbox"
                class="w-3.5 h-3.5 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
                :checked="isSelected(c.lowerUser)"
                @click.stop
                @change="toggleSelect(c.lowerUser)"
              />
              <span class="text-[12px] text-[var(--ddt-text-primary)] truncate">
                {{ c.remark || c.roleNick || c.username }}
              </span>
              <span
                v-if="c.remark || c.roleNick"
                class="text-[11px] font-mono text-[var(--ddt-text-muted)] truncate"
              >
                {{ c.username }}
              </span>
            </div>
            <span
              class="text-[10px] px-1.5 py-0.2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] truncate max-w-[140px] shrink-0"
              :title="c.sourceGroupNames.join('、')"
            >
              {{ c.sourceSummary }}
            </span>
          </div>
        </div>
      </div>
    </div>

    <!-- Bottom Options & Submit -->
    <div class="flex items-center justify-between gap-2 pt-1 shrink-0">
      <label class="flex items-center gap-1.5 text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer select-none">
        <input v-model="copyRemark" type="checkbox" class="accent-[var(--ddt-accent)]" />
        <span>同时复制原备注</span>
      </label>
      <div class="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
          @click="emit('close')"
        >
          取消
        </button>
        <button
          type="submit"
          :disabled="submitting || selectedCount === 0"
          class="px-3.5 py-1 bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-accent-hover)] disabled:opacity-50 cursor-pointer"
        >
          {{ submitting ? '正在导入...' : `复用导入 ${selectedCount || ''} 个账号` }}
        </button>
      </div>
    </div>
  </form>
</template>
