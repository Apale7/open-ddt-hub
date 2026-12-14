<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { useStateStream } from '../composables/useStateStream'
import { syncAppTheme } from '../theme/engine'
import type { AppState, Preferences } from '../types'
import {
  formatPowerCell,
  resolveCoreDefaultMethodIds,
  resolvePowerCatalog,
  resolveSelectedMethods,
} from '../utils/powerTable'

const props = defineProps<{
  /** Optional parent-injected state when rendered inline inside App.vue Launchpad */
  state?: AppState | null
  /** Override mode ('dock' | 'float'); defaults to URL query ?mode=... */
  mode?: 'dock' | 'float'
}>()

const standaloneState = ref<AppState | null>(null)
const standaloneStateStream = useStateStream({
  url: '/api/events?lite=1',
  disconnectWhenHidden: true,
  onState: (next) => {
    standaloneState.value = next
  },
})

const queryMode = new URLSearchParams(window.location.search).get('mode')
const viewMode = computed<'dock' | 'float'>(() => {
  if (props.mode) return props.mode
  return queryMode === 'float' ? 'float' : 'dock'
})

const effectiveState = computed<AppState | null>(() =>
  props.state !== undefined ? props.state : standaloneState.value
)
const prefs = computed<Preferences | undefined>(() => effectiveState.value?.preferences)

const catalog = computed(() => resolvePowerCatalog(prefs.value))
const visibleMethods = computed(() => catalog.value.visibleMethods)
const selectedIds = computed<string[]>(() => prefs.value?.power_table_methods ?? resolveCoreDefaultMethodIds(prefs.value))
const selectedMethods = computed(() => resolveSelectedMethods(prefs.value))
const showNotes = computed(() => prefs.value?.power_table_show_notes ?? true)
const floatTopmost = computed(() => prefs.value?.power_table_float_topmost ?? true)
const floatLayout = computed<'split' | 'wide'>(() =>
  prefs.value?.power_table_float_layout === 'wide' ? 'wide' : 'split'
)
const hotkeyLabel = computed(() => prefs.value?.hotkey_toggle_power_table || '')

const methodsWithNotes = computed(() => selectedMethods.value.filter((m) => m.windNote !== ''))
const hasVisibleNotes = computed(() => showNotes.value && methodsWithNotes.value.length > 0)

const pickerOpen = ref(false)
const hoveredDist = ref<number | null>(null)
const activeLayout = computed<'wide' | 'split'>(() =>
  viewMode.value === 'dock' || floatLayout.value === 'wide' ? 'wide' : 'split'
)

const ALL_DISTS = Array.from({ length: 20 }, (_, i) => i + 1)
const DISTS_1_10 = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
const DISTS_11_20 = [11, 12, 13, 14, 15, 16, 17, 18, 19, 20]

onMounted(async () => {
  if (props.state === undefined) {
    await standaloneStateStream.start()
  }
})

watch(
  () => standaloneState.value,
  (next) => {
    if (props.state === undefined && next) {
      void syncAppTheme(next, { allowCustomCSS: true, allowWallpaper: false })
    }
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  standaloneStateStream.stop()
})

async function patchPref(patch: Partial<Preferences>) {
  try {
    await api.updatePreferences(patch)
  } catch {
    // ignore transient error
  }
}

function toggleMethod(id: string) {
  const cur = new Set(selectedIds.value)
  if (cur.has(id)) {
    cur.delete(id)
  } else {
    cur.add(id)
  }
  const ordered = visibleMethods.value.filter((m) => cur.has(m.id)).map((m) => m.id)
  patchPref({ power_table_methods: ordered })
}

function applyPresetCore() {
  patchPref({ power_table_methods: resolveCoreDefaultMethodIds(prefs.value) })
}

function applyPresetAll() {
  patchPref({ power_table_methods: visibleMethods.value.map((m) => m.id) })
}

function openPowerTableSettings() {
  api.openSettingsWindow('measure#sec-power-table').catch(() => {})
}

function switchToFloat() {
  patchPref({ power_table_enabled: true, power_table_mode: 'float' })
}

function switchToDock() {
  patchPref({ power_table_enabled: true, power_table_mode: 'dock' })
}

function closeTable() {
  patchPref({ power_table_enabled: false })
}

function toggleNotes() {
  patchPref({ power_table_show_notes: !showNotes.value })
}

function toggleFloatTopmost() {
  patchPref({ power_table_float_topmost: !floatTopmost.value })
}

function toggleFloatLayout() {
  patchPref({ power_table_float_layout: floatLayout.value === 'split' ? 'wide' : 'split' })
}
</script>

<template>
  <div
    data-ddt-part="powertable"
    :data-ddt-mode="viewMode"
    :data-ddt-layout="activeLayout"
    class="w-full flex flex-col bg-[var(--ddt-bg-panel)] text-[var(--ddt-text-primary)] select-none overflow-hidden"
    :class="viewMode === 'dock' ? 'border-t border-[var(--ddt-border)]' : 'h-full'"
    :style="props.state !== undefined ? undefined : { height: '100%' }"
  >
    <!-- Compact Toolbar -->
    <div
      data-ddt-part="powertable-toolbar"
      class="h-[28px] px-2.5 bg-[var(--ddt-bg-toolbar)] border-b border-[var(--ddt-border)] flex items-center justify-between gap-2 shrink-0"
    >
      <div class="flex items-center gap-2 min-w-0">
        <Icon name="table" :size="13" class="text-[var(--ddt-accent)] shrink-0" />
        <span class="font-semibold text-[12px] text-[var(--ddt-text-primary)] truncate">
          力度表（1–20 距 · 无风无高差）
        </span>

        <button
          type="button"
          class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] flex items-center gap-1 cursor-pointer transition shrink-0"
          :class="
            pickerOpen
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
              : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
          "
          title="选择需要展示的打法角度"
          @click="pickerOpen = !pickerOpen"
        >
          <span>选打法 ({{ selectedMethods.length }})</span>
          <Icon :name="pickerOpen ? 'chev-down' : 'chev-right'" :size="11" />
        </button>

        <button
          type="button"
          class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition shrink-0"
          :class="
            showNotes
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent-border)] text-[var(--ddt-text-on-active)]'
              : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)]'
          "
          title="显示 / 隐藏精简变角公式备注"
          @click="toggleNotes"
        >
          变角备注
        </button>

        <button
          type="button"
          class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] flex items-center gap-1 cursor-pointer transition shrink-0"
          title="在设置中修改内置力度表、新增自定义力度表或恢复已隐藏内置表"
          @click="openPowerTableSettings"
        >
          <Icon name="edit" :size="11" />
          <span>自定义</span>
        </button>
      </div>

      <div class="flex items-center gap-1 shrink-0">
        <template v-if="viewMode === 'float'">
          <button
            type="button"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer transition"
            :title="floatLayout === 'split' ? '切换为 1–20 距横向单排展示' : '切换为 1–10 / 11–20 双排紧凑卡片'"
            @click="toggleFloatLayout"
          >
            {{ floatLayout === 'split' ? '横向单排' : '双排紧凑' }}
          </button>

          <button
            type="button"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] flex items-center gap-1 cursor-pointer transition"
            :class="
              floatTopmost
                ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
            "
            :title="floatTopmost ? '窗口置顶：开（点击取消置顶）' : '窗口置顶：关（点击始终置顶）'"
            @click="toggleFloatTopmost"
          >
            <Icon name="pin" :size="11" />
            <span>置顶</span>
          </button>

          <button
            type="button"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-accent-soft)] hover:border-[var(--ddt-accent)] hover:text-[var(--ddt-text-on-active)] text-[11px] text-[var(--ddt-text-secondary)] flex items-center gap-1 cursor-pointer transition"
            title="收起浮窗并贴靠回游戏底部"
            @click="switchToDock"
          >
            <Icon name="dock-bottom" :size="11" />
            <span>贴回底部</span>
          </button>
        </template>

        <template v-else>
          <button
            type="button"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-accent-soft)] hover:border-[var(--ddt-accent)] hover:text-[var(--ddt-text-on-active)] text-[11px] text-[var(--ddt-text-secondary)] flex items-center gap-1 cursor-pointer transition"
            title="弹出为可自由拖拽的独立置顶小浮窗"
            @click="switchToFloat"
          >
            <Icon name="external" :size="11" />
            <span>弹出浮窗</span>
          </button>

          <button
            type="button"
            class="h-[20px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-danger-bg)] hover:border-[var(--ddt-danger-border)] hover:text-[var(--ddt-danger-text)] text-[11px] text-[var(--ddt-text-secondary)] flex items-center gap-0.5 cursor-pointer transition"
            :title="hotkeyLabel ? `关闭力度表 (${hotkeyLabel})` : '关闭力度表'"
            @click="closeTable"
          >
            <Icon name="close" :size="11" />
          </button>
        </template>
      </div>
    </div>

    <!-- Collapsible Method Selector Strip -->
    <div
      v-if="pickerOpen"
      class="px-2.5 py-1.5 bg-[var(--ddt-bg-subtle)] border-b border-[var(--ddt-border)] flex flex-wrap items-center justify-between gap-1.5 shrink-0"
    >
      <div class="flex flex-wrap items-center gap-1">
        <button
          v-for="m in visibleMethods"
          :key="m.id"
          type="button"
          class="h-[21px] px-1.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[11px] cursor-pointer transition flex items-center gap-0.5"
          :class="
            selectedIds.includes(m.id)
              ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] font-semibold'
              : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:border-[var(--ddt-border-strong)] hover:text-[var(--ddt-text-primary)]'
          "
          :title="m.isBuiltin ? (m.isModified ? '内置力度表（已自定义修改）' : '内置力度表') : '自定义力度表'"
          @click="toggleMethod(m.id)"
        >
          <span>{{ m.label }}</span>
        </button>
      </div>

      <div class="flex items-center gap-1 shrink-0">
        <button
          type="button"
          class="h-[21px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
          @click="applyPresetCore"
        >
          常用6种
        </button>
        <button
          type="button"
          class="h-[21px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
          @click="applyPresetAll"
        >
          全选
        </button>
      </div>
    </div>

    <!-- Empty State -->
    <div
      v-if="selectedMethods.length === 0"
      class="flex-1 min-h-[34px] px-3 py-2 flex items-center justify-center gap-2 text-[12px] text-[var(--ddt-text-muted)]"
    >
      <span>暂未勾选展示打法</span>
      <button
        type="button"
        class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] text-[11px] cursor-pointer"
        @click="applyPresetCore"
      >
        恢复常用打法
      </button>
    </div>

    <!-- Layout 1: 1~20 Full Horizontal Strip (Mode A Dock & Mode C Wide) -->
    <div
      v-else-if="activeLayout === 'wide'"
      class="flex-1 min-h-0 overflow-auto thin-scroll bg-[var(--ddt-bg-card)]"
    >
      <table data-ddt-part="powertable-table" class="w-full border-collapse text-[12px] tabular-nums">
        <thead class="sticky top-0 z-10 ddt-pt-head">
          <tr>
            <th
              class="h-[23px] pl-2.5 pr-2 text-left font-semibold text-[var(--ddt-text-secondary)] border-r border-[var(--ddt-border-strong)] whitespace-nowrap w-[54px]"
            >
              打法
            </th>
            <th
              v-for="d in ALL_DISTS"
              :key="d"
              class="h-[23px] px-1 text-center font-mono min-w-[32px] ddt-pt-th"
              :data-ddt-milestone="d % 5 === 0 ? 'true' : undefined"
              :data-ddt-col-hover="hoveredDist === d ? 'true' : undefined"
            >
              {{ d }}
            </th>
            <th
              v-if="hasVisibleNotes"
              class="h-[23px] px-2.5 text-left font-semibold text-[var(--ddt-text-secondary)] border-l border-[var(--ddt-border-strong)] whitespace-nowrap w-[128px]"
            >
              风力变角
            </th>
          </tr>
        </thead>
        <tbody @mouseleave="hoveredDist = null">
          <tr
            v-for="(m, idx) in selectedMethods"
            :key="m.id"
            data-ddt-part="powertable-row"
            :data-ddt-stripe="idx % 2 === 1 ? 'odd' : 'even'"
            class="ddt-pt-row"
          >
            <td
              data-ddt-part="powertable-label"
              class="h-[22px] pl-2.5 pr-2 font-mono font-bold whitespace-nowrap ddt-pt-label"
              @mouseenter="hoveredDist = null"
            >
              {{ m.label }}
            </td>
            <td
              v-for="d in ALL_DISTS"
              :key="d"
              data-ddt-part="powertable-cell"
              :data-ddt-milestone="d % 5 === 0 ? 'true' : undefined"
              :data-ddt-col-hover="hoveredDist === d ? 'true' : undefined"
              :data-ddt-empty="m.powers[d - 1] === null ? 'true' : undefined"
              class="h-[22px] px-1 text-center font-mono ddt-pt-cell"
              @mouseenter="hoveredDist = d"
            >
              {{ formatPowerCell(m.powers[d - 1]) }}
            </td>
            <td
              v-if="hasVisibleNotes"
              data-ddt-part="powertable-note"
              class="h-[22px] px-2.5 text-[11px] font-mono whitespace-nowrap ddt-pt-note"
              @mouseenter="hoveredDist = null"
            >
              {{ m.windNote }}
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <!-- Layout 2: 1~10 / 11~20 Compact Split Decks (Mode C Default Sticky-Note) -->
    <div v-else class="flex-1 min-h-0 overflow-auto thin-scroll p-2 space-y-2 bg-[var(--ddt-bg-panel)]">
      <div
        v-for="(slice, sIdx) in [DISTS_1_10, DISTS_11_20]"
        :key="sIdx"
        class="border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] overflow-hidden bg-[var(--ddt-bg-card)]"
      >
        <table data-ddt-part="powertable-table" class="w-full table-fixed border-collapse text-[12px] tabular-nums">
          <thead>
            <tr class="ddt-pt-head">
              <th
                class="h-[22px] pl-2.5 pr-1.5 text-left font-semibold text-[var(--ddt-text-secondary)] border-r border-[var(--ddt-border-strong)] w-[54px]"
              >
                {{ sIdx === 0 ? '1–10' : '11–20' }}
              </th>
              <th
                v-for="d in slice"
                :key="d"
                class="h-[22px] px-1 text-center font-mono ddt-pt-th"
                :data-ddt-milestone="d % 5 === 0 ? 'true' : undefined"
                :data-ddt-col-hover="hoveredDist === d ? 'true' : undefined"
              >
                {{ d }}
              </th>
            </tr>
          </thead>
          <tbody @mouseleave="hoveredDist = null">
            <tr
              v-for="(m, idx) in selectedMethods"
              :key="m.id"
              data-ddt-part="powertable-row"
              :data-ddt-stripe="idx % 2 === 1 ? 'odd' : 'even'"
              class="ddt-pt-row last:border-b-0"
            >
              <td
                data-ddt-part="powertable-label"
                class="h-[22px] pl-2.5 pr-1.5 font-mono font-bold whitespace-nowrap ddt-pt-label"
                @mouseenter="hoveredDist = null"
              >
                {{ m.label }}
              </td>
              <td
                v-for="d in slice"
                :key="d"
                data-ddt-part="powertable-cell"
                :data-ddt-milestone="d % 5 === 0 ? 'true' : undefined"
                :data-ddt-col-hover="hoveredDist === d ? 'true' : undefined"
                :data-ddt-empty="m.powers[d - 1] === null ? 'true' : undefined"
                class="h-[22px] px-1 text-center font-mono ddt-pt-cell"
                @mouseenter="hoveredDist = d"
              >
                {{ formatPowerCell(m.powers[d - 1]) }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <!-- Concise <=10-char Wind-Angle Notes Strip (only methods with clean formula) -->
      <div
        v-if="hasVisibleNotes"
        class="px-2 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] font-mono text-[var(--ddt-text-secondary)]"
      >
        <span v-for="m in methodsWithNotes" :key="m.id" class="whitespace-nowrap">
          <strong class="text-[var(--ddt-text-primary)]">{{ m.label }}</strong> {{ m.windNote }}
        </span>
      </div>
    </div>
  </div>
</template>
