<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import PowerTableSettingsSection from './PowerTableSettingsSection.vue'
import { api } from '../api'
import { edition } from '../edition'
import type { AppState, Preferences } from '../types'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')

const GUIDE_COLOR_SWATCHES = [
  { hex: '#00E5FF', label: '青色' },
  { hex: '#FFD600', label: '明黄' },
  { hex: '#FF5252', label: '珊瑚红' },
  { hex: '#4ADE80', label: '翠绿' },
  { hex: '#FFFFFF', label: '纯白' },
]

const HEIGHT_GUIDE_MODES: { divisions: 3 | 4 | 5 | 6; label: string; sub: string }[] = [
  { divisions: 3, label: '三等分', sub: '2 条水平线' },
  { divisions: 4, label: '四等分', sub: '3 条水平线' },
  { divisions: 5, label: '五等分', sub: '4 条水平线' },
  { divisions: 6, label: '六等分', sub: '5 条水平线' },
]

const prefs = computed(() => props.state?.preferences)
const activeSessionId = computed(() => props.state?.active_session_id || '')
const activeSession = computed(() => props.state?.sessions.find((s) => s.id === activeSessionId.value) || null)
const activeInBattle = computed(() => Boolean(activeSession.value?.stage === 'online' && activeSession.value?.in_battle))

const localOpacity = ref(65)

watch(
  () => prefs.value?.guides_opacity,
  (val) => {
    if (typeof val === 'number' && val > 0) {
      localOpacity.value = val
    }
  },
  { immediate: true }
)

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

function onOpacityCommit() {
  void patchPref({ guides_opacity: Number(localOpacity.value) })
}
</script>

<template>
  <div class="max-w-[520px] space-y-5">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">实战辅助（标尺、力度表与秘境）</h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        严格对齐游戏实际 5:3 渲染区域，辅助高抛/半抛/65度精确测距、力度速查与秘境羁绊追踪
      </p>
    </div>

    <section id="sec-measure-guides" class="space-y-3.5 pb-4 border-b border-[var(--ddt-border)]">
      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">底部 0–10 屏距刻度尺</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            在游戏正下方渲染 10 等分屏距标尺（含 0.5 / 0.1 细分刻度），不破坏 5:3 画面比例
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.ruler_enabled ?? false"
          @change="patchPref({ ruler_enabled: ($event.target as HTMLInputElement).checked })"
        />
      </label>

      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-2">
            <span>横向屏距辅助线（9 条竖向虚线）</span>
            <span
              v-if="prefs?.guides_enabled"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal border"
              :class="
                activeInBattle
                  ? 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                  : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border-[var(--ddt-accent-border)]'
              "
            >
              {{ activeInBattle ? '对战中 · 正在展示' : '已开启 · 进战自动展示' }}
            </span>
          </div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            仅在进入游戏对战（角度/力度条出现时）自动展示，大厅、房间与结算页自动隐藏；全程不抢游戏焦点
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.guides_enabled ?? false"
          @change="patchPref({ guides_enabled: ($event.target as HTMLInputElement).checked })"
        />
      </label>

      <div class="space-y-2">
        <label class="flex items-center justify-between cursor-pointer">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-2">
              <span>纵向高差辅助线（水平等分虚线）</span>
              <span
                v-if="prefs?.height_guides_enabled"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal border"
                :class="
                  activeInBattle
                    ? 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                    : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border-[var(--ddt-accent-border)]'
                "
              >
                {{ activeInBattle ? '对战中 · 正在展示' : '已开启 · 进战自动展示' }}
              </span>
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)]">
              沿游戏画面纵向等分绘制水平虚线，辅助判断目标高低差；同样仅在对战中自动展示
            </div>
          </div>
          <input
            type="checkbox"
            class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
            :checked="prefs?.height_guides_enabled ?? false"
            @change="patchPref({ height_guides_enabled: ($event.target as HTMLInputElement).checked })"
          />
        </label>

        <div class="pl-2.5 border-l-2 border-[var(--ddt-border)] space-y-1.5">
          <div class="flex items-center justify-between text-[11px]">
            <span class="font-medium text-[var(--ddt-text-secondary)]">高差分割档位</span>
            <span class="text-[var(--ddt-text-muted)]">支持 3 / 4 / 5 / 6 等分屏幕高度</span>
          </div>
          <div class="grid grid-cols-4 gap-1.5">
            <button
              v-for="mode in HEIGHT_GUIDE_MODES"
              :key="mode.divisions"
              type="button"
              class="py-1.5 px-1.5 rounded-[var(--ddt-radius-md)] border text-center transition cursor-pointer"
              :class="
                (prefs?.height_guides_divisions || 3) === mode.divisions
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
                  : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
              "
              @click="patchPref({ height_guides_divisions: mode.divisions })"
            >
              <div class="text-[12px]">{{ mode.label }}</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">{{ mode.sub }}</div>
            </button>
          </div>
        </div>
      </div>

      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">显示辅助虚线数字标号</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            在横向屏距线顶端（1–9）与高差辅助线左侧（1–5）显示半透明角标，快速区分格数
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.guides_show_labels ?? true"
          @change="patchPref({ guides_show_labels: ($event.target as HTMLInputElement).checked })"
        />
      </label>

      <component
        :is="edition.MeasureExtra"
        v-if="!isMacOS && edition.MeasureExtra"
        :state="state"
        @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
      />
    </section>

    <section class="space-y-4">
      <div class="space-y-2">
        <div class="font-medium text-[var(--ddt-text-primary)]">辅助虚线颜色</div>
        <div class="flex items-center gap-2 flex-wrap">
          <button
            v-for="sw in GUIDE_COLOR_SWATCHES"
            :key="sw.hex"
            type="button"
            class="h-[28px] px-2.5 rounded-[var(--ddt-radius-md)] border flex items-center gap-1.5 cursor-pointer transition"
            :class="
              (prefs?.guides_color || '#00E5FF').toUpperCase() === sw.hex
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] font-medium'
                : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
            "
            @click="patchPref({ guides_color: sw.hex })"
          >
            <span class="w-3 h-3 rounded-full border border-black/20" :style="{ backgroundColor: sw.hex }" />
            <span>{{ sw.label }}</span>
          </button>

          <label class="h-[28px] px-2 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] flex items-center gap-1.5 cursor-pointer">
            <input
              type="color"
              class="w-4 h-4 border-0 p-0 bg-transparent cursor-pointer"
              :value="prefs?.guides_color || '#00E5FF'"
              @change="patchPref({ guides_color: ($event.target as HTMLInputElement).value })"
            />
            <span class="text-[11px] text-[var(--ddt-text-secondary)]">自定义</span>
          </label>
        </div>
      </div>

      <div class="space-y-1.5">
        <div class="flex items-center justify-between">
          <span class="font-medium text-[var(--ddt-text-primary)]">辅助虚线不透明度</span>
          <span class="font-mono text-[var(--ddt-accent)]">{{ localOpacity }}%</span>
        </div>
        <input
          v-model.number="localOpacity"
          type="range"
          min="15"
          max="95"
          step="5"
          class="w-full accent-[var(--ddt-accent)] cursor-pointer"
          @change="onOpacityCommit"
        />
        <div class="flex justify-between text-[10px] text-[var(--ddt-text-muted)]">
          <span>柔和 15%</span>
          <span>清晰 95%</span>
        </div>
      </div>
    </section>

    <!-- Power Reference Table -->
    <PowerTableSettingsSection :state="state" @notify="(msg, isErr) => emit('notify', msg, isErr)" />

    <!-- Labyrinth Helper -->
    <section id="sec-labyrinth" class="space-y-3 pt-4 border-t border-[var(--ddt-border)]">
      <div class="flex items-center justify-between">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">开启秘境助手浮窗（60 层 Buff 追踪与羁绊图鉴）</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            实时统计强体 / 狂热 / 血战套组数量、总属性与 16 种单选明细；也可从侧栏底部「力度表」旁的叠层按钮一键呼出
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.labyrinth_enabled ?? false"
          @change="patchPref({ labyrinth_enabled: ($event.target as HTMLInputElement).checked })"
        />
      </div>

      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">浮窗始终置顶</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">保持秘境助手悬浮在游戏画面上方，方便边打边核对凑羁绊进度</div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.labyrinth_float_topmost ?? true"
          @change="patchPref({ labyrinth_float_topmost: ($event.target as HTMLInputElement).checked })"
        />
      </label>

      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">进入秘境或过关选 Buff 时自动弹出</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            默认关闭，避免日常打扰；开启后检测到打开秘境面板或通关三选一时自动唤出浮窗
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.labyrinth_auto_open ?? false"
          @change="patchPref({ labyrinth_auto_open: ($event.target as HTMLInputElement).checked })"
        />
      </label>
    </section>
  </div>
</template>
