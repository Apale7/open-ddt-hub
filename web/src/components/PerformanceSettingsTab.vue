<script setup lang="ts">
import { computed, ref } from 'vue'
import Icon from './Icon.vue'
import SpeedDisclaimerModal from './SpeedDisclaimerModal.vue'
import { api } from '../api'
import type { AppState, BackgroundSyncMode, FlashQuality, LoadingAccelMode, Preferences } from '../types'
import { buildModuleVisibilityPatch, isCoreModuleVisible } from '../utils/workbenchModules'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
  (e: 'select-tab', tab: string): void
}>()

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')

const FLASH_QUALITIES: { key: FlashQuality; label: string; desc: string }[] = [
  { key: 'low', label: '低', desc: '关闭矢量抗锯齿，CPU 占用最低' },
  { key: 'medium', label: '中', desc: '2×2 矢量抗锯齿，兼顾清晰度与轻量开销' },
  { key: 'high', label: '高', desc: '4×4 矢量抗锯齿 + 静态位图平滑（推荐：画质与 CPU 占用最均衡）' },
  { key: 'best', label: '极高', desc: '4×4 抗锯齿 + 强制逐帧动态位图重采样（CPU 占用显著增高，对位图画面提升极小）' },
]

const LOADING_ACCEL_MODES: { key: LoadingAccelMode; label: string; sub: string; desc: string }[] = [
  {
    key: 'standard',
    label: '标准',
    sub: '原生基线',
    desc: '沿用原服加载器和游戏缓存，关闭自动提速、共享资源缓存与预取。保留房间识别、提醒和手动变速等辅助功能。',
  },
  {
    key: 'fast',
    label: '高速',
    sub: '仅加速登录',
    desc: '预载组件，复用登录配置与静态 XML，加载期间临时提速。进服后恢复所选速度，人物、背包和战斗资源由原服加载器管理。',
  },
  {
    key: 'turbo',
    label: '极速',
    sub: '预解析与共享缓存',
    desc: '尝试并发加载、资源预解析和内存图标包。进服后仍会接管部分资源。若感觉卡顿，可切回高速或标准。',
  },
]

const BG_SYNC_MODES: { key: BackgroundSyncMode; label: string; sub: string; desc: string }[] = [
  {
    key: 'off',
    label: '关闭',
    sub: '后台节能',
    desc: '后台账号可自然降帧。高速和极速档在登录及刷新期间会短暂保持同步。',
  },
  {
    key: 'smart',
    label: '智能同步',
    sub: '房间与战斗同步',
    desc: '房间及战斗期间保持后台同步，回主城后允许自然降帧，适合多开刷副本。',
  },
  {
    key: 'always',
    label: '始终同步',
    sub: '全程后台同步',
    desc: '所有后台账号全程维持满帧不降帧（含主城站街与活动动画），适合需要主城动画持续推进的场景。',
  },
]

const prefs = computed(() => props.state?.preferences)
const activeFlashQuality = computed<FlashQuality>(() => prefs.value?.flash_quality || 'high')
const activeFlashQualityDesc = computed(
  () => FLASH_QUALITIES.find((q) => q.key === activeFlashQuality.value)?.desc || FLASH_QUALITIES[2].desc
)
const activeLoadingAccelMode = computed<LoadingAccelMode>(() => prefs.value?.loading_accel_mode || 'fast')
const activeLoadingAccelDesc = computed(
  () => LOADING_ACCEL_MODES.find((m) => m.key === activeLoadingAccelMode.value)?.desc || LOADING_ACCEL_MODES[1].desc
)
const activeBgSyncMode = computed<BackgroundSyncMode>(() => prefs.value?.background_sync_mode || 'smart')
const activeBgSyncDesc = computed(
  () => BG_SYNC_MODES.find((m) => m.key === activeBgSyncMode.value)?.desc || BG_SYNC_MODES[1].desc
)
const activeSessionId = computed(() => props.state?.active_session_id || '')
const activeSession = computed(() => props.state?.sessions.find((s) => s.id === activeSessionId.value) || null)
const loadingModeLabel = (mode?: LoadingAccelMode) => LOADING_ACCEL_MODES.find((m) => m.key === mode)?.label
const runningModeLabel = computed(() => loadingModeLabel(activeSession.value?.loading_accel_mode))
const speedPanelVisible = computed(() => isCoreModuleVisible(prefs.value, 'speed'))

const fontChangedWhileOnline = ref(false)
const showSpeedDisclaimerModal = ref(false)
const busySpeedDisclaimer = ref(false)

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function setFontEnhance(enabled: boolean) {
  if (prefs.value?.font_enhance === enabled) return
  try {
    await api.updatePreferences({ font_enhance: enabled })
    if ((props.state?.sessions.length || 0) > 0) {
      fontChangedWhileOnline.value = true
    }
    emit(
      'notify',
      enabled
        ? isMacOS
          ? '已切换为苹方高清字体（新开或重启生效）'
          : '已切换为优化字体（新开或重启生效）'
        : isMacOS
          ? '已切换为原生默认字体（新开或重启生效）'
          : '已切换为原生宋体（新开或重启生效）'
    )
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onRestartActiveSession() {
  if (!activeSessionId.value) return
  try {
    await api.restartSession(activeSessionId.value)
    fontChangedWhileOnline.value = false
    emit('notify', '正在重启当前活跃账号...')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onToggleSpeedPanel() {
  const next = !speedPanelVisible.value
  try {
    await api.updatePreferences(buildModuleVisibilityPatch({ id: 'speed' }, next))
    emit('notify', next ? '已在侧栏显示「游戏变速控制」面板' : '已隐藏侧栏「游戏变速控制」面板')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onConfirmSpeedDisclaimer() {
  if (busySpeedDisclaimer.value) return
  busySpeedDisclaimer.value = true
  try {
    await api.updatePreferences({ speed_disclaimer_accepted: true })
    showSpeedDisclaimerModal.value = false
    emit('notify', '已确认变速功能使用说明，现在可以正常开启变速')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busySpeedDisclaimer.value = false
  }
}

async function onRevokeSpeedDisclaimer() {
  try {
    await api.updatePreferences({ speed_disclaimer_accepted: false })
    emit('notify', '已重置变速确认状态并恢复原速，下次开启时将重新提示')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}
</script>

<template>
  <div class="max-w-[520px] space-y-5">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">画面与性能</h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        调整游戏渲染画质、字体清晰度、登录加载提速与后台运行性能
      </p>
    </div>

    <!-- 1. Flash Quality -->
    <section id="sec-flash-quality" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
      <div class="flex items-center justify-between">
        <span class="font-medium text-[var(--ddt-text-primary)]">Flash 矢量画质</span>
        <span class="text-[11px] text-[var(--ddt-accent)]">实时热切生效</span>
      </div>
      <div class="grid grid-cols-4 gap-1.5">
        <button
          v-for="q in FLASH_QUALITIES"
          :key="q.key"
          type="button"
          class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
          :class="
            activeFlashQuality === q.key
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
          "
          :title="q.desc"
          @click="patchPref({ flash_quality: q.key })"
        >
          <span class="inline-flex items-center justify-center gap-1">
            <span>{{ q.label }}</span>
            <span
              v-if="q.key === 'high'"
              class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
            >
              推荐
            </span>
          </span>
        </button>
      </div>
      <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
        {{ activeFlashQualityDesc }}
      </p>
      <p class="text-[11px] text-[var(--ddt-text-muted)]">
        <template v-if="prefs?.background_capture">
          当前已开启「后台画面保活」，后台账号将保持当前画质并持续渲染。
        </template>
        <template v-else>
          切换账号时保留所选画质。
        </template>
      </p>
    </section>

    <!-- 2. Font Enhance -->
    <section id="sec-font-enhance" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
      <div class="font-medium text-[var(--ddt-text-primary)]">游戏字体渲染</div>
      <div class="grid grid-cols-2 gap-2">
        <button
          type="button"
          class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
          :class="
            (prefs?.font_enhance ?? true)
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
          "
          @click="setFontEnhance(true)"
        >
          <div class="font-medium flex items-center justify-between">
            <span>优化字体（推荐）</span>
            <Icon v-if="prefs?.font_enhance ?? true" name="check" :size="13" class="text-[var(--ddt-accent)]" />
          </div>
          <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            {{ isMacOS ? '苹方-简 (PingFang SC) 平滑抗锯齿，Retina 文字清晰' : '内置高清字体，优化数字间距和多行排版' }}
          </div>
        </button>

        <button
          type="button"
          class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
          :class="
            !(prefs?.font_enhance ?? true)
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
          "
          @click="setFontEnhance(false)"
        >
          <div class="font-medium flex items-center justify-between">
            <span>原生字体</span>
            <Icon v-if="!(prefs?.font_enhance ?? true)" name="check" :size="13" class="text-[var(--ddt-accent)]" />
          </div>
          <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            {{ isMacOS ? '保持 Flash 默认原始字体渲染' : '保持原始点阵宋体，兼容图色脚本' }}
          </div>
        </button>
      </div>
      <div class="flex items-center justify-between gap-2">
        <span class="text-[11px] text-[var(--ddt-text-muted)]">切换字体后对新登录或重启后的账号生效。</span>
        <button
          v-if="fontChangedWhileOnline && activeSessionId"
          type="button"
          class="px-2.5 py-1 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] text-[11px] shrink-0 cursor-pointer"
          @click="onRestartActiveSession"
        >
          立即重启当前账号
        </button>
      </div>
    </section>

    <!-- 3. Login Loading Acceleration Mode -->
    <section id="sec-loading-accel" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
      <div class="flex items-center justify-between">
        <span class="font-medium text-[var(--ddt-text-primary)]">登录加载加速</span>
        <span class="text-[11px] text-[var(--ddt-text-muted)]">
          <template v-if="runningModeLabel">当前账号使用{{ runningModeLabel }}档 · </template>下次登录或刷新生效
        </span>
      </div>
      <div class="grid grid-cols-3 gap-1.5">
        <button
          v-for="m in LOADING_ACCEL_MODES"
          :key="m.key"
          type="button"
          class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
          :class="
            activeLoadingAccelMode === m.key
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
          "
          :title="m.desc"
          :aria-pressed="activeLoadingAccelMode === m.key"
          @click="patchPref({ loading_accel_mode: m.key }, `已选择「${m.label}」，下次登录或刷新时生效`)"
        >
          <div class="text-[12px] flex items-center justify-center gap-1">
            <span>{{ m.label }}</span>
            <span
              v-if="m.key === 'fast'"
              class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
            >
              推荐
            </span>
            <span
              v-else-if="m.key === 'turbo'"
              class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-amber-500/15 text-amber-600 dark:text-amber-400"
            >
              实验
            </span>
          </div>
          <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal mt-0.5">{{ m.sub }}</div>
        </button>
      </div>
      <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
        {{ activeLoadingAccelDesc }}
      </p>
      <p
        v-if="runningModeLabel && activeSession?.loading_accel_mode !== activeLoadingAccelMode"
        class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed"
      >
        当前游戏不受影响。刷新此账号将重新登录并应用新档位。
      </p>
    </section>

    <!-- 4. Background Sync Mode -->
    <section
      id="sec-bg-sync"
      class="space-y-2"
      :class="!isMacOS ? 'pb-4 border-b border-[var(--ddt-border)]' : ''"
    >
      <div class="flex items-center justify-between">
        <span class="font-medium text-[var(--ddt-text-primary)]">后台同步（防后台降帧）</span>
        <span class="text-[11px] text-[var(--ddt-accent)]">
          {{ prefs?.background_capture ? '已由后台画面保活接管' : '实时热切生效' }}
        </span>
      </div>
      <div class="grid grid-cols-3 gap-1.5" :class="prefs?.background_capture ? 'opacity-65' : ''">
        <button
          v-for="m in BG_SYNC_MODES"
          :key="m.key"
          type="button"
          class="py-1.5 px-2 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
          :class="
            activeBgSyncMode === m.key
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
          "
          :title="m.desc"
          :aria-pressed="activeBgSyncMode === m.key"
          @click="patchPref({ background_sync_mode: m.key })"
        >
          <div class="text-[12px] flex items-center justify-center gap-1">
            <span>{{ m.label }}</span>
            <span
              v-if="m.key === 'smart'"
              class="px-1 py-0.2 rounded-[2px] text-[9px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
            >
              默认推荐
            </span>
          </div>
          <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal mt-0.5">{{ m.sub }}</div>
        </button>
      </div>
      <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
        {{ activeBgSyncDesc }}
      </p>
      <label
        v-if="!isMacOS && activeBgSyncMode === 'off' && !prefs?.background_capture"
        class="flex items-center justify-between gap-3 cursor-pointer pt-1"
      >
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">加速时同步房间和战斗</div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
            加速时保持后台战斗进度，可能增加 CPU 占用。恢复原速或离房后可继续降帧。
          </p>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
          aria-label="加速时同步房间和战斗"
          :checked="prefs?.speed_battle_sync ?? true"
          @change="patchPref({ speed_battle_sync: ($event.target as HTMLInputElement).checked })"
        />
      </label>
    </section>

    <!-- 5. Background Capture / Keep-Alive (Windows only) -->
    <section v-if="!isMacOS" id="sec-bg-capture" class="space-y-2 pb-4 border-b border-[var(--ddt-border)]">
      <label
        class="flex items-center justify-between gap-3 cursor-pointer"
        title="开启后后台与最小化账号会持续渲染画面，将增加 CPU/GPU 性能损耗与功耗，如无必要请勿开启。"
      >
        <div>
          <div class="flex items-center gap-1.5">
            <span class="font-medium text-[var(--ddt-text-primary)]">后台画面保活</span>
            <span
              v-if="prefs?.background_capture"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
            >
              已开启
            </span>
            <span v-else class="text-[11px] text-[var(--ddt-accent)] font-normal">实时热切</span>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            开启后会增加性能损耗与功耗，如无必要请勿开启
          </p>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
          :checked="prefs?.background_capture ?? false"
          @change="
            patchPref(
              { background_capture: ($event.target as HTMLInputElement).checked },
              ($event.target as HTMLInputElement).checked ? '已开启后台画面保活' : '已关闭后台画面保活'
            )
          "
        />
      </label>
    </section>

    <!-- 6. Speed Control Panel Visibility + Disclaimer Status (Windows only) -->
    <section
      v-if="!isMacOS"
      id="sec-speed-risk"
      class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5"
    >
      <div class="flex items-center justify-between gap-2 flex-wrap">
        <div class="flex items-center gap-1.5">
          <Icon name="zap" :size="13" class="text-[var(--ddt-accent)]" />
          <span class="font-medium text-[var(--ddt-text-primary)]">游戏变速控制与使用说明</span>
          <span
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] border"
            :class="
              prefs?.speed_disclaimer_accepted
                ? 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                : 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-muted)] border-[var(--ddt-border)]'
            "
          >
            {{ prefs?.speed_disclaimer_accepted ? '说明已确认' : '尚未确认' }}
          </span>
        </div>
        <button
          type="button"
          class="h-[22px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-accent)] cursor-pointer transition"
          @click="emit('select-tab', 'hotkeys')"
        >
          变速快捷键（{{ prefs?.hotkey_toggle_speed || 'Alt+S' }}）›
        </button>
      </div>

      <!-- Two-way synced sidebar module visibility toggle -->
      <div class="p-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] flex items-center justify-between gap-3">
        <div class="min-w-0">
          <div class="font-medium text-[12px] text-[var(--ddt-text-primary)]">在主窗口侧栏显示「游戏变速控制」面板</div>
          <div class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5">
            开启后在侧栏左下角展示无级变速滑条与档位（与「窗口与布局 › 功能模块」实时同步）
          </div>
        </div>
        <button
          type="button"
          role="switch"
          :aria-checked="speedPanelVisible"
          aria-label="在侧栏显示游戏变速控制面板"
          class="relative inline-flex h-[20px] w-[36px] items-center rounded-full border transition-colors cursor-pointer shrink-0"
          :class="
            speedPanelVisible
              ? 'bg-[var(--ddt-accent)] border-[var(--ddt-accent)]'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border-strong)]'
          "
          @click="onToggleSpeedPanel"
        >
          <span
            class="inline-block h-[14px] w-[14px] rounded-full transition-transform shadow-xs"
            :class="
              speedPanelVisible
                ? 'translate-x-[18px] bg-white'
                : 'translate-x-[2px] bg-[var(--ddt-text-muted)]'
            "
          />
        </button>
      </div>

      <div class="flex items-center justify-between gap-3 pt-0.5">
        <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
          {{
            prefs?.speed_disclaimer_accepted
              ? '您已阅读并确认变速功能风险说明，可正常在侧栏、独立窗或用快捷键开启变速。'
              : '手动变速默认处于锁定状态，首次开启前需阅读并确认风险说明（确认一次即可）。'
          }}
        </p>
        <div class="shrink-0">
          <button
            v-if="prefs?.speed_disclaimer_accepted"
            type="button"
            class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer transition"
            @click="onRevokeSpeedDisclaimer"
          >
            重新锁定
          </button>
          <button
            v-else
            type="button"
            class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium cursor-pointer transition"
            @click="showSpeedDisclaimerModal = true"
          >
            查看并确认
          </button>
        </div>
      </div>
    </section>

    <SpeedDisclaimerModal
      :open="showSpeedDisclaimerModal"
      :busy="busySpeedDisclaimer"
      @confirm="onConfirmSpeedDisclaimer"
      @cancel="showSpeedDisclaimerModal = false"
    />
  </div>
</template>
