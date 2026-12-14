<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { edition } from '../edition'
import { STYLE_TAG_OPTIONS, buildAIChatBubblePrompt, type PromptBaseMode } from '../theme/prompt'
import type {
  AppState,
  ChatAlertClickMode,
  ChatAlertDirection,
  ChatAlertStyle,
  Preferences,
} from '../types'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')
const prefs = computed(() => props.state?.preferences)
const isWindowsLaunchpad = computed(() => !isMacOS && prefs.value?.home_layout === 'launchpad')

const chatDetailsOpen = ref(false)
const localChatWidth = ref(236)
const localChatOpacity = ref(92)
const localChatBlur = ref(12)
const localChatContrast = ref(100)
const showChatSkinStudio = ref(false)
const chatSkinTags = ref<string[]>(['glass'])
const chatSkinBaseMode = ref<PromptBaseMode>('custom')
const chatSkinPromptNote = ref('')
const chatSkinCSSDraft = ref('')
const busyChatSkin = ref(false)
const copiedChatPrompt = ref(false)
let copiedChatPromptTimer: number | undefined

const CHAT_ALERT_DIRECTIONS: { key: ChatAlertDirection; label: string; sub: string }[] = [
  { key: 'auto', label: '自动 (D→A)', sub: '左侧有空向外弹，贴边切向右' },
  { key: 'right', label: '固定向右 (A)', sub: '贴侧栏半透覆盖左上角' },
  { key: 'left', label: '固定向左 (D)', sub: '始终向主窗左侧桌面弹出' },
]

const CHAT_ALERT_STYLES: { key: ChatAlertStyle; label: string; sub: string }[] = [
  { key: 'native', label: '原生侧条', sub: '跟随主题 + 3px 红条' },
  { key: 'graphite', label: '智能石墨', sub: '浅壳暗泡 · 暗壳亮泡' },
  { key: 'slim', label: '单行极简', sub: '34px 轻薄条，悬停展开' },
  { key: 'fluent', label: '首字微卡', sub: '首字徽章 + 顶部倒计时' },
]

const CHAT_WIDTH_PRESETS = [
  { px: 200, label: '紧凑 200px' },
  { px: 236, label: '标准 236px' },
  { px: 290, label: '宽敞 290px' },
]

const CHAT_DURATION_OPTIONS = [
  { sec: 4, label: '4 秒' },
  { sec: 7, label: '7 秒' },
  { sec: 12, label: '12 秒' },
  { sec: 0, label: '常驻' },
]

function syncChatAlertLocalRefs(p?: Preferences | null) {
  if (!p) return
  if (typeof p.chat_alert_width === 'number' && p.chat_alert_width > 0) {
    localChatWidth.value = p.chat_alert_width
  }
  if (typeof p.chat_alert_opacity === 'number' && p.chat_alert_opacity > 0) {
    localChatOpacity.value = p.chat_alert_opacity
  }
  if (typeof p.chat_alert_blur === 'number') {
    localChatBlur.value = p.chat_alert_blur
  }
  if (typeof p.chat_alert_contrast === 'number' && p.chat_alert_contrast > 0) {
    localChatContrast.value = p.chat_alert_contrast
  }
  if (typeof p.chat_alert_custom_css === 'string' && !busyChatSkin.value) {
    chatSkinCSSDraft.value = p.chat_alert_custom_css
  }
}

watch(
  () => prefs.value,
  (p) => {
    syncChatAlertLocalRefs(p)
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  window.clearTimeout(copiedChatPromptTimer)
})

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onSwitchToSidebarLayout() {
  await patchPref({ home_layout: 'sidebar' }, '已切换为「列表 · 单窗口」模式')
}

async function onTestTurnSound() {
  try {
    const res = await api.testTurnSound()
    const vol = typeof res.volume === 'number' ? res.volume : 50
    const volLabel = res.volume_source === 'game' ? `游戏内音效音量 ${vol}%` : `默认音量 ${vol}%`
    if (vol <= 0) {
      emit('notify', '当前游戏内音效音量为 0%，请在游戏设置中调高音效音量', true)
    } else if (res.source === 'fallback') {
      emit('notify', `原版音效缓存中，已按${volLabel}播放内置提示音`)
    } else {
      emit('notify', `已按${volLabel}试听原版提示音`)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

function toggleChatSkinTag(id: string) {
  const idx = chatSkinTags.value.indexOf(id)
  if (idx >= 0) chatSkinTags.value.splice(idx, 1)
  else chatSkinTags.value.push(id)
}

async function onTestChatBubble() {
  try {
    await api.testChatAlert('')
    emit('notify', '已弹出测试气泡，可直接点击或悬停体验')
  } catch (e: unknown) {
    emit('notify', e instanceof Error ? e.message : '测试气泡弹出失败', true)
  }
}

async function onCopyChatBubblePrompt() {
  const promptText = buildAIChatBubblePrompt({
    stylePresets: chatSkinTags.value,
    customStyles: [],
    baseMode: chatSkinBaseMode.value,
    opacity: localChatOpacity.value,
    blur: localChatBlur.value,
    widthDIP: localChatWidth.value,
    customRequest: chatSkinPromptNote.value,
  })
  try {
    await navigator.clipboard.writeText(promptText)
    copiedChatPrompt.value = true
    window.clearTimeout(copiedChatPromptTimer)
    copiedChatPromptTimer = window.setTimeout(() => {
      copiedChatPrompt.value = false
    }, 2200)
    emit('notify', '已复制 AI 气泡皮肤指令，粘贴给 DeepSeek / 豆包 / ChatGPT 即可生成')
  } catch {
    emit('notify', '复制失败，请检查剪贴板权限', true)
  }
}

async function onApplyChatBubbleCSS() {
  busyChatSkin.value = true
  try {
    await api.setChatAlertCustomCSS(chatSkinCSSDraft.value)
    emit('notify', chatSkinCSSDraft.value.trim() ? '已应用自定义气泡皮肤' : '已恢复默认气泡样式')
  } catch (e: unknown) {
    emit('notify', e instanceof Error ? e.message : 'CSS 校验未通过', true)
  } finally {
    busyChatSkin.value = false
  }
}

async function onResetChatBubbleCSS() {
  chatSkinCSSDraft.value = ''
  await onApplyChatBubbleCSS()
}

function expandChatDetails() {
  chatDetailsOpen.value = true
}

defineExpose({ expandChatDetails })
</script>

<template>
  <div class="max-w-[520px] space-y-5">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">多开与提醒</h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        管理多开账号的声音跟随策略、后台战斗出手提醒与私聊消息气泡提示
      </p>
    </div>

    <!-- 1. Global Mute & Audio Follow -->
    <section id="sec-audio-control" class="space-y-3 pb-4 border-b border-[var(--ddt-border)]">
      <div class="font-medium text-[var(--ddt-text-primary)]">声音控制</div>

      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
            <span>全局静音</span>
            <span
              v-if="prefs?.global_mute"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] border border-[var(--ddt-danger-border)]"
            >
              已生效
            </span>
          </div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            最高优先级：静音全部前台与后台游戏画面并暂停出手提示音，解除后自动恢复原声音状态
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.global_mute ?? false"
          @change="patchPref({ global_mute: ($event.target as HTMLInputElement).checked })"
        />
      </label>

      <label class="flex items-center justify-between cursor-pointer" :class="prefs?.global_mute ? 'opacity-65' : ''">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
            <span>声音自动跟随当前账号</span>
            <span
              v-if="prefs?.global_mute"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] border border-[var(--ddt-border)]"
            >
              被全局静音覆盖
            </span>
          </div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">开启后仅前台活跃账号发声，后台多开账号自动静音</div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.audio_follow ?? true"
          @change="patchPref({ audio_follow: ($event.target as HTMLInputElement).checked })"
        />
      </label>
    </section>

    <!-- 2. Multi-Account Battle Turn Alert -->
    <section id="sec-turn-alert" class="space-y-3 pb-4 border-b border-[var(--ddt-border)]">
      <div class="font-medium text-[var(--ddt-text-primary)]">多开战斗出手提醒</div>

      <label class="flex items-center justify-between cursor-pointer">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">后台账号轮到出手时高亮脉冲与倒计时</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            侧栏（展开或收起状态）均会同步橙色提示并实时倒数，开炮或跳过后立即消退
          </div>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
          :checked="prefs?.turn_alert_enabled ?? true"
          @change="patchPref({ turn_alert_enabled: ($event.target as HTMLInputElement).checked })"
        />
      </label>

      <div class="flex items-center justify-between gap-3">
        <label
          class="flex-1 flex items-center justify-between cursor-pointer"
          :class="(prefs?.turn_alert_enabled ?? true) ? '' : 'opacity-50 pointer-events-none'"
        >
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5">
              <span>后台轮到出手时播放游戏原版提示音</span>
              <span
                v-if="prefs?.global_mute"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] border border-[var(--ddt-danger-border)]"
              >
                全局静音已暂停
              </span>
              <span
                v-else-if="!(prefs?.audio_follow ?? true)"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border border-[var(--ddt-warn-border)]"
              >
                需开启声音跟随
              </span>
            </div>
            <div
              class="text-[11px]"
              :class="
                prefs?.global_mute
                  ? 'text-[var(--ddt-danger-text)]'
                  : !(prefs?.audio_follow ?? true)
                    ? 'text-[var(--ddt-warn-text)]'
                    : 'text-[var(--ddt-text-muted)]'
              "
            >
              {{
                prefs?.global_mute
                  ? '当前全局静音已开启，游戏声音与出手提示音均已暂停'
                  : !(prefs?.audio_follow ?? true)
                    ? '当前为独立静音模式，后台账号由游戏自身发声；仅在开启「声音跟随」静音后台时生效，避免声音重复'
                    : '仅在「声音跟随」静音后台游戏时触发，自动复用经典服原版出手音效并同步游戏内音效音量'
              }}
            </div>
          </div>
          <input
            type="checkbox"
            class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
            :checked="prefs?.turn_alert_sound ?? true"
            @change="patchPref({ turn_alert_sound: ($event.target as HTMLInputElement).checked })"
          />
        </label>
        <button
          type="button"
          class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] text-[11px] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
          title="试听经典服原版轮到出手提示音"
          @click="onTestTurnSound"
        >
          试听
        </button>
      </div>
    </section>

    <!-- 3. Multi-Account Chat Red-Dot & Floating Bubble Alert (Never disappears in Launchpad mode!) -->
    <section id="sec-chat-alert" class="space-y-3">
      <div class="flex items-center justify-between gap-2 flex-wrap">
        <div class="font-medium text-[var(--ddt-text-primary)] flex items-center gap-1.5 flex-wrap">
          <span>{{ isMacOS ? '多开聊天与私聊气泡提示' : '后台账号聊天提醒' }}</span>
          <span
            v-if="isWindowsLaunchpad"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-secondary)] border border-[var(--ddt-border)]"
          >
            仅列表单窗口模式生效
          </span>
          <span
            v-if="prefs?.chat_alert_custom_css"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)] border border-[var(--ddt-accent-border)]"
          >
            已启用自定义皮肤
          </span>
        </div>
        <button
          v-if="!isMacOS && !isWindowsLaunchpad && (prefs?.chat_alert_enabled ?? true)"
          type="button"
          class="h-[24px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card)] text-[11px] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
          title="在侧栏旁弹出一条模拟私聊气泡，便于实时调参预览"
          @click="onTestChatBubble"
        >
          测试气泡
        </button>
      </div>

      <!-- Friendly notice when user is in Windows Grid / Launchpad detached-windows mode -->
      <div
        v-if="isWindowsLaunchpad"
        class="p-2.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-info-border)] bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] flex items-center justify-between gap-3 text-[11px]"
      >
        <span class="leading-relaxed">
          当前处于「网格 · 独立窗口」模式（各账号以独立窗口运行，不弹出侧栏气泡）。切回列表单窗口模式后以下提醒设置自动生效。
        </span>
        <button
          type="button"
          class="h-[24px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium shrink-0 cursor-pointer transition"
          @click="onSwitchToSidebarLayout"
        >
          切回列表模式
        </button>
      </div>

      <div :class="isWindowsLaunchpad ? 'opacity-60' : ''" class="space-y-3">
        <label class="flex items-center justify-between cursor-pointer">
          <div>
            <div class="font-medium text-[var(--ddt-text-primary)]">后台账号收到私聊 / 好友消息时显示红点与弹出气泡</div>
            <div class="text-[11px] text-[var(--ddt-text-muted)]">
              {{
                isMacOS
                  ? '气泡锚定在已登录账号行或折叠矩形框旁，收起后保留红点且悬停可回看（默认开启，可随时关闭）'
                  : '仅提醒主窗口中未展示的账号。悬停红点可回看消息，独立窗口不提醒。'
              }}
            </div>
          </div>
          <input
            type="checkbox"
            class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
            :checked="prefs?.chat_alert_enabled ?? true"
            @change="patchPref({ chat_alert_enabled: ($event.target as HTMLInputElement).checked })"
          />
        </label>

        <button
          v-if="!isMacOS && (prefs?.chat_alert_enabled ?? true)"
          type="button"
          class="flex items-center gap-1.5 text-[11.5px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
          :aria-expanded="chatDetailsOpen"
          @click="chatDetailsOpen = !chatDetailsOpen"
        >
          <Icon :name="chatDetailsOpen ? 'chev-down' : 'chev-right'" :size="12" />
          气泡外观与行为设置
        </button>

        <div v-if="!isMacOS && chatDetailsOpen && (prefs?.chat_alert_enabled ?? true)" class="space-y-3">
          <!-- Direction (A+D adaptive) -->
          <div class="space-y-1.5">
            <div class="text-[11px] text-[var(--ddt-text-secondary)] font-medium">气泡弹出方向</div>
            <div class="grid grid-cols-3 gap-1.5">
              <button
                v-for="d in CHAT_ALERT_DIRECTIONS"
                :key="d.key"
                type="button"
                class="px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-left cursor-pointer transition"
                :class="
                  (prefs?.chat_alert_direction || 'auto') === d.key
                    ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                    : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)]'
                "
                @click="patchPref({ chat_alert_direction: d.key })"
              >
                <div class="text-[11.5px] font-medium leading-tight">{{ d.label }}</div>
                <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5 leading-tight">{{ d.sub }}</div>
              </button>
            </div>
          </div>

          <!-- Built-in Native Styles -->
          <div class="space-y-1.5">
            <div class="text-[11px] text-[var(--ddt-text-secondary)] font-medium">默认气泡风格</div>
            <div class="grid grid-cols-2 sm:grid-cols-4 gap-1.5">
              <button
                v-for="st in CHAT_ALERT_STYLES"
                :key="st.key"
                type="button"
                class="px-2 py-1.5 rounded-[var(--ddt-radius-sm)] border text-left cursor-pointer transition"
                :class="
                  (prefs?.chat_alert_style || 'native') === st.key
                    ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                    : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card-hover)]'
                "
                @click="patchPref({ chat_alert_style: st.key })"
              >
                <div class="text-[11.5px] font-medium leading-tight">{{ st.label }}</div>
                <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5 leading-tight">{{ st.sub }}</div>
              </button>
            </div>
          </div>

          <!-- Bubble Width Size -->
          <div class="space-y-1.5">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[11px] text-[var(--ddt-text-secondary)] font-medium">气泡宽度尺寸</span>
              <div class="flex items-center gap-1">
                <button
                  v-for="wp in CHAT_WIDTH_PRESETS"
                  :key="wp.px"
                  type="button"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[10px] cursor-pointer transition"
                  :class="
                    localChatWidth === wp.px
                      ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                      : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
                  "
                  @click="localChatWidth = wp.px; patchPref({ chat_alert_width: wp.px })"
                >
                  {{ wp.label }}
                </button>
                <span class="text-[11px] font-mono text-[var(--ddt-text-primary)] ml-1 w-[40px] text-right">{{ localChatWidth }}px</span>
              </div>
            </div>
            <input
              type="range"
              min="180"
              max="360"
              step="4"
              class="w-full accent-[var(--ddt-accent)] cursor-pointer"
              :value="localChatWidth"
              @input="localChatWidth = Number(($event.target as HTMLInputElement).value)"
              @change="patchPref({ chat_alert_width: localChatWidth })"
            />
          </div>

          <!-- Opacity / Blur / Contrast Sliders -->
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-2.5 p-2.5 rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]">
            <div class="space-y-1">
              <div class="flex justify-between text-[11px]">
                <span class="text-[var(--ddt-text-secondary)]">不透明度</span>
                <span class="font-mono text-[var(--ddt-text-primary)]">{{ localChatOpacity }}%</span>
              </div>
              <input
                type="range"
                min="45"
                max="100"
                step="1"
                class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                :value="localChatOpacity"
                @input="localChatOpacity = Number(($event.target as HTMLInputElement).value)"
                @change="patchPref({ chat_alert_opacity: localChatOpacity })"
              />
            </div>

            <div class="space-y-1">
              <div class="flex justify-between text-[11px]">
                <span class="text-[var(--ddt-text-secondary)]">毛玻璃</span>
                <span class="font-mono text-[var(--ddt-text-primary)]">{{ localChatBlur }}px</span>
              </div>
              <input
                type="range"
                min="0"
                max="18"
                step="1"
                class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                :value="localChatBlur"
                @input="localChatBlur = Number(($event.target as HTMLInputElement).value)"
                @change="patchPref({ chat_alert_blur: localChatBlur })"
              />
            </div>

            <div class="space-y-1">
              <div class="flex justify-between text-[11px]">
                <span class="text-[var(--ddt-text-secondary)]">对比度</span>
                <span class="font-mono text-[var(--ddt-text-primary)]">{{ localChatContrast }}%</span>
              </div>
              <input
                type="range"
                min="90"
                max="130"
                step="2"
                class="w-full accent-[var(--ddt-accent)] cursor-pointer"
                :value="localChatContrast"
                @input="localChatContrast = Number(($event.target as HTMLInputElement).value)"
                @change="patchPref({ chat_alert_contrast: localChatContrast })"
              />
            </div>
          </div>

          <!-- Duration & Click Behavior -->
          <div class="flex flex-wrap items-center justify-between gap-2.5">
            <div class="flex items-center gap-1.5">
              <span class="text-[11px] text-[var(--ddt-text-secondary)]">自动收为红点</span>
              <div class="flex items-center gap-1">
                <button
                  v-for="opt in CHAT_DURATION_OPTIONS"
                  :key="opt.sec"
                  type="button"
                  class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                  :class="
                    (prefs?.chat_alert_duration_sec ?? 7) === opt.sec
                      ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="patchPref({ chat_alert_duration_sec: opt.sec })"
                >
                  {{ opt.label }}
                </button>
              </div>
            </div>

            <div class="flex items-center gap-1.5">
              <span class="text-[11px] text-[var(--ddt-text-secondary)]">点击气泡</span>
              <div class="flex items-center gap-1">
                <button
                  type="button"
                  class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                  :class="
                    (prefs?.chat_alert_click_mode || 'switch') === 'switch'
                      ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="patchPref({ chat_alert_click_mode: 'switch' as ChatAlertClickMode })"
                >
                  秒切该号
                </button>
                <button
                  type="button"
                  class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                  :class="
                    (prefs?.chat_alert_click_mode || 'switch') === 'passthrough'
                      ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                      : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                  "
                  @click="patchPref({ chat_alert_click_mode: 'passthrough' as ChatAlertClickMode })"
                >
                  穿透防误触
                </button>
              </div>
            </div>
          </div>

          <!-- Extra Monitored Channels -->
          <div class="flex flex-wrap items-center gap-4 text-[11px] text-[var(--ddt-text-secondary)]">
            <span class="text-[var(--ddt-text-muted)]">附加监听频道（私聊与好友默认开启）：</span>
            <label class="flex items-center gap-1.5 cursor-pointer">
              <input
                type="checkbox"
                class="accent-[var(--ddt-accent)] cursor-pointer"
                :checked="Boolean(prefs?.chat_alert_include_room)"
                @change="patchPref({ chat_alert_include_room: ($event.target as HTMLInputElement).checked })"
              />
              <span>房间 / 队伍</span>
            </label>
            <label class="flex items-center gap-1.5 cursor-pointer">
              <input
                type="checkbox"
                class="accent-[var(--ddt-accent)] cursor-pointer"
                :checked="Boolean(prefs?.chat_alert_include_guild)"
                @change="patchPref({ chat_alert_include_guild: ($event.target as HTMLInputElement).checked })"
              />
              <span>公会频道</span>
            </label>
          </div>

          <!-- AI Custom Bubble Skin Studio -->
          <div class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] overflow-hidden">
            <button
              type="button"
              class="w-full px-3 py-2 flex items-center justify-between text-left hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer transition"
              @click="showChatSkinStudio = !showChatSkinStudio"
            >
              <div class="flex items-center gap-1.5">
                <Icon :name="showChatSkinStudio ? 'chev-down' : 'chev-right'" :size="12" />
                <span class="font-medium text-[var(--ddt-text-primary)]">自定义气泡皮肤（AI 生成器）</span>
              </div>
              <span class="text-[10.5px] text-[var(--ddt-text-muted)]">
                {{ prefs?.chat_alert_custom_css ? '已自定义 CSS' : '复用换肤 CSS 引擎' }}
              </span>
            </button>

            <div v-if="showChatSkinStudio" class="px-3 pb-3 pt-1.5 border-t border-[var(--ddt-border)] space-y-2.5">
              <div class="space-y-1.5">
                <div class="text-[11px] text-[var(--ddt-text-muted)]">选择想要的气泡风格标签，一键复制指令发给 AI 生成 CSS：</div>
                <div class="flex flex-wrap gap-1.5">
                  <button
                    v-for="tag in STYLE_TAG_OPTIONS"
                    :key="tag.id"
                    type="button"
                    class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
                    :class="
                      chatSkinTags.includes(tag.id)
                        ? 'bg-[var(--ddt-bg-active)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                        : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
                    "
                    @click="toggleChatSkinTag(tag.id)"
                  >
                    {{ tag.label }}
                  </button>
                </div>
                <div class="flex items-center gap-1.5">
                  <input
                    v-model="chatSkinPromptNote"
                    type="text"
                    placeholder="可选补充要求，如：黑金细边、角落微星装饰、字体稍紧凑"
                    class="flex-1 h-[26px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] text-[11px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                  />
                  <button
                    type="button"
                    class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium shrink-0 cursor-pointer transition"
                    @click="onCopyChatBubblePrompt"
                  >
                    {{ copiedChatPrompt ? '已复制指令' : '复制 AI 指令' }}
                  </button>
                </div>
              </div>

              <div class="space-y-1.5">
                <textarea
                  v-model="chatSkinCSSDraft"
                  rows="5"
                  spellcheck="false"
                  placeholder="将 AI 返回的 ```css ... ``` 代码直接粘贴到这里（会自动提取并安全校验）"
                  class="w-full p-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] font-mono text-[11px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                />
                <div class="flex items-center justify-between gap-2">
                  <button
                    type="button"
                    class="text-[11px] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] underline cursor-pointer"
                    :disabled="busyChatSkin"
                    @click="onResetChatBubbleCSS"
                  >
                    恢复默认样式
                  </button>
                  <button
                    type="button"
                    class="h-[26px] px-3 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium cursor-pointer transition disabled:opacity-50"
                    :disabled="busyChatSkin"
                    @click="onApplyChatBubbleCSS"
                  >
                    应用气泡皮肤
                  </button>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- 4. Edition Account Protection Extension (Pro Online Guard) -->
    <component
      :is="edition.GeneralSettingsExtra"
      v-if="edition.GeneralSettingsExtra"
      :state="state"
      @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
    />
  </div>
</template>
