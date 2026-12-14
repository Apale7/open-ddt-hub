<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import Icon from './Icon.vue'
import SpeedDisclaimerModal from './SpeedDisclaimerModal.vue'
import { api, isSpeedDisclaimerRequiredError } from '../api'
import type { AppState, SpeedScope } from '../types'
import {
  DEFAULT_SPEED_PRESETS,
  SLIDER_ONE_X_POS,
  formatSpeedChip,
  formatSpeedReadout,
  getSpeedPresetHotkeyConflicts,
  normalizePresetList,
  normalizeSpeed,
  parseSpeedInput,
  snapSliderT,
  speedToSliderT,
  stepSpeed,
} from '../utils/speed'

const props = defineProps<{
  state: AppState | null
  collapsed: boolean
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

const prefs = computed(() => props.state?.preferences)
const scope = computed<SpeedScope>(() => prefs.value?.speed_scope || 'all')
const activeSession = computed(() => {
  if (!props.state?.active_session_id) return null
  return props.state.sessions.find((s) => s.id === props.state?.active_session_id) || null
})

const serverEnabled = computed<boolean>(() => {
  if (scope.value === 'active' && activeSession.value) {
    return activeSession.value.speed_enabled
  }
  return prefs.value?.speed_enabled ?? false
})

const serverMultiplier = computed<number>(() => {
  if (scope.value === 'active' && activeSession.value && activeSession.value.speed_multiplier > 0) {
    return normalizeSpeed(activeSession.value.speed_multiplier)
  }
  return normalizeSpeed(prefs.value?.speed_multiplier ?? 2.0)
})

const secSpeedOpen = computed(() => prefs.value?.sec_speed_open ?? true)
const presets = computed<number[]>(() => {
  const raw = prefs.value?.speed_presets
  return raw && raw.length > 0 ? raw : DEFAULT_SPEED_PRESETS
})
const hotkeyLabel = computed(() => prefs.value?.hotkey_toggle_speed || '')
const presetHotkeysEnabled = computed(() => prefs.value?.speed_preset_hotkeys ?? true)
const presetConflicts = computed(() => getSpeedPresetHotkeyConflicts(prefs.value))
const disclaimerAccepted = computed(() => Boolean(prefs.value?.speed_disclaimer_accepted))

type SpeedPayload = Parameters<typeof api.updateSpeed>[0]
const pendingSpeedPayload = ref<SpeedPayload | null>(null)
const disclaimerModalOpen = ref(false)
const disclaimerBusy = ref(false)

function preferNativeDisclaimerPrompt(): boolean {
  return typeof window !== 'undefined' && window.innerWidth < 430
}

async function sendSpeedRequest(payload: SpeedPayload) {
  const reqPayload: SpeedPayload =
    !disclaimerAccepted.value && preferNativeDisclaimerPrompt()
      ? { ...payload, prompt_native: true }
      : payload
  try {
    await api.updateSpeed(reqPayload)
  } catch (e) {
    if (isSpeedDisclaimerRequiredError(e)) {
      pendingSpeedPayload.value = payload
      disclaimerModalOpen.value = true
      return
    }
    emit('notify', (e as Error).message, true)
  }
}

async function onConfirmSpeedDisclaimer() {
  if (disclaimerBusy.value) return
  disclaimerBusy.value = true
  const pending = pendingSpeedPayload.value
  try {
    if (pending) {
      await api.updateSpeed({ ...pending, accept_disclaimer: true })
    } else {
      await api.updatePreferences({ speed_disclaimer_accepted: true })
    }
    disclaimerModalOpen.value = false
    pendingSpeedPayload.value = null
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    disclaimerBusy.value = false
  }
}

function onCancelSpeedDisclaimer() {
  disclaimerModalOpen.value = false
  pendingSpeedPayload.value = null
}

function presetKey(v: number): string {
  return String(Math.round(normalizeSpeed(v) * 100))
}

function presetHotkeyFor(idx: number): string {
  if (!presetHotkeysEnabled.value || idx < 0 || idx >= 9) return ''
  if (presetConflicts.value[idx]) return ''
  return `Alt+${idx + 1}`
}

function isPresetActive(p: number): boolean {
  return serverEnabled.value && Math.round(displaySpeed.value * 100) === Math.round(p * 100)
}

function presetChipTitle(p: number, idx: number): string {
  const active = isPresetActive(p)
  const base = active ? `当前 ${formatSpeedReadout(p)}×（再次点击关闭变速恢复 1.0×）` : `点击切换至 ${formatSpeedReadout(p)}×`
  if (!presetHotkeysEnabled.value || idx < 0 || idx >= 9) return base
  const conflict = presetConflicts.value[idx]
  if (conflict) {
    return `${base}（Alt+${idx + 1} 已绑定给「${conflict}」）`
  }
  return `${base} · Alt+${idx + 1}`
}

const railButtonTitle = computed(() => {
  const head = serverEnabled.value
    ? `变速已开启：${formatSpeedReadout(displaySpeed.value)}×（左键关闭`
    : `变速已关闭：目标 ${formatSpeedReadout(displaySpeed.value)}×（左键开启`
  const hkPart = hotkeyLabel.value ? ` · ${hotkeyLabel.value}` : ''
  const lines = [`${head}${hkPart} · 右键快选档位 · 滚轮微调）`]
  if (presetHotkeysEnabled.value && presets.value.length > 0) {
    const items = presets.value.slice(0, 9).map((p, idx) => {
      const conflict = presetConflicts.value[idx]
      return conflict ? `${formatSpeedChip(p)}(让位)` : `Alt+${idx + 1} ${formatSpeedChip(p)}`
    })
    lines.push(`档位快切：${items.join(' / ')}`)
  }
  return lines.join('\n')
})

// Drag & inline edit state
const trackRef = ref<HTMLElement | null>(null)
const dragging = ref(false)
const snappedNow = ref(false)
const localSpeed = ref(2.0)
const editingValue = ref(false)
const valueInputText = ref('')
const valueInputRef = ref<HTMLInputElement | null>(null)

// Custom preset editing & drag-reorder state
const editingPresets = ref(false)
const newPresetText = ref('')
const presetEditListRef = ref<HTMLElement | null>(null)
const presetDragKey = ref('')
const presetPreviewList = ref<number[] | null>(null)
const displayedEditPresets = computed(() => presetPreviewList.value ?? presets.value)

let pendingPresetDrag: {
  key: string
  startX: number
  startY: number
  activated: boolean
} | null = null

// Collapsed 54px rail right-click preset popover state
const railRootRef = ref<HTMLElement | null>(null)
const railMenuOpen = ref(false)

let throttleTimer: number | undefined
let pendingSpeed: number | null = null

watch(
  serverMultiplier,
  (next) => {
    if (!dragging.value && !editingValue.value) {
      localSpeed.value = next
    }
  },
  { immediate: true }
)

watch(
  () => props.collapsed,
  (isCollapsed) => {
    if (!isCollapsed) {
      closeRailMenu()
    } else {
      editingPresets.value = false
      resetPresetDrag()
    }
  }
)

watch(editingPresets, (open) => {
  if (!open) {
    resetPresetDrag()
  }
})

function onRailWindowPointerDown(ev: Event) {
  const root = railRootRef.value
  if (root && ev.target instanceof Node && root.contains(ev.target)) {
    return
  }
  closeRailMenu()
}

function onRailWindowKeyDown(ev: KeyboardEvent) {
  if (ev.key === 'Escape') {
    closeRailMenu()
  }
}

function openRailMenu() {
  if (railMenuOpen.value) return
  // Dismiss any open App-level context menus before showing the compact rail preset menu.
  window.dispatchEvent(new Event('click'))
  railMenuOpen.value = true
  window.addEventListener('pointerdown', onRailWindowPointerDown, true)
  window.addEventListener('contextmenu', onRailWindowPointerDown, true)
  window.addEventListener('keydown', onRailWindowKeyDown, true)
}

function closeRailMenu() {
  if (!railMenuOpen.value) return
  railMenuOpen.value = false
  window.removeEventListener('pointerdown', onRailWindowPointerDown, true)
  window.removeEventListener('contextmenu', onRailWindowPointerDown, true)
  window.removeEventListener('keydown', onRailWindowKeyDown, true)
}

function toggleRailMenu() {
  if (railMenuOpen.value) {
    closeRailMenu()
  } else {
    openRailMenu()
  }
}

function onRailButtonClick() {
  closeRailMenu()
  void toggleSpeedPower()
}

onBeforeUnmount(() => {
  window.clearTimeout(throttleTimer)
  window.removeEventListener('pointermove', onPointerMove)
  window.removeEventListener('pointerup', onPointerUp)
  window.removeEventListener('pointercancel', onPointerUp)
  closeRailMenu()
  resetPresetDrag()
})

const displaySpeed = computed(() => (dragging.value ? localSpeed.value : serverMultiplier.value))
const sliderT = computed(() => speedToSliderT(displaySpeed.value))

// Bidirectional fill bar anchored at 1.0x (28%)
const fillStyle = computed(() => {
  const curPct = sliderT.value * 100
  const basePct = SLIDER_ONE_X_POS * 100
  if (Math.abs(curPct - basePct) < 0.2) {
    return { left: `${basePct}%`, width: '0%' }
  }
  if (curPct > basePct) {
    return { left: `${basePct}%`, width: `${curPct - basePct}%` }
  }
  return { left: `${curPct}%`, width: `${basePct - curPct}%` }
})

const isSlowdown = computed(() => displaySpeed.value < 1.0)

const presetTicks = computed(() =>
  presets.value.map((p) => ({
    value: p,
    pct: speedToSliderT(p) * 100,
  }))
)

async function toggleSpeedPower() {
  await sendSpeedRequest({ toggle: true })
}

async function toggleScope() {
  const nextScope: SpeedScope = scope.value === 'all' ? 'active' : 'all'
  try {
    await api.updateSpeed({ scope: nextScope })
    emit(
      'notify',
      nextScope === 'all' ? '变速范围：全局同步（所有在线账号同速）' : '变速范围：单号独立（各账号独立倍率）'
    )
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function togglePanelOpen() {
  try {
    await api.updatePreferences({ sec_speed_open: !secSpeedOpen.value })
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function applySpeedImmediate(mult: number, autoEnable = true) {
  const norm = normalizeSpeed(mult)
  localSpeed.value = norm
  const payload: SpeedPayload = { multiplier: norm }
  if (autoEnable && !serverEnabled.value && norm !== 1.0) {
    payload.enabled = true
  }
  await sendSpeedRequest(payload)
}

async function togglePresetSpeed(mult: number) {
  const norm = normalizeSpeed(mult)
  localSpeed.value = norm
  await sendSpeedRequest({ toggle_multiplier: norm })
}

async function onRailSelectPreset(mult: number) {
  closeRailMenu()
  await togglePresetSpeed(mult)
}

async function onRailResetNormal() {
  closeRailMenu()
  try {
    await api.updateSpeed({ enabled: false })
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

function scheduleLiveSpeedPush(mult: number) {
  pendingSpeed = mult
  if (throttleTimer !== undefined) return
  throttleTimer = window.setTimeout(async () => {
    throttleTimer = undefined
    if (pendingSpeed === null) return
    const target = pendingSpeed
    pendingSpeed = null
    try {
      const payload: SpeedPayload = { multiplier: target }
      if (!serverEnabled.value && target !== 1.0 && disclaimerAccepted.value) {
        payload.enabled = true
      }
      await api.updateSpeed(payload)
    } catch {
      // ignore transient drag errors; final value commits on pointerup
    }
  }, 30)
}

function updateFromClientX(clientX: number, shiftKey: boolean) {
  const el = trackRef.value
  if (!el) return
  const rect = el.getBoundingClientRect()
  if (rect.width <= 0) return
  const rawT = (clientX - rect.left) / rect.width
  const res = snapSliderT(rawT, presets.value, shiftKey)
  localSpeed.value = res.speed
  snappedNow.value = res.snapped
  if (disclaimerAccepted.value) scheduleLiveSpeedPush(res.speed)
}

function onTrackPointerDown(ev: PointerEvent) {
  if (ev.button !== 0) return
  ev.preventDefault()
  dragging.value = true
  updateFromClientX(ev.clientX, ev.shiftKey)
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', onPointerUp)
  window.addEventListener('pointercancel', onPointerUp)
}

function onPointerMove(ev: PointerEvent) {
  if (!dragging.value) return
  updateFromClientX(ev.clientX, ev.shiftKey)
}

function onPointerUp() {
  if (!dragging.value) return
  dragging.value = false
  snappedNow.value = false
  window.removeEventListener('pointermove', onPointerMove)
  window.removeEventListener('pointerup', onPointerUp)
  window.removeEventListener('pointercancel', onPointerUp)
  window.clearTimeout(throttleTimer)
  throttleTimer = undefined
  pendingSpeed = null
  applySpeedImmediate(localSpeed.value, true)
}

function onStepClick(dir: 1 | -1, ev: MouseEvent) {
  const next = stepSpeed(displaySpeed.value, dir, ev.shiftKey)
  applySpeedImmediate(next, true)
}

function onWheelAdjust(ev: WheelEvent) {
  if (editingValue.value || editingPresets.value) return
  ev.preventDefault()
  const dir: 1 | -1 = ev.deltaY < 0 ? 1 : -1
  const next = stepSpeed(displaySpeed.value, dir, ev.shiftKey)
  applySpeedImmediate(next, true)
}

function startEditValue() {
  valueInputText.value = formatSpeedReadout(displaySpeed.value)
  editingValue.value = true
  nextTick(() => {
    valueInputRef.value?.focus()
    valueInputRef.value?.select()
  })
}

function commitEditValue() {
  if (!editingValue.value) return
  const parsed = parseSpeedInput(valueInputText.value)
  editingValue.value = false
  if (parsed === null) {
    emit('notify', '请输入 0.01 ~ 256 之间的有效倍率', true)
    return
  }
  if (parsed === 1.0) {
    api.updateSpeed({ enabled: false }).catch(() => {})
    return
  }
  applySpeedImmediate(parsed, true)
}

function cancelEditValue() {
  editingValue.value = false
}

// --- Custom Preset Gear Management ---
async function savePresets(nextList: number[], okMsg = '') {
  const normalized = normalizePresetList(nextList)
  if (normalized.length === 0) {
    emit('notify', '至少保留 1 个常用档位', true)
    return
  }
  try {
    await api.updatePreferences({ speed_presets: normalized })
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onAddPreset() {
  const rawText = newPresetText.value.trim()
  const val = rawText ? parseSpeedInput(rawText) : displaySpeed.value
  if (val === null) {
    emit('notify', '请输入 0.01 ~ 256 之间的档位数值', true)
    return
  }
  if (val === 1.0) {
    emit('notify', '1.0× 原速可通过开关一键恢复，无需占档位', true)
    return
  }
  if (presets.value.some((p) => Math.round(p * 100) === Math.round(val * 100))) {
    newPresetText.value = ''
    emit('notify', `常用档位 ${formatSpeedChip(val)} 已存在`)
    return
  }
  if (presets.value.length >= 9) {
    emit('notify', '最多自定义 9 个常用档位，请先删除旧档位', true)
    return
  }
  newPresetText.value = ''
  await savePresets([...presets.value, val], `已保存常用档位 ${formatSpeedChip(val)}`)
}

async function onRemovePreset(target: number) {
  const filtered = presets.value.filter((p) => Math.round(p * 100) !== Math.round(target * 100))
  if (filtered.length === 0) {
    emit('notify', '至少保留 1 个常用档位', true)
    return
  }
  await savePresets(filtered)
}

async function onResetDefaultPresets() {
  newPresetText.value = ''
  await savePresets(DEFAULT_SPEED_PRESETS, '已恢复默认常用档位')
}

// --- Edit-Mode Preset Drag Reorder ---
function detachPresetDragListeners() {
  window.removeEventListener('pointermove', onPresetDragMove)
  window.removeEventListener('pointerup', onPresetDragUp)
  window.removeEventListener('pointercancel', onPresetDragCancel)
  window.removeEventListener('blur', onPresetDragCancel)
  window.removeEventListener('keydown', onPresetDragKeyDown, true)
}

function resetPresetDrag() {
  detachPresetDragListeners()
  pendingPresetDrag = null
  presetDragKey.value = ''
  presetPreviewList.value = null
  document.body.style.cursor = ''
}

function onPresetDragKeyDown(ev: KeyboardEvent) {
  if (ev.key === 'Escape' && pendingPresetDrag?.activated) {
    ev.preventDefault()
    ev.stopPropagation()
    resetPresetDrag()
  }
}

function updatePresetDragPreview(clientX: number, clientY: number) {
  const container = presetEditListRef.value
  if (!container || !presetPreviewList.value || !pendingPresetDrag) return
  const draggedKey = pendingPresetDrag.key
  const els = Array.from(container.querySelectorAll<HTMLElement>('[data-preset-key]'))
  if (els.length < 2) return

  const draggedEl = els.find((el) => el.dataset.presetKey === draggedKey)
  if (draggedEl) {
    const r = draggedEl.getBoundingClientRect()
    if (clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom) {
      return
    }
  }

  let hoveredKey = ''
  for (const el of els) {
    const k = el.dataset.presetKey || ''
    if (!k || k === draggedKey) continue
    const r = el.getBoundingClientRect()
    if (clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom) {
      hoveredKey = k
      break
    }
  }
  if (!hoveredKey) return

  const list = [...presetPreviewList.value]
  const fromIdx = list.findIndex((v) => presetKey(v) === draggedKey)
  const toIdx = list.findIndex((v) => presetKey(v) === hoveredKey)
  if (fromIdx < 0 || toIdx < 0 || fromIdx === toIdx) return

  const [moved] = list.splice(fromIdx, 1)
  list.splice(toIdx, 0, moved)
  presetPreviewList.value = list
}

function onPresetDragMove(ev: PointerEvent) {
  if (!pendingPresetDrag) return
  if (!pendingPresetDrag.activated) {
    const dist = Math.hypot(ev.clientX - pendingPresetDrag.startX, ev.clientY - pendingPresetDrag.startY)
    if (dist < 4) return
    pendingPresetDrag.activated = true
    presetDragKey.value = pendingPresetDrag.key
    presetPreviewList.value = [...presets.value]
    window.getSelection()?.removeAllRanges()
    document.body.style.cursor = 'grabbing'
  }
  updatePresetDragPreview(ev.clientX, ev.clientY)
}

async function onPresetDragUp() {
  const preview = presetPreviewList.value ? [...presetPreviewList.value] : null
  const wasActivated = Boolean(pendingPresetDrag?.activated)
  resetPresetDrag()
  if (!wasActivated || !preview) return

  const cur = presets.value
  const changed = preview.length === cur.length && preview.some((v, idx) => presetKey(v) !== presetKey(cur[idx]))
  if (changed) {
    await savePresets(preview)
  }
}

function onPresetDragCancel() {
  resetPresetDrag()
}

function onPresetDragStart(ev: PointerEvent, val: number) {
  if (ev.button !== 0 || presets.value.length < 2) return
  if (ev.target instanceof Element && ev.target.closest('button')) return
  resetPresetDrag()
  pendingPresetDrag = {
    key: presetKey(val),
    startX: ev.clientX,
    startY: ev.clientY,
    activated: false,
  }
  window.addEventListener('pointermove', onPresetDragMove)
  window.addEventListener('pointerup', onPresetDragUp)
  window.addEventListener('pointercancel', onPresetDragCancel)
  window.addEventListener('blur', onPresetDragCancel)
  window.addEventListener('keydown', onPresetDragKeyDown, true)
}
</script>

<template>
  <!-- ==================== COLLAPSED 54px RAIL BUTTON ==================== -->
  <template v-if="collapsed">
    <div ref="railRootRef" class="relative flex items-center justify-center">
      <!-- Compact 46px vertical preset menu (fits cleanly inside 54px collapsed sidebar viewport) -->
      <div
        v-if="railMenuOpen"
        data-ddt-part="context-menu"
        class="absolute bottom-[calc(100%+4px)] left-1/2 -translate-x-1/2 w-[46px] max-h-[264px] overflow-y-auto thin-scroll py-0.5 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] z-50 flex flex-col gap-0.5 px-0.5"
        @click.stop
        @contextmenu.prevent.stop
      >
        <button
          v-for="(p, idx) in presets"
          :key="p"
          type="button"
          class="w-full h-[21px] px-1 rounded-[var(--ddt-radius-sm)] flex items-center justify-center gap-0.5 font-mono text-[9.5px] leading-none tracking-tighter cursor-pointer transition shrink-0"
          :class="
            isPresetActive(p)
              ? p < 1.0
                ? 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] font-semibold'
                : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-semibold'
              : 'text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)]'
          "
          :title="presetChipTitle(p, idx)"
          @click="onRailSelectPreset(p)"
        >
          <span v-if="presetHotkeyFor(idx)" class="text-[8px] opacity-55 shrink-0">{{ idx + 1 }}</span>
          <span class="truncate">{{ formatSpeedChip(p) }}</span>
        </button>

        <template v-if="serverEnabled">
          <div class="h-px bg-[var(--ddt-border)] my-0.5 shrink-0" />
          <button
            type="button"
            class="w-full h-[20px] px-1 rounded-[var(--ddt-radius-sm)] flex items-center justify-center font-mono text-[9.5px] leading-none text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] hover:text-[var(--ddt-text-primary)] cursor-pointer transition shrink-0"
            title="关闭变速恢复 1.0× 原速"
            @click="onRailResetNormal"
          >
            1×关
          </button>
        </template>
      </div>

      <button
        type="button"
        data-ddt-part="rail-speed"
        data-ddt-guard="keep"
        class="w-[40px] h-[28px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center cursor-pointer transition px-0.5 overflow-hidden"
        :class="
          serverEnabled
            ? isSlowdown
              ? 'border-[var(--ddt-warn-border)] bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] font-mono font-semibold text-[10px]'
              : 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-mono font-semibold text-[10px]'
            : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)]'
        "
        :title="railButtonTitle"
        @click="onRailButtonClick"
        @contextmenu.prevent.stop="toggleRailMenu"
        @wheel="onWheelAdjust"
      >
        <span v-if="serverEnabled" class="leading-none tracking-tighter truncate">{{
          formatSpeedChip(displaySpeed)
        }}</span>
        <Icon v-else name="zap" :size="14" />
      </button>
    </div>
  </template>

  <!-- ==================== EXPANDED SIDEBAR DOCKED SPEED PANEL ==================== -->
  <template v-else>
    <div
      data-ddt-part="speed-panel"
      class="border-t border-[var(--ddt-border)] bg-[var(--ddt-bg-panel)] shrink-0 select-none"
    >
      <!-- Header Row: Collapse + Scope + Stepper/Input + Power Switch -->
      <div
        data-ddt-part="section-header"
        class="h-[28px] px-1.5 flex items-center justify-between gap-1 bg-[var(--ddt-bg-section-header)] border-b border-[var(--ddt-border)]"
        @wheel="onWheelAdjust"
      >
        <div class="flex items-center gap-1 min-w-0">
          <button
            type="button"
            class="flex items-center gap-0.5 font-semibold text-[var(--ddt-text-primary)] hover:opacity-85 cursor-pointer shrink-0"
            :title="secSpeedOpen ? '收起变速滑条' : '展开变速滑条与档位'"
            @click="togglePanelOpen"
          >
            <Icon :name="secSpeedOpen ? 'chev-down' : 'chev-right'" :size="13" />
            <Icon
              name="zap"
              :size="12"
              :class="
                serverEnabled
                  ? isSlowdown
                    ? 'text-[var(--ddt-warn-text)]'
                    : 'text-[var(--ddt-accent)]'
                  : 'text-[var(--ddt-text-muted)]'
              "
            />
            <span>变速</span>
          </button>

          <button
            type="button"
            class="px-1 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] leading-none border cursor-pointer transition shrink-0"
            :class="
              scope === 'active'
                ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent-border)] text-[var(--ddt-text-on-active)]'
                : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
            "
            :title="
              scope === 'all'
                ? '当前：全局同步（所有已登录账号同步加减速，点击切换为单号独立）'
                : '当前：单号独立（仅调节当前活跃账号，各号互不干扰，点击切换为全局同步）'
            "
            @click="toggleScope"
          >
            {{ scope === 'all' ? '全局' : '单号' }}
          </button>
        </div>

        <!-- Stepper + Exact Input + Power Toggle -->
        <div class="flex items-center gap-1 shrink-0">
          <div class="flex items-center h-[20px] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] overflow-hidden">
            <button
              type="button"
              class="w-[16px] h-full flex items-center justify-center text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] font-mono text-[12px] leading-none cursor-pointer"
              title="减小倍率（<1 步进 0.01，≥1 步进 0.1；按住 Shift 粗调）"
              @click="onStepClick(-1, $event)"
            >
              -
            </button>

            <input
              v-if="editingValue"
              ref="valueInputRef"
              v-model="valueInputText"
              type="text"
              inputmode="decimal"
              class="w-[46px] h-full px-1 text-center font-mono text-[11px] text-[var(--ddt-text-on-active)] bg-[var(--ddt-bg-active-soft)] focus:outline-none"
              @keydown.enter.prevent="commitEditValue"
              @keydown.esc.prevent="cancelEditValue"
              @blur="commitEditValue"
            />
            <button
              v-else
              type="button"
              class="min-w-[44px] px-1 h-full flex items-center justify-center font-mono text-[11px] cursor-pointer hover:bg-[var(--ddt-bg-card-hover)]"
              :class="
                serverEnabled
                  ? isSlowdown
                    ? 'text-[var(--ddt-warn-text)] font-semibold'
                    : 'text-[var(--ddt-accent)] font-semibold'
                  : 'text-[var(--ddt-text-primary)]'
              "
              title="点击直接输入精确倍率（0.01~0.99 支持两位小数，1.0~256.0 支持一位小数；支持鼠标滚轮）"
              @click="startEditValue"
            >
              {{ formatSpeedReadout(displaySpeed) }}×
            </button>

            <button
              type="button"
              class="w-[16px] h-full flex items-center justify-center text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] font-mono text-[12px] leading-none cursor-pointer"
              title="增大倍率（<1 步进 0.01，≥1 步进 0.1；按住 Shift 粗调）"
              @click="onStepClick(1, $event)"
            >
              +
            </button>
          </div>

          <button
            type="button"
            data-ddt-guard="keep"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium leading-none border cursor-pointer transition flex items-center gap-0.5"
            :class="
              serverEnabled
                ? isSlowdown
                  ? 'bg-amber-600 hover:bg-amber-700 border-amber-700 text-white'
                  : 'bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] border-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)]'
                : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
            "
            :title="
              (serverEnabled ? '点击关闭变速恢复 1.0× 原速' : `点击按 ${formatSpeedReadout(displaySpeed)}× 开启变速`) +
              (hotkeyLabel ? ` (${hotkeyLabel})` : '')
            "
            @click="toggleSpeedPower"
          >
            <span>{{ serverEnabled ? (isSlowdown ? '减速中' : '加速中') : '开启' }}</span>
          </button>
        </div>
      </div>

      <!-- Slider & Custom Presets Body -->
      <div v-show="secSpeedOpen" class="px-2 pt-1.5 pb-1.5 space-y-1.5 bg-[var(--ddt-bg-panel)]">
        <!-- Piecewise Magnetic Slider -->
        <div
          ref="trackRef"
          class="relative h-[18px] flex items-center cursor-pointer touch-none"
          title="拖拽无级变速（靠近 1× 或常用档位自动磁吸；按住 Shift 临时关闭吸附；滚轮精细步进）"
          @pointerdown="onTrackPointerDown"
          @wheel="onWheelAdjust"
        >
          <!-- Base Track -->
          <div class="w-full h-[4px] bg-[var(--ddt-border)] rounded-full relative overflow-visible">
            <!-- Bidirectional Active Fill from 1.0x Baseline -->
            <div
              class="absolute top-0 h-full rounded-full transition-[background-color]"
              :class="
                serverEnabled
                  ? isSlowdown
                    ? 'bg-amber-500'
                    : 'bg-[var(--ddt-accent)]'
                  : 'bg-[var(--ddt-text-muted)]'
              "
              :style="fillStyle"
            />

            <!-- 1.0x Baseline Anchor Tick -->
            <span
              class="absolute -top-[3px] w-[1.5px] h-[10px] bg-[var(--ddt-text-muted)] -translate-x-1/2 pointer-events-none"
              :style="{ left: `${SLIDER_ONE_X_POS * 100}%` }"
            />

            <!-- Custom Preset Snap Ticks -->
            <span
              v-for="tk in presetTicks"
              :key="tk.value"
              class="absolute -top-[2px] w-[1px] h-[8px] bg-[var(--ddt-border-strong)] -translate-x-1/2 pointer-events-none"
              :style="{ left: `${tk.pct}%` }"
            />
          </div>

          <!-- Draggable Thumb -->
          <div
            class="absolute w-[12px] h-[12px] rounded-full bg-[var(--ddt-bg-card)] border-[2px] shadow-xs -translate-x-1/2 pointer-events-none transition-transform"
            :class="[
              serverEnabled
                ? isSlowdown
                  ? 'border-amber-600'
                  : 'border-[var(--ddt-accent)]'
                : 'border-[var(--ddt-text-muted)]',
              snappedNow ? 'scale-125' : dragging ? 'scale-110' : '',
            ]"
            :style="{ left: `${sliderT * 100}%` }"
          />
        </div>

        <!-- Scale Reference Caption -->
        <div class="relative h-[11px] text-[10px] leading-none text-[var(--ddt-text-muted)] font-mono pointer-events-none -mt-1">
          <span class="absolute left-0">0.01</span>
          <span class="absolute -translate-x-1/2 text-[var(--ddt-text-secondary)]" :style="{ left: `${SLIDER_ONE_X_POS * 100}%` }">1×</span>
          <span class="absolute right-0">256</span>
        </div>

        <!-- Quick Snap Preset Chips (Normal Mode) -->
        <div v-if="!editingPresets" class="flex items-center flex-wrap gap-1">
          <button
            v-for="(p, idx) in presets"
            :key="p"
            type="button"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[11px] leading-none cursor-pointer transition inline-flex items-center gap-0.5"
            :class="
              isPresetActive(p)
                ? p < 1.0
                  ? 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] font-semibold'
                  : 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)]'
            "
            :title="presetChipTitle(p, idx)"
            @click="togglePresetSpeed(p)"
          >
            <span v-if="presetHotkeyFor(idx)" class="text-[9px] leading-none opacity-55">{{ idx + 1 }}</span>
            <span>{{ formatSpeedChip(p) }}</span>
          </button>

          <button
            type="button"
            class="h-[20px] px-1 rounded-[var(--ddt-radius-sm)] border border-dashed border-[var(--ddt-border-strong)] hover:border-[var(--ddt-accent)] hover:text-[var(--ddt-accent)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-muted)] flex items-center justify-center cursor-pointer ml-auto"
            title="自定义与拖拽排序常用档位（磁吸点位与 Alt+1~9 同步更新）"
            @click="editingPresets = true"
          >
            <Icon name="edit" :size="11" />
          </button>
        </div>

        <!-- Inline Custom Preset Editor -->
        <div v-else class="p-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] space-y-1.5">
          <div class="flex items-center justify-between text-[11px]">
            <span class="font-medium text-[var(--ddt-text-primary)]">自定义档位（最多 9 个，可拖拽排序）</span>
            <div class="flex items-center gap-1.5">
              <button
                type="button"
                class="text-[10px] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-accent)] cursor-pointer"
                @click="onResetDefaultPresets"
              >
                默认
              </button>
              <button
                type="button"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] text-[10px] cursor-pointer"
                @click="editingPresets = false"
              >
                完成
              </button>
            </div>
          </div>

          <div ref="presetEditListRef" class="flex items-center flex-wrap gap-1">
            <span
              v-for="(p, idx) in displayedEditPresets"
              :key="presetKey(p)"
              :data-preset-key="presetKey(p)"
              class="inline-flex items-center gap-0.5 h-[20px] pl-1 pr-1 rounded-[var(--ddt-radius-sm)] border font-mono text-[11px] text-[var(--ddt-text-primary)] transition"
              :class="[
                presetDragKey === presetKey(p)
                  ? 'bg-[var(--ddt-accent-soft)] border-dashed border-[var(--ddt-accent)] opacity-70 cursor-grabbing'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)]',
                displayedEditPresets.length > 1 ? 'cursor-grab active:cursor-grabbing' : '',
              ]"
              :title="
                (displayedEditPresets.length > 1 ? '按住拖拽调整顺序' : '') +
                (presetHotkeyFor(idx) ? ` · 当前对应 ${presetHotkeyFor(idx)}` : '')
              "
              @pointerdown="onPresetDragStart($event, p)"
            >
              <span v-if="presetHotkeyFor(idx)" class="text-[9px] text-[var(--ddt-text-muted)] leading-none mr-0.5">{{
                idx + 1
              }}</span>
              <Icon v-else-if="displayedEditPresets.length > 1" name="grip" :size="9" class="text-[var(--ddt-text-muted)] opacity-70" />
              <span>{{ formatSpeedChip(p) }}</span>
              <button
                type="button"
                class="text-[var(--ddt-text-muted)] hover:text-[var(--ddt-danger-text)] cursor-pointer leading-none ml-0.5"
                title="移除此档位"
                @pointerdown.stop
                @click="onRemovePreset(p)"
              >
                <Icon name="close" :size="11" />
              </button>
            </span>
          </div>

          <form class="flex items-center gap-1" @submit.prevent="onAddPreset">
            <input
              v-model="newPresetText"
              type="text"
              inputmode="decimal"
              :placeholder="`留空存当前 (${formatSpeedReadout(displaySpeed)}×)`"
              class="flex-1 min-w-0 h-[22px] px-1.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-primary)] font-mono focus:bg-[var(--ddt-bg-card)] focus:border-[var(--ddt-accent)] focus:outline-none"
            />
            <button
              type="submit"
              class="h-[22px] px-2 bg-[var(--ddt-accent-soft)] hover:bg-[var(--ddt-bg-active)] border border-[var(--ddt-accent-border)] text-[var(--ddt-text-on-active)] rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0 cursor-pointer"
            >
              +添加
            </button>
          </form>
        </div>
      </div>
    </div>
  </template>

  <SpeedDisclaimerModal
    :open="disclaimerModalOpen"
    :busy="disclaimerBusy"
    @confirm="onConfirmSpeedDisclaimer"
    @cancel="onCancelSpeedDisclaimer"
  />
</template>
