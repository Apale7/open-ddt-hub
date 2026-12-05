<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import type { TangoDetectResult, TangoPreviewAccount, TangoPreviewGroup, TangoPreviewResponse } from '../types'

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'notify', msg: string, isErr?: boolean): void
  (e: 'imported'): void
  (e: 'busy', val: boolean): void
}>()

const ROW_H = 34
const OVERSCAN = 8

const detecting = ref(false)
const loadingPreview = ref(false)
const committing = ref(false)
const loadError = ref('')
const detected = ref<TangoDetectResult | null>(null)
const currentPath = ref('')
const preview = shallowRef<TangoPreviewResponse | null>(null)

const searchQuery = ref('')
const showUnsupported = ref(false)

// Selection & expansion state (tracked by revision tick so large Sets stay fast without deep Vue Proxy overhead)
const selectedKeys = shallowRef<Set<string>>(new Set())
const expandedGroups = shallowRef<Set<string>>(new Set())
const selTick = ref(0)

// Import options (default: dedup + merge same-name/same-server groups + update password + collapse large groups)
const mergeExistingGroups = ref(true)
const skipExistingInGroup = ref(true)
const updateExistingPassword = ref(true)
const collapseImportedGroups = ref(true)

// Virtual scrolling state
const listRef = ref<HTMLElement | null>(null)
const scrollTop = ref(0)
const viewportH = ref(380)
let resizeObs: ResizeObserver | null = null
let scrollRaf: number | undefined

type TreeRow =
  | {
      kind: 'group'
      key: string
      group: TangoPreviewGroup
      visibleCount: number
      totalCount: number
      expanded: boolean
    }
  | {
      kind: 'account'
      key: string
      group: TangoPreviewGroup
      account: TangoPreviewAccount
    }

function formatFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${bytes} B`
}

function channelBadgeClass(ch: string): string {
  if (ch === 'qqgame_classic') {
    return 'bg-[var(--ddt-badge-qq-bg)] text-[var(--ddt-badge-qq-text)] border border-[var(--ddt-badge-qq-border)]'
  }
  if (ch === '4399_classic') {
    return 'bg-[var(--ddt-badge-4399-bg)] text-[var(--ddt-badge-4399-text)] border border-[var(--ddt-badge-4399-border)]'
  }
  return 'bg-[var(--ddt-badge-7road-bg)] text-[var(--ddt-badge-7road-text)] border border-[var(--ddt-badge-7road-border)]'
}

function initSelectionFromPreview(p: TangoPreviewResponse) {
  const nextSel = new Set<string>()
  const nextExp = new Set<string>()
  for (let i = 0; i < p.groups.length; i++) {
    const g = p.groups[i]
    for (const a of g.accounts) {
      nextSel.add(a.key)
    }
    // Expand when few groups; keep collapsed overview when many groups so user sees full directory immediately
    if (p.groups.length <= 4) {
      nextExp.add(g.key)
    }
  }
  selectedKeys.value = nextSel
  expandedGroups.value = nextExp
  selTick.value++
  scrollTop.value = 0
  if (listRef.value) listRef.value.scrollTop = 0
}

async function loadPreview(path: string) {
  const target = (path || '').trim()
  if (!target) {
    loadError.value = '请先粘贴糖果用户数据目录路径，或点击右侧按钮选择 accouts2.dat'
    preview.value = null
    return
  }
  loadingPreview.value = true
  loadError.value = ''
  try {
    const res = await api.previewTangoConfig(target)
    preview.value = res
    currentPath.value = res.file_path
    initSelectionFromPreview(res)
  } catch (e) {
    preview.value = null
    loadError.value = (e as Error).message
  } finally {
    loadingPreview.value = false
  }
}

function onPathPaste(ev: ClipboardEvent) {
  const pasted = ev.clipboardData?.getData('text/plain')?.trim()
  if (!pasted) return
  ev.preventDefault()
  currentPath.value = pasted
  void loadPreview(pasted)
}

async function onPickFile() {
  try {
    const res = await api.pickTangoConfig()
    if (!res.cancelled && res.path) {
      currentPath.value = res.path
      await loadPreview(res.path)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

onMounted(async () => {
  detecting.value = true
  try {
    const det = await api.detectTangoConfig()
    detected.value = det
    if (det.exists && det.path) {
      currentPath.value = det.path
      await loadPreview(det.path)
    }
  } catch (e) {
    loadError.value = (e as Error).message
  } finally {
    detecting.value = false
  }
})

watch(
  listRef,
  (el) => {
    resizeObs?.disconnect()
    resizeObs = null
    if (!el) return
    viewportH.value = el.clientHeight || 380
    resizeObs = new ResizeObserver(() => {
      if (listRef.value) {
        viewportH.value = listRef.value.clientHeight || 380
      }
    })
    resizeObs.observe(el)
  },
  { flush: 'post' }
)

onBeforeUnmount(() => {
  resizeObs?.disconnect()
  if (scrollRaf !== undefined) window.cancelAnimationFrame(scrollRaf)
})

function onListScroll(ev: Event) {
  const target = ev.target as HTMLElement
  if (scrollRaf !== undefined) return
  scrollRaf = window.requestAnimationFrame(() => {
    scrollRaf = undefined
    scrollTop.value = target.scrollTop
  })
}

const groupSelectedCountMap = computed(() => {
  void selTick.value
  const map = new Map<string, number>()
  const p = preview.value
  if (!p) return map
  const sel = selectedKeys.value
  for (const g of p.groups) {
    let cnt = 0
    for (const a of g.accounts) {
      if (sel.has(a.key)) cnt++
    }
    map.set(g.key, cnt)
  }
  return map
})

const selectedStats = computed(() => {
  void selTick.value
  const p = preview.value
  if (!p) return { accounts: 0, groups: 0 }
  let accounts = 0
  let groups = 0
  const map = groupSelectedCountMap.value
  for (const g of p.groups) {
    const cnt = map.get(g.key) || 0
    if (cnt > 0) {
      accounts += cnt
      groups++
    }
  }
  return { accounts, groups }
})

const flatRows = computed<TreeRow[]>(() => {
  const p = preview.value
  if (!p) return []
  const q = searchQuery.value.trim().toLowerCase()
  const exp = expandedGroups.value
  const rows: TreeRow[] = []

  for (const g of p.groups) {
    const groupHit = !q || g.name.toLowerCase().includes(q) || g.server_name.toLowerCase().includes(q)
    const matchedAccs = groupHit
      ? g.accounts
      : g.accounts.filter((a) => a.username.toLowerCase().includes(q) || a.remark.toLowerCase().includes(q))

    if (q && matchedAccs.length === 0) continue

    const isExpanded = Boolean(q) || exp.has(g.key)
    rows.push({
      kind: 'group',
      key: `g:${g.key}`,
      group: g,
      visibleCount: matchedAccs.length,
      totalCount: g.accounts.length,
      expanded: isExpanded,
    })
    if (isExpanded) {
      for (const a of matchedAccs) {
        rows.push({
          kind: 'account',
          key: `a:${a.key}`,
          group: g,
          account: a,
        })
      }
    }
  }
  return rows
})

const totalVirtualHeight = computed(() => flatRows.value.length * ROW_H)

const visibleSlice = computed(() => {
  const rows = flatRows.value
  const clampedTop = Math.min(scrollTop.value, Math.max(0, rows.length * ROW_H - viewportH.value))
  const start = Math.max(0, Math.floor(clampedTop / ROW_H) - OVERSCAN)
  const count = Math.ceil(viewportH.value / ROW_H) + OVERSCAN * 2
  const end = Math.min(rows.length, start + count)
  return {
    offsetY: start * ROW_H,
    items: rows.slice(start, end),
  }
})

watch(searchQuery, () => {
  scrollTop.value = 0
  if (listRef.value) listRef.value.scrollTop = 0
})

function isAccountSelected(key: string): boolean {
  void selTick.value
  return selectedKeys.value.has(key)
}

function groupCheckState(g: TangoPreviewGroup): 'all' | 'some' | 'none' {
  const cnt = groupSelectedCountMap.value.get(g.key) || 0
  if (cnt === 0) return 'none'
  if (cnt >= g.accounts.length) return 'all'
  return 'some'
}

function toggleGroupExpand(groupKey: string) {
  if (searchQuery.value.trim()) return
  const next = new Set(expandedGroups.value)
  if (next.has(groupKey)) {
    next.delete(groupKey)
  } else {
    next.add(groupKey)
  }
  expandedGroups.value = next
}

function toggleGroupSelect(g: TangoPreviewGroup) {
  const state = groupCheckState(g)
  const sel = selectedKeys.value
  if (state === 'all') {
    for (const a of g.accounts) sel.delete(a.key)
  } else {
    for (const a of g.accounts) sel.add(a.key)
  }
  selTick.value++
}

function toggleAccountSelect(accKey: string) {
  const sel = selectedKeys.value
  if (sel.has(accKey)) {
    sel.delete(accKey)
  } else {
    sel.add(accKey)
  }
  selTick.value++
}

function selectAll() {
  const p = preview.value
  if (!p) return
  const sel = new Set<string>()
  for (const g of p.groups) {
    for (const a of g.accounts) sel.add(a.key)
  }
  selectedKeys.value = sel
  selTick.value++
}

function selectNone() {
  selectedKeys.value = new Set()
  selTick.value++
}

function selectOnlyNew() {
  const p = preview.value
  if (!p) return
  const sel = new Set<string>()
  for (const g of p.groups) {
    for (const a of g.accounts) {
      if (!a.already_in_target) sel.add(a.key)
    }
  }
  selectedKeys.value = sel
  selTick.value++
}

function expandAllGroups() {
  const p = preview.value
  if (!p) return
  expandedGroups.value = new Set(p.groups.map((g) => g.key))
}

function collapseAllGroups() {
  expandedGroups.value = new Set()
  scrollTop.value = 0
  if (listRef.value) listRef.value.scrollTop = 0
}

async function onCommit() {
  const p = preview.value
  if (!p || selectedStats.value.accounts === 0) return
  committing.value = true
  emit('busy', true)
  try {
    const res = await api.commitTangoImport({
      preview_id: p.preview_id,
      selected_account_keys: Array.from(selectedKeys.value),
      merge_existing_groups: mergeExistingGroups.value,
      skip_existing_in_group: skipExistingInGroup.value,
      update_existing_password: updateExistingPassword.value,
      collapse_imported_groups: collapseImportedGroups.value,
    })
    const parts: string[] = []
    if (res.groups_created > 0) parts.push(`新建 ${res.groups_created} 组`)
    if (res.groups_merged > 0) parts.push(`合并 ${res.groups_merged} 组`)
    parts.push(`导入 ${res.accounts_imported} 个账号`)
    if (res.accounts_skipped > 0) parts.push(`跳过重复 ${res.accounts_skipped} 个`)
    emit('notify', `糖果导入完成：${parts.join('，')}`)
    emit('imported')
    emit('close')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    committing.value = false
    emit('busy', false)
  }
}
</script>

<template>
  <div class="flex-1 flex flex-col min-h-0 overflow-hidden">

      <!-- File Source Bar (Pasteable directory or accouts2.dat path + foolproof guide) -->
      <div class="px-3 py-2 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-panel)] space-y-1.5 shrink-0">
        <div class="flex items-center gap-1.5">
          <input
            v-model="currentPath"
            type="text"
            :disabled="loadingPreview || committing"
            placeholder="粘贴糖果用户数据目录或 accouts2.dat 路径（回车自动读取）..."
            class="flex-1 min-w-0 h-[28px] px-2.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] font-mono text-[11px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)] disabled:opacity-60"
            @paste="onPathPaste"
            @keydown.enter.prevent="loadPreview(currentPath)"
          />
          <button
            type="button"
            :disabled="loadingPreview || committing || !currentPath.trim()"
            class="h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-primary)] flex items-center gap-1 cursor-pointer disabled:opacity-50 shrink-0"
            title="读取上方路径（支持仅填目录，自动定位 accouts2.dat）"
            @click="loadPreview(currentPath)"
          >
            <Icon name="refresh" :size="11" />
            <span>读取</span>
          </button>
          <button
            type="button"
            :disabled="loadingPreview || committing"
            class="h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] hover:bg-[var(--ddt-accent)] hover:text-[var(--ddt-text-on-accent)] text-[11px] text-[var(--ddt-text-on-active)] font-medium flex items-center gap-1 cursor-pointer transition disabled:opacity-50 shrink-0"
            @click="onPickFile"
          >
            <Icon name="folder-open" :size="12" />
            <span>浏览 .dat</span>
          </button>
        </div>

        <div class="text-[11px] text-[var(--ddt-text-muted)] leading-snug flex items-start justify-between gap-2">
          <span>
            路径查找：点击糖果浏览器右上角的「工具 → 糖果游戏浏览器选项 → 高级选项」，找到「用户数据目录」，把路径复制粘贴到上方（如果输入框是灰色的不可复制，则点击「打开目录」按钮，从文件夹顶部地址栏复制；无需补全文件名）。
          </span>
          <span
            v-if="detected?.exists && currentPath === detected.path && detected.size"
            class="font-mono shrink-0 opacity-80"
          >
            {{ formatFileSize(detected.size) }}
          </span>
        </div>
      </div>

      <!-- Loading / Empty / Error States -->
      <div v-if="detecting || loadingPreview" class="flex-1 flex flex-col items-center justify-center gap-2 text-[var(--ddt-text-secondary)] p-6">
        <div class="text-[13px] font-medium">正在本地解析糖果配置并匹配经典服区服...</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)]">所有密码仅在本机后端解密并直接 DPAPI 加密，不会明文暴露</div>
      </div>

      <div v-else-if="loadError" class="flex-1 flex flex-col items-center justify-center gap-3 p-6 text-center">
        <div class="px-3 py-2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-danger-bg)] border border-[var(--ddt-danger-border)] text-[var(--ddt-danger-text)] text-[12px] max-w-[460px]">
          {{ loadError }}
        </div>
        <button
          type="button"
          class="px-3 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[12px] cursor-pointer"
          @click="onPickFile"
        >
          手动选择 accouts2.dat
        </button>
      </div>

      <div v-else-if="!preview" class="flex-1 flex flex-col items-center justify-center gap-3 p-6 text-center">
        <div class="text-[13px] font-medium text-[var(--ddt-text-primary)]">未在默认目录找到糖果浏览器配置</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)] max-w-[440px] leading-relaxed">
          默认路径为 <code class="font-mono">%LocalAppData%\TGGAME\accouts2.dat</code>。你可以手动选择你的糖果配置目录中的 <code class="font-mono">accouts2.dat</code> 文件。
        </div>
        <button
          type="button"
          class="px-3.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[12px] font-medium flex items-center gap-1.5 cursor-pointer"
          @click="onPickFile"
        >
          <Icon name="folder-open" :size="13" />
          <span>选择 accouts2.dat</span>
        </button>
      </div>

      <!-- Loaded Preview Body -->
      <template v-else>
        <!-- Stats & Unsupported URL Banner -->
        <div class="px-3 py-2 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-1.5 shrink-0">
          <div class="flex flex-wrap items-center justify-between gap-2 text-[11px]">
            <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-[var(--ddt-text-secondary)]">
              <span>共解析 <strong class="font-mono text-[var(--ddt-text-primary)]">{{ preview.groups.length }}</strong> 组 / <strong class="font-mono text-[var(--ddt-text-primary)]">{{ preview.total_valid_accounts }}</strong> 条账号</span>
              <span v-if="preview.total_dedup_removed > 0" class="text-[var(--ddt-success-text)]">
                组内已自动去重 {{ preview.total_dedup_removed }} 条
              </span>
              <span class="text-[var(--ddt-text-muted)]" title="同一渠道不同区服的相同账号在底层仅加密保存一份密码">
                独立渠道账号 {{ preview.unique_channel_accounts }} 个
              </span>
            </div>
            <div class="font-medium text-[var(--ddt-accent)] font-mono">
              已勾选 {{ selectedStats.accounts }} / {{ preview.total_valid_accounts }}
            </div>
          </div>

          <div
            v-if="preview.unsupported_count > 0"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] text-[11px]"
          >
            <div class="flex items-center justify-between gap-2">
              <span>有 {{ preview.unsupported_count }} 条非经典服 / 未识别链接的条目已自动跳过</span>
              <button
                type="button"
                class="underline cursor-pointer shrink-0"
                @click="showUnsupported = !showUnsupported"
              >
                {{ showUnsupported ? '收起详情' : '查看链接' }}
              </button>
            </div>
            <div v-if="showUnsupported && preview.unsupported_urls" class="mt-1.5 space-y-0.5 font-mono text-[10px] max-h-[84px] overflow-y-auto thin-scroll">
              <div v-for="u in preview.unsupported_urls" :key="u.base_url" class="truncate">
                [{{ u.count }}条] {{ u.base_url }}
                <span v-if="u.sample_groups?.length" class="opacity-75"> ({{ u.sample_groups.join(', ') }})</span>
              </div>
            </div>
          </div>
        </div>

        <!-- Tree Search & Batch Selection Bar -->
        <div class="px-3 py-1.5 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-panel)] flex flex-wrap items-center justify-between gap-2 shrink-0">
          <div class="relative flex-1 min-w-[160px] max-w-[280px]">
            <Icon name="search" :size="12" class="absolute left-2 top-1/2 -translate-y-1/2 text-[var(--ddt-text-muted)] pointer-events-none" />
            <input
              v-model="searchQuery"
              type="text"
              placeholder="筛选分组名 / 账号 / 备注..."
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

          <div class="flex flex-wrap items-center gap-1 text-[11px]">
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-primary)] cursor-pointer"
              @click="selectAll"
            >
              全选
            </button>
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-primary)] cursor-pointer"
              @click="selectNone"
            >
              全不选
            </button>
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
              title="取消已存在于同名目标分组中的账号，仅保留新增账号"
              @click="selectOnlyNew"
            >
              仅选未入库
            </button>
            <span class="h-3.5 border-l border-[var(--ddt-border-strong)] mx-0.5" />
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="expandAllGroups"
            >
              展开全部
            </button>
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer"
              @click="collapseAllGroups"
            >
              折叠全部
            </button>
          </div>
        </div>

        <!-- Virtualized Group & Account Tree -->
        <div
          ref="listRef"
          class="flex-1 min-h-0 overflow-y-auto thin-scroll bg-[var(--ddt-bg-workbench)] relative"
          @scroll="onListScroll"
        >
          <div v-if="flatRows.length === 0" class="py-10 text-center text-[12px] text-[var(--ddt-text-muted)]">
            {{ searchQuery.trim() ? '未找到匹配的分组或账号' : '配置文件中没有可导入的经典服账号' }}
          </div>

          <div v-else :style="{ height: `${totalVirtualHeight}px`, position: 'relative' }">
            <div :style="{ transform: `translateY(${visibleSlice.offsetY}px)` }">
              <template v-for="row in visibleSlice.items" :key="row.key">
                <!-- Group Row -->
                <div
                  v-if="row.kind === 'group'"
                  class="h-[34px] px-3 border-b border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-between gap-2 cursor-pointer select-none"
                  @click="toggleGroupExpand(row.group.key)"
                >
                  <div class="flex items-center gap-1.5 min-w-0 flex-1">
                    <input
                      type="checkbox"
                      class="w-3.5 h-3.5 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
                      :checked="groupCheckState(row.group) === 'all'"
                      :indeterminate.prop="groupCheckState(row.group) === 'some'"
                      @click.stop
                      @change="toggleGroupSelect(row.group)"
                    />
                    <Icon
                      :name="row.expanded ? 'chev-down' : 'chev-right'"
                      :size="13"
                      class="text-[var(--ddt-text-secondary)] shrink-0"
                    />
                    <span class="font-semibold text-[12px] text-[var(--ddt-text-primary)] truncate">
                      {{ row.group.name }}
                    </span>
                    <span
                      class="px-1.5 py-0.2 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium shrink-0"
                      :class="channelBadgeClass(row.group.channel)"
                    >
                      {{ row.group.server_short }}
                    </span>
                    <span
                      v-if="row.group.matched_group_id && mergeExistingGroups"
                      class="px-1 py-0.2 rounded-[var(--ddt-radius-sm)] text-[10px] bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] shrink-0"
                      :title="`将合入已有分组「${row.group.matched_group_name}」`"
                    >
                      合并已有组
                    </span>
                  </div>

                  <div class="flex items-center gap-2 shrink-0 text-[11px]">
                    <span
                      v-if="row.group.dedup_removed > 0"
                      class="text-[10px] text-[var(--ddt-success-text)] hidden sm:inline"
                    >
                      已去重 {{ row.group.dedup_removed }}
                    </span>
                    <span
                      v-if="row.group.existing_in_target_count > 0 && mergeExistingGroups"
                      class="text-[10px] text-[var(--ddt-text-muted)] hidden sm:inline"
                    >
                      组内已有 {{ row.group.existing_in_target_count }}
                    </span>
                    <span class="font-mono text-[var(--ddt-text-secondary)]">
                      {{ groupSelectedCountMap.get(row.group.key) || 0 }} / {{ row.totalCount }}
                    </span>
                  </div>
                </div>

                <!-- Account Row -->
                <div
                  v-else
                  class="h-[34px] pl-9 pr-3 border-b border-[var(--ddt-border-subtle)] bg-[var(--ddt-bg-panel)] hover:bg-[var(--ddt-bg-card-hover)] flex items-center justify-between gap-2 cursor-pointer select-none"
                  @click="toggleAccountSelect(row.account.key)"
                >
                  <div class="flex items-center gap-2 min-w-0 flex-1">
                    <input
                      type="checkbox"
                      class="w-3.5 h-3.5 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
                      :checked="isAccountSelected(row.account.key)"
                      @click.stop
                      @change="toggleAccountSelect(row.account.key)"
                    />
                    <span class="text-[12px] text-[var(--ddt-text-primary)] truncate max-w-[44%]">
                      {{ row.account.remark || row.account.username }}
                    </span>
                    <span
                      v-if="row.account.remark"
                      class="text-[11px] font-mono text-[var(--ddt-text-muted)] truncate"
                    >
                      {{ row.account.username }}
                    </span>
                  </div>

                  <div class="flex items-center gap-1 shrink-0 text-[10px]">
                    <span
                      v-if="row.account.duplicate_merged && row.account.duplicate_merged > 0"
                      class="px-1 py-0.2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)]"
                      title="同一分组内存在重复记录，已自动合并去重"
                    >
                      去重×{{ row.account.duplicate_merged + 1 }}
                    </span>
                    <span
                      v-if="row.account.already_in_target && mergeExistingGroups"
                      class="px-1 py-0.2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-muted)] border border-[var(--ddt-border)]"
                    >
                      目标组已有
                    </span>
                    <span
                      v-else-if="row.account.exists_in_channel"
                      class="px-1 py-0.2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)]"
                    >
                      同渠道已有
                    </span>
                    <span
                      v-if="!row.account.has_password"
                      class="px-1 py-0.2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)]"
                    >
                      无密码
                    </span>
                  </div>
                </div>
              </template>
            </div>
          </div>
        </div>

        <!-- Options & Footer Actions -->
        <div class="px-3 py-2.5 border-t border-[var(--ddt-border)] bg-[var(--ddt-bg-toolbar)] space-y-2 shrink-0">
          <div class="flex flex-wrap items-center gap-x-4 gap-y-1 text-[11px] text-[var(--ddt-text-secondary)]">
            <label class="flex items-center gap-1.5 cursor-pointer select-none">
              <input v-model="mergeExistingGroups" type="checkbox" class="accent-[var(--ddt-accent)]" />
              <span>同名同区分组合并</span>
            </label>
            <label class="flex items-center gap-1.5 cursor-pointer select-none">
              <input v-model="skipExistingInGroup" type="checkbox" class="accent-[var(--ddt-accent)]" />
              <span>跳过组内已有账号（去重）</span>
            </label>
            <label class="flex items-center gap-1.5 cursor-pointer select-none">
              <input v-model="updateExistingPassword" type="checkbox" class="accent-[var(--ddt-accent)]" />
              <span>同步更新同渠道密码</span>
            </label>
            <label class="flex items-center gap-1.5 cursor-pointer select-none">
              <input v-model="collapseImportedGroups" type="checkbox" class="accent-[var(--ddt-accent)]" />
              <span>大分组导入后默认折叠</span>
            </label>
          </div>

          <div class="flex items-center justify-between gap-2">
            <span class="text-[11px] text-[var(--ddt-text-muted)] truncate">
              单渠道内相同账号仅加密保存 1 份密码，跨区服自动共享
            </span>
            <div class="flex items-center gap-1.5 shrink-0">
              <button
                type="button"
                :disabled="committing"
                class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-sm)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer disabled:opacity-50"
                @click="emit('close')"
              >
                取消
              </button>
              <button
                type="button"
                :disabled="committing || selectedStats.accounts === 0"
                class="px-3.5 py-1 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium rounded-[var(--ddt-radius-sm)] cursor-pointer disabled:opacity-50 transition"
                @click="onCommit"
              >
                {{
                  committing
                    ? '正在加密导入...'
                    : `导入已选 ${selectedStats.accounts} 个账号 (${selectedStats.groups} 组)`
                }}
              </button>
            </div>
          </div>
        </div>
      </template>
  </div>
</template>
