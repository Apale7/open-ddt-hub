<script setup lang="ts">
import { computed } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { edition } from '../edition'
import { streamerWorkbenchModules } from '../edition/streamer'
import type { AppState } from '../types'
import {
  buildBulkModuleVisibilityPatch,
  buildModuleVisibilityPatch,
  isWorkbenchModuleVisible,
  resolveAllWorkbenchModules,
  type WorkbenchModuleDef,
} from '../utils/workbenchModules'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
  (e: 'select-tab', tab: string): void
}>()

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')
const prefs = computed(() => props.state?.preferences)
const homeLayout = computed<'launchpad' | 'sidebar'>(() =>
  prefs.value?.home_layout ?? (isMacOS ? 'launchpad' : 'sidebar')
)

const allModules = computed<WorkbenchModuleDef[]>(() =>
  resolveAllWorkbenchModules(edition.extraWorkbenchModules, streamerWorkbenchModules).filter(
    (m) => !isMacOS || m.id !== 'speed'
  )
)

const panelModules = computed(() => allModules.value.filter((m) => m.group === 'panel'))
const toolbarModules = computed(() => allModules.value.filter((m) => m.group === 'toolbar'))

const visibleCount = computed(() =>
  allModules.value.reduce((acc, mod) => acc + (isWorkbenchModuleVisible(prefs.value, mod) ? 1 : 0), 0)
)

const isAllVisible = computed(() => visibleCount.value === allModules.value.length)
const isMinimalMode = computed(() => visibleCount.value === 0)
const isDefaultState = computed(() =>
  allModules.value.every((mod) => isWorkbenchModuleVisible(prefs.value, mod) === mod.defaultVisible)
)

function isVisible(mod: WorkbenchModuleDef): boolean {
  return isWorkbenchModuleVisible(prefs.value, mod)
}

function activeBadge(mod: WorkbenchModuleDef): string | null {
  return mod.getActiveBadge ? mod.getActiveBadge(props.state) : null
}

async function onToggleModule(mod: WorkbenchModuleDef) {
  const next = !isVisible(mod)
  try {
    await api.updatePreferences(buildModuleVisibilityPatch(mod, next))
    emit('notify', next ? `已显示「${mod.label}」` : `已隐藏「${mod.label}」`)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onApplyMinimal() {
  if (isMinimalMode.value) return
  try {
    await api.updatePreferences(buildBulkModuleVisibilityPatch(allModules.value, () => false))
    emit('notify', '已切换至极简模式（仅保留核心基础能力）')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onApplyShowAll() {
  if (isAllVisible.value) return
  try {
    await api.updatePreferences(buildBulkModuleVisibilityPatch(allModules.value, () => true))
    emit('notify', '已显示全部可选功能模块')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onSetHomeLayout(mode: 'launchpad' | 'sidebar') {
  if (homeLayout.value === mode) return
  try {
    await api.updatePreferences({ home_layout: mode })
    emit('notify', mode === 'sidebar' ? '已切换为「经典侧栏列表」' : '已切换为「网格主页」')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onPowerInherit(enabled: boolean) {
  try {
    await api.updatePreferences({ detached_power_inherit: enabled })
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onResetDefaults() {
  if (isDefaultState.value) return
  try {
    await api.updatePreferences(buildBulkModuleVisibilityPatch(allModules.value, (mod) => mod.defaultVisible))
    emit('notify', '已恢复功能模块默认显示方案')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}
</script>

<template>
  <div class="max-w-[500px] space-y-5">
    <!-- Header + Quick Presets -->
    <div class="flex items-start justify-between gap-3">
      <div class="min-w-0">
        <div class="flex items-center gap-2">
          <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">功能模块</h2>
          <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] font-mono text-[10.5px] text-[var(--ddt-text-secondary)]">
            已显示 {{ visibleCount }} / {{ allModules.length }}
          </span>
        </div>
        <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
          按需开关主页与侧栏左下角的可选小功能，隐藏用不到的工具以释放更多账号列表空间
        </p>
      </div>
    </div>

    <!-- Windows keeps the selected layout throughout the session. -->
    <div id="sec-home-layout" class="px-3 py-2 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
      <div class="min-w-0">
        <div class="font-medium text-[12px] text-[var(--ddt-text-primary)]">{{ isMacOS ? '未登录时的主页样式' : '工作台模式' }}</div>
        <div v-if="!isMacOS" class="text-[11px] text-[var(--ddt-text-secondary)] mt-0.5">
          {{ homeLayout === 'sidebar'
            ? '在主窗切换账号，可单独弹出。关闭独立窗口会收回账号，保持在线。'
            : '每个账号独立打开。关闭游戏窗口会退出该账号，游戏运行时关闭管理器只会将其隐藏到托盘。' }}
          <div v-if="state?.sessions?.length" class="mt-1 text-[var(--ddt-text-muted)]">
            {{ homeLayout === 'sidebar' ? '切换到网格会弹出所有在线账号。' : '切换到列表会收回所有独立窗口。' }}
          </div>
        </div>
        <div v-else class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5">
          {{
            homeLayout === 'sidebar'
              ? '当前：始终保持左侧账号列表，未登录时右侧为空白画布'
              : '当前：未登录账号时展开全窗口账号卡片网格'
          }}
        </div>
      </div>
      <div class="flex items-center bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] p-0.5 rounded-[var(--ddt-radius-sm)] shrink-0">
        <button
          type="button"
          class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
          :class="
            homeLayout === 'launchpad'
              ? 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
              : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
          "
          @click="onSetHomeLayout('launchpad')"
        >
          {{ isMacOS ? '网格主页' : '网格 · 独立窗口' }}
        </button>
        <button
          type="button"
          class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] text-[11px] cursor-pointer transition"
          :class="
            homeLayout === 'sidebar'
              ? 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
              : 'text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)]'
          "
          @click="onSetHomeLayout('sidebar')"
        >
          {{ isMacOS ? '经典侧栏' : '列表 · 单窗口' }}
        </button>
      </div>
    </div>

    <label v-if="!isMacOS" class="flex items-center gap-2 text-[12px] text-[var(--ddt-text-secondary)] cursor-pointer">
      <input type="checkbox" :checked="!!prefs?.detached_power_inherit" @change="onPowerInherit(($event.target as HTMLInputElement).checked)" />
      弹出独立窗口时沿用主窗的力度表开关，之后各窗口单独控制
    </label>

    <!-- Quick Batch Bar -->
    <div id="sec-workbench-modules" class="px-3 py-2 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-2">
      <span class="text-[11px] text-[var(--ddt-text-secondary)]">一键切换方案（实时同步主窗口）</span>
      <div class="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          :disabled="isMinimalMode"
          class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border text-[11px] transition cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
          :class="
            isMinimalMode
              ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
              : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-primary)]'
          "
          title="关闭全部可选模块，只保留设置与静音等基础能力"
          @click="onApplyMinimal"
        >
          极简模式
        </button>
        <button
          type="button"
          :disabled="isDefaultState"
          class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-primary)] transition cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
          title="恢复出厂默认模块显隐方案"
          @click="onResetDefaults"
        >
          恢复默认
        </button>
        <button
          type="button"
          :disabled="isAllVisible"
          class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] transition cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed"
          title="显示当前版本所有可选功能模块"
          @click="onApplyShowAll"
        >
          全部开启
        </button>
      </div>
    </div>

    <!-- Group 1: Docked Vertical Panels -->
    <section v-if="panelModules.length > 0" class="space-y-2">
      <div>
        <div class="font-medium text-[var(--ddt-text-primary)]">左下角独立面板</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)]">停靠在侧栏左下角并占用纵向高度，不需要时关闭可显著增加账号列表可视区域</div>
      </div>

      <div class="space-y-2">
        <div
          v-for="mod in panelModules"
          :key="mod.id"
          class="p-2.5 rounded-[var(--ddt-radius-md)] border flex items-center gap-2.5 transition"
          :class="
            isVisible(mod)
              ? 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)]'
              : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] opacity-80'
          "
        >
          <div
            class="w-[30px] h-[30px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center shrink-0 transition"
            :class="
              isVisible(mod)
                ? 'border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]'
                : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-muted)]'
            "
          >
            <Icon :name="mod.icon" :size="15" />
          </div>

          <div class="min-w-0 flex-1">
            <div class="flex items-center gap-1.5 flex-wrap">
              <span class="font-medium text-[12.5px] text-[var(--ddt-text-primary)]">{{ mod.label }}</span>
              <span
                v-if="activeBadge(mod)"
                class="px-1.5 py-[1px] rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-success-border)] bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] text-[10px] font-medium leading-tight"
              >
                {{ activeBadge(mod) }}
              </span>
              <span
                v-for="place in mod.placements"
                :key="place"
                class="px-1 py-[1px] rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] text-[9.5px] text-[var(--ddt-text-muted)] leading-tight"
              >
                {{ place }}
              </span>
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-snug">
              {{ mod.description }}
            </div>
          </div>

          <div class="flex items-center gap-2 shrink-0">
            <button
              v-if="mod.settingsTab"
              type="button"
              class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] cursor-pointer transition"
              @click="emit('select-tab', mod.settingsTab)"
            >
              {{ mod.settingsTabLabel || '配置' }}
            </button>

            <button
              type="button"
              role="switch"
              :aria-checked="isVisible(mod)"
              :aria-label="`切换显示${mod.label}`"
              class="relative inline-flex h-[20px] w-[36px] items-center rounded-full border transition-colors cursor-pointer shrink-0"
              :class="
                isVisible(mod)
                  ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)]'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border-strong)]'
              "
              @click="onToggleModule(mod)"
            >
              <span
                class="inline-block h-[14px] w-[14px] rounded-full transition-transform shadow-xs"
                :class="
                  isVisible(mod)
                    ? 'translate-x-[18px] bg-white'
                    : 'translate-x-[2px] bg-[var(--ddt-text-muted)]'
                "
              />
            </button>
          </div>
        </div>
      </div>
    </section>

    <!-- Group 2: Compact Footer & Header Quick Controls -->
    <section v-if="toolbarModules.length > 0" class="space-y-2 pt-4 border-t border-[var(--ddt-border)]">
      <div>
        <div class="font-medium text-[var(--ddt-text-primary)]">底部与顶栏快捷入口</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)]">控制侧栏底条、收起窄栏及启动台顶栏的功能按钮与快捷下拉框，关闭入口不影响功能本身</div>
      </div>

      <div class="space-y-2">
        <div
          v-for="mod in toolbarModules"
          :key="mod.id"
          class="p-2.5 rounded-[var(--ddt-radius-md)] border flex items-center gap-2.5 transition"
          :class="
            isVisible(mod)
              ? 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)]'
              : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] opacity-80'
          "
        >
          <div
            class="w-[30px] h-[30px] rounded-[var(--ddt-radius-sm)] border flex items-center justify-center shrink-0 transition"
            :class="
              isVisible(mod)
                ? 'border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]'
                : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-muted)]'
            "
          >
            <Icon :name="mod.icon" :size="15" />
          </div>

          <div class="min-w-0 flex-1">
            <div class="flex items-center gap-1.5 flex-wrap">
              <span class="font-medium text-[12.5px] text-[var(--ddt-text-primary)]">{{ mod.label }}</span>
              <span
                v-if="activeBadge(mod)"
                class="px-1.5 py-[1px] rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-success-border)] bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] text-[10px] font-medium leading-tight"
              >
                {{ activeBadge(mod) }}
              </span>
              <span
                v-for="place in mod.placements"
                :key="place"
                class="px-1 py-[1px] rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] text-[9.5px] text-[var(--ddt-text-muted)] leading-tight"
              >
                {{ place }}
              </span>
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-snug">
              {{ mod.description }}
            </div>
          </div>

          <div class="flex items-center gap-2 shrink-0">
            <button
              v-if="mod.settingsTab"
              type="button"
              class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-accent)] cursor-pointer transition"
              @click="emit('select-tab', mod.settingsTab)"
            >
              {{ mod.settingsTabLabel || '配置' }}
            </button>

            <button
              type="button"
              role="switch"
              :aria-checked="isVisible(mod)"
              :aria-label="`切换显示${mod.label}`"
              class="relative inline-flex h-[20px] w-[36px] items-center rounded-full border transition-colors cursor-pointer shrink-0"
              :class="
                isVisible(mod)
                  ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)]'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border-strong)]'
              "
              @click="onToggleModule(mod)"
            >
              <span
                class="inline-block h-[14px] w-[14px] rounded-full transition-transform shadow-xs"
                :class="
                  isVisible(mod)
                    ? 'translate-x-[18px] bg-white'
                    : 'translate-x-[2px] bg-[var(--ddt-text-muted)]'
                "
              />
            </button>
          </div>
        </div>
      </div>
    </section>

    <!-- Always-On Core Capabilities Notice -->
    <section class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-1.5">
      <div class="flex items-center justify-between gap-2">
        <span class="font-medium text-[11.5px] text-[var(--ddt-text-primary)]">始终保留的核心基础能力</span>
        <span class="text-[10px] text-[var(--ddt-text-muted)]">不可隐藏</span>
      </div>
      <div class="flex flex-wrap gap-1.5 text-[11px] text-[var(--ddt-text-secondary)]">
        <span class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)]">设置中心入口</span>
        <span class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)]">全局静音控制</span>
        <span class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)]">账号列表与系统通知</span>
      </div>
      <p class="text-[10.5px] text-[var(--ddt-text-muted)] pt-0.5">
        小贴士：在主窗口侧栏左下角工具条右键，可直接快速勾选要显示的模块或跳转回本页。
      </p>
    </section>
  </div>
</template>
