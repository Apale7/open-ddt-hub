<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { api } from '../api'
import { STREAMER_ENABLED } from '../edition/streamer'
import type { AppState, Preferences } from '../types'
import { DEFAULT_SPEED_PRESETS, getSpeedPresetHotkeyConflicts } from '../utils/speed'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

type HotkeyTarget = 'speed' | 'guides' | 'power_table' | 'prev_session' | 'next_session'
const recordingTarget = ref<HotkeyTarget | null>(null)

const prefs = computed(() => props.state?.preferences)
const speedPresetsCount = computed(() => {
  const list = prefs.value?.speed_presets
  return list && list.length > 0 ? Math.min(9, list.length) : DEFAULT_SPEED_PRESETS.length
})
const speedPresetConflictHints = computed(() => {
  if (!(prefs.value?.speed_preset_hotkeys ?? true)) return []
  const conflicts = getSpeedPresetHotkeyConflicts(prefs.value)
  const hints: string[] = []
  for (let i = 0; i < speedPresetsCount.value; i++) {
    const label = conflicts[i]
    if (label) {
      hints.push(`Alt+${i + 1} 已绑定给「${label}」`)
    }
  }
  return hints
})

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

function extractKeyToken(ev: KeyboardEvent): string {
  if (/^F([1-9]|1[0-2])$/i.test(ev.key)) return ev.key.toUpperCase()
  if (/^[a-zA-Z0-9]$/.test(ev.key)) return ev.key.toUpperCase()
  if (ev.code.startsWith('Key') && ev.code.length === 4) return ev.code.slice(3).toUpperCase()
  if (ev.code.startsWith('Digit') && ev.code.length === 6) return ev.code.slice(5)
  switch (ev.key) {
    case 'Tab':
      return 'Tab'
    case 'PageUp':
      return 'PageUp'
    case 'PageDown':
      return 'PageDown'
    case 'ArrowLeft':
      return 'Left'
    case 'ArrowRight':
      return 'Right'
    case 'ArrowUp':
      return 'Up'
    case 'ArrowDown':
      return 'Down'
    case '[':
    case '{':
      return '['
    case ']':
    case '}':
      return ']'
    case '-':
    case '_':
      return '-'
    case '=':
    case '+':
      return '='
    case '`':
    case '~':
      return '`'
    default:
      return ''
  }
}

function onCaptureKeyDown(ev: KeyboardEvent) {
  if (!recordingTarget.value) return
  ev.preventDefault()
  ev.stopImmediatePropagation()

  if (ev.key === 'Escape') {
    recordingTarget.value = null
    return
  }
  if (['Control', 'Alt', 'Shift', 'Meta'].includes(ev.key)) {
    return
  }

  const keyToken = extractKeyToken(ev)
  if (!keyToken) {
    emit('notify', '支持 A-Z、0-9、F1-F12、方向键、PageUp/Down、[ ] 等按键组合', true)
    return
  }

  const parts: string[] = []
  if (ev.ctrlKey) parts.push('Ctrl')
  if (ev.altKey) parts.push('Alt')
  if (ev.shiftKey) parts.push('Shift')
  parts.push(keyToken)
  const combo = parts.join('+')

  const target = recordingTarget.value
  recordingTarget.value = null

  if (target === 'speed') {
    void patchPref({ hotkey_toggle_speed: combo }, `已设置变速开关快捷键：${combo}`)
  } else if (target === 'guides') {
    void patchPref({ hotkey_toggle_guides: combo }, `已设置辅助线开关快捷键：${combo}`)
  } else if (target === 'power_table') {
    void patchPref({ hotkey_toggle_power_table: combo }, `已设置力度表开关快捷键：${combo}`)
  } else if (target === 'prev_session') {
    void patchPref({ hotkey_prev_session: combo }, `已设置上一个账号快捷键：${combo}`)
  } else if (target === 'next_session') {
    void patchPref({ hotkey_next_session: combo }, `已设置下一个账号快捷键：${combo}`)
  }
}

onMounted(() => {
  window.addEventListener('keydown', onCaptureKeyDown, true)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onCaptureKeyDown, true)
})
</script>

<template>
  <div id="sec-hotkeys-custom" class="max-w-[520px] space-y-5">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">快捷键与快捷交互</h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        在主窗口侧栏或游戏画面内均可直接响应，不会全局劫持其他桌面软件
      </p>
    </div>

    <div class="space-y-2.5">
      <!-- Toggle Speed Shortcut (Default Alt+S) -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">开启 / 关闭游戏变速</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">在 1.0× 原速与当前设定倍率（0.01× ~ 256×）之间瞬时切换（默认 Alt+S）</div>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
            :class="
              recordingTarget === 'speed'
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
            "
            @click="recordingTarget = recordingTarget === 'speed' ? null : 'speed'"
          >
            {{ recordingTarget === 'speed' ? '请按键...' : prefs?.hotkey_toggle_speed || '未设置' }}
          </button>
          <button
            v-if="prefs?.hotkey_toggle_speed"
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="清空禁用"
            @click="patchPref({ hotkey_toggle_speed: '' }, '已禁用变速快捷键')"
          >
            清空
          </button>
          <button
            v-else
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
            @click="patchPref({ hotkey_toggle_speed: 'Alt+S' }, '已恢复默认 Alt+S')"
          >
            默认
          </button>
        </div>
      </div>

      <!-- Direct Speed Preset Hotkeys (Alt+1 ~ Alt+9) -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2">
        <label class="flex items-center justify-between gap-3 cursor-pointer">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-2">
              <span>变速档位直达快捷键</span>
              <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] font-mono text-[10.5px] font-normal text-[var(--ddt-text-secondary)]">
                {{ speedPresetsCount > 1 ? `Alt+1 ~ Alt+${speedPresetsCount}` : 'Alt+1' }}
              </span>
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
              按侧栏常用档位顺序一键切档；重复按下当前已激活档位可关闭变速恢复 1.0×，可在侧栏拖拽调整档位顺序
            </div>
          </div>
          <input
            type="checkbox"
            class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-2"
            :checked="prefs?.speed_preset_hotkeys ?? true"
            @change="
              patchPref(
                { speed_preset_hotkeys: ($event.target as HTMLInputElement).checked },
                ($event.target as HTMLInputElement).checked ? '已开启变速档位快捷键（Alt+1~9）' : '已关闭变速档位快捷键'
              )
            "
          />
        </label>
        <div
          v-if="speedPresetConflictHints.length > 0"
          class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2 py-1"
        >
          冲突自动让位：{{ speedPresetConflictHints.join('、') }}，对应档位热键已自动跳过。
        </div>
      </div>

      <!-- Toggle Guides Shortcut -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">开启 / 关闭 辅助线</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">战斗中一键开关已在「实战辅助」中启用的横向/纵向辅助线（默认 Alt+G）</div>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
            :class="
              recordingTarget === 'guides'
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
            "
            @click="recordingTarget = recordingTarget === 'guides' ? null : 'guides'"
          >
            {{ recordingTarget === 'guides' ? '请按键...' : prefs?.hotkey_toggle_guides || '未设置' }}
          </button>
          <button
            v-if="prefs?.hotkey_toggle_guides"
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="清空禁用"
            @click="patchPref({ hotkey_toggle_guides: '' }, '已禁用辅助线快捷键')"
          >
            清空
          </button>
          <button
            v-else
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
            @click="patchPref({ hotkey_toggle_guides: 'Alt+G' }, '已恢复默认 Alt+G')"
          >
            默认
          </button>
        </div>
      </div>

      <!-- Toggle Power Table Shortcut (Default Alt+T) -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">开启 / 关闭 力度速查表</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">一键显示或隐藏平地力度表（底部贴靠栏或独立置顶浮窗，默认 Alt+T）</div>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
            :class="
              recordingTarget === 'power_table'
                ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
            "
            @click="recordingTarget = recordingTarget === 'power_table' ? null : 'power_table'"
          >
            {{ recordingTarget === 'power_table' ? '请按键...' : prefs?.hotkey_toggle_power_table || '未设置' }}
          </button>
          <button
            v-if="prefs?.hotkey_toggle_power_table"
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
            title="清空禁用"
            @click="patchPref({ hotkey_toggle_power_table: '' }, '已禁用力度表快捷键')"
          >
            清空
          </button>
          <button
            v-else
            type="button"
            class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
            @click="patchPref({ hotkey_toggle_power_table: 'Alt+T' }, '已恢复默认 Alt+T')"
          >
            默认
          </button>
        </div>
      </div>

      <!-- Optional Custom Prev/Next Session Shortcuts -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
        <div class="flex items-center justify-between gap-3">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)]">自定义：切换到上一个已登录账号</div>
            <div class="text-[11px] text-[var(--ddt-text-muted)]">除内置 Ctrl+Shift+Tab / Ctrl+PgUp 外，可额外绑定顺手按键（如 Alt+Q）</div>
          </div>
          <div class="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
              :class="
                recordingTarget === 'prev_session'
                  ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                  : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
              "
              @click="recordingTarget = recordingTarget === 'prev_session' ? null : 'prev_session'"
            >
              {{ recordingTarget === 'prev_session' ? '请按键...' : prefs?.hotkey_prev_session || '未设置' }}
            </button>
            <button
              v-if="prefs?.hotkey_prev_session"
              type="button"
              class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
              @click="patchPref({ hotkey_prev_session: '' }, '已清空自定义上一个账号快捷键')"
            >
              清空
            </button>
          </div>
        </div>

        <div class="pt-2 border-t border-[var(--ddt-border)] flex items-center justify-between gap-3">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)]">自定义：切换到下一个已登录账号</div>
            <div class="text-[11px] text-[var(--ddt-text-muted)]">除内置 Ctrl+Tab / Ctrl+PgDn 外，可额外绑定顺手按键（如 Alt+E）</div>
          </div>
          <div class="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              class="min-w-[92px] h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border font-mono text-[12px] cursor-pointer transition"
              :class="
                recordingTarget === 'next_session'
                  ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] animate-pulse'
                  : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] hover:border-[var(--ddt-accent)]'
              "
              @click="recordingTarget = recordingTarget === 'next_session' ? null : 'next_session'"
            >
              {{ recordingTarget === 'next_session' ? '请按键...' : prefs?.hotkey_next_session || '未设置' }}
            </button>
            <button
              v-if="prefs?.hotkey_next_session"
              type="button"
              class="h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
              @click="patchPref({ hotkey_next_session: '' }, '已清空自定义下一个账号快捷键')"
            >
              清空
            </button>
          </div>
        </div>
      </div>

      <!-- Built-in Browser Tab Operations -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] space-y-2">
        <div class="text-[12px] font-medium text-[var(--ddt-text-primary)]">常用快捷操作（始终生效）</div>

        <div class="flex items-center justify-between gap-3 text-[11px]">
          <span class="text-[var(--ddt-text-secondary)]">切换到下一个已登录账号（首尾循环）</span>
          <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
            Ctrl+Tab / Ctrl+PgDn
          </span>
        </div>

        <div class="flex items-center justify-between gap-3 text-[11px]">
          <span class="text-[var(--ddt-text-secondary)]">切换到上一个已登录账号（首尾循环）</span>
          <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
            Ctrl+Shift+Tab / Ctrl+PgUp
          </span>
        </div>

        <div class="flex items-center justify-between gap-3 text-[11px]">
          <span class="text-[var(--ddt-text-secondary)]">按列表顺序直达第 1 ~ 9 个已登录账号</span>
          <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
            Ctrl + 1 ~ 9
          </span>
        </div>

        <div class="flex items-center justify-between gap-3 text-[11px]">
          <span class="text-[var(--ddt-text-secondary)]">直接退出关闭已登录账号（展开或收起侧栏均支持）</span>
          <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
            鼠标中键点击
          </span>
        </div>

        <div class="flex items-center justify-between gap-3 text-[11px]">
          <span class="text-[var(--ddt-text-secondary)]">一键重置外观为默认浅色（自定义样式急救）</span>
          <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
            Ctrl+Alt+Shift+R
          </span>
        </div>

        <div v-if="STREAMER_ENABLED" class="flex items-center justify-between gap-3 text-[11px]">
          <span class="text-[var(--ddt-text-secondary)]">一键紧急清空全部海克斯/玩法效果（不可被玩法屏蔽）</span>
          <span class="px-2 py-0.5 bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[var(--ddt-text-primary)] shrink-0">
            Ctrl+Shift+F12
          </span>
        </div>
      </div>
    </div>
  </div>
</template>
