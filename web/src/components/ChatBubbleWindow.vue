<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api } from '../api'
import type { ChatBubbleItem, ChatBubbleSnapshot, ChatMessage } from '../types'

declare global {
  interface Window {
    __ddtSetChatBubbles?: (snap: ChatBubbleSnapshot) => void
  }
}

const params = new URLSearchParams(window.location.search)
const initialSide = (params.get('side') === 'left' ? 'left' : 'right') as 'left' | 'right'

const snap = ref<ChatBubbleSnapshot>({
  rev: 0,
  enabled: true,
  direction: initialSide,
  collapsed: false,
  style: 'native',
  width_dip: 236,
  opacity: 92,
  blur: 12,
  contrast: 100,
  duration_sec: 7,
  click_mode: 'switch',
  theme_mode: 'light',
  custom_css: '',
  items: [],
})

const localHoverId = ref('')
let customStyleEl: HTMLStyleElement | null = null
let globalThemeStyleEl: HTMLStyleElement | null = null
let hoverLeaveTimer: number | undefined

const isDark = computed(() => snap.value.theme_mode === 'dark')
const side = computed(() => (snap.value.direction === 'left' ? 'left' : 'right'))
const isPassthrough = computed(() => snap.value.click_mode === 'passthrough')

function channelLabel(ch: string): string {
  switch ((ch || '').toLowerCase()) {
    case 'friend':
      return '好友'
    case 'room':
      return '房间'
    case 'guild':
      return '公会'
    default:
      return '私聊'
  }
}

function formatTime(ms: number): string {
  if (!ms) return ''
  const d = new Date(ms)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  return `${hh}:${mm}`
}

interface ResolvedPalette {
  bg: string
  caretFill: string
  border: string
  text: string
  sender: string
  muted: string
  accent: string
  tagBg: string
  tagText: string
  tagBorder: string
  shadow: string
  radius: string
}

const palette = computed<ResolvedPalette>(() => {
  const dark = isDark.value
  const st = snap.value.style || 'native'

  if (st === 'graphite') {
    if (!dark) {
      return {
        bg: 'rgba(30, 32, 36, 0.94)',
        caretFill: 'rgba(30, 32, 36, 0.94)',
        border: 'rgba(255, 255, 255, 0.14)',
        text: '#f3f4f6',
        sender: '#ffffff',
        muted: '#9ca3af',
        accent: '#ef4444',
        tagBg: 'rgba(239, 68, 68, 0.22)',
        tagText: '#fca5a5',
        tagBorder: 'rgba(248, 113, 113, 0.36)',
        shadow: '0 8px 22px rgba(0, 0, 0, 0.36), 0 1px 2px rgba(0, 0, 0, 0.24)',
        radius: '4px',
      }
    }
    return {
      bg: 'rgba(248, 250, 252, 0.95)',
      caretFill: 'rgba(248, 250, 252, 0.95)',
      border: 'rgba(148, 163, 184, 0.45)',
      text: '#1f2328',
      sender: '#0f172a',
      muted: '#64748b',
      accent: '#dc2626',
      tagBg: '#fef2f2',
      tagText: '#b91c1c',
      tagBorder: '#fecaca',
      shadow: '0 8px 24px rgba(0, 0, 0, 0.42), 0 1px 2px rgba(0, 0, 0, 0.2)',
      radius: '4px',
    }
  }

  if (!dark) {
    return {
      bg: 'rgba(255, 255, 255, 0.94)',
      caretFill: 'rgba(255, 255, 255, 0.94)',
      border: '#c8c8c8',
      text: '#24292f',
      sender: '#111827',
      muted: '#777777',
      accent: '#dc2626',
      tagBg: '#fef2f2',
      tagText: '#b91c1c',
      tagBorder: '#fca5a5',
      shadow: '0 8px 20px rgba(0, 0, 0, 0.16), 0 1px 3px rgba(0, 0, 0, 0.08)',
      radius: st === 'fluent' ? '5px' : '3px',
    }
  }
  return {
    bg: 'rgba(27, 34, 48, 0.94)',
    caretFill: 'rgba(27, 34, 48, 0.94)',
    border: '#344158',
    text: '#e6edf3',
    sender: '#ffffff',
    muted: '#8b98ac',
    accent: '#f43f5e',
    tagBg: 'rgba(239, 68, 68, 0.16)',
    tagText: '#fca5a5',
    tagBorder: 'rgba(248, 113, 113, 0.36)',
    shadow: '0 10px 26px rgba(0, 0, 0, 0.52), 0 1px 3px rgba(0, 0, 0, 0.3)',
    radius: st === 'fluent' ? '5px' : '3px',
  }
})

const bubbleVarsStyle = computed<Record<string, string>>(() => {
  const p = palette.value
  const op = Math.max(45, Math.min(100, snap.value.opacity || 92)) / 100
  const ct = Math.max(90, Math.min(130, snap.value.contrast || 100)) / 100
  const bl = Math.max(0, Math.min(18, snap.value.blur ?? 12))
  return {
    '--ddt-bubble-bg': p.bg,
    '--ddt-bubble-border': p.border,
    '--ddt-bubble-text': p.text,
    '--ddt-bubble-sender': p.sender,
    '--ddt-bubble-muted': p.muted,
    '--ddt-bubble-accent': p.accent,
    '--ddt-bubble-tag-bg': p.tagBg,
    '--ddt-bubble-tag-text': p.tagText,
    '--ddt-bubble-tag-border': p.tagBorder,
    '--ddt-bubble-shadow': p.shadow,
    '--ddt-bubble-radius': p.radius,
    '--ddt-bubble-opacity': op.toFixed(2),
    '--ddt-bubble-blur': `${bl}px`,
    '--ddt-bubble-contrast': ct.toFixed(2),
  }
})

function syncThemeModeAttr() {
  document.documentElement.dataset.ddtMode = isDark.value ? 'dark' : 'light'
}

function syncCustomCSS(css: string) {
  if (!customStyleEl) {
    customStyleEl = document.createElement('style')
    customStyleEl.id = 'ddt-chat-bubble-custom-css'
    document.head.appendChild(customStyleEl)
  }
  const trimmed = (css || '').trim()
  customStyleEl.textContent = trimmed ? `@layer user-theme {\n${trimmed}\n}` : ''
}

async function refreshGlobalThemeCSS() {
  try {
    const res = await fetch('/api/theme/css', { cache: 'no-store' })
    if (!res.ok) return
    const css = await res.text()
    if (!globalThemeStyleEl) {
      globalThemeStyleEl = document.createElement('style')
      globalThemeStyleEl.id = 'ddt-chat-bubble-global-theme-css'
      document.head.insertBefore(globalThemeStyleEl, customStyleEl)
    }
    globalThemeStyleEl.textContent = css
  } catch {
    // Ignore transient network errors on cold boot
  }
}

watch(isDark, () => {
  syncThemeModeAttr()
  void refreshGlobalThemeCSS()
})

watch(
  () => snap.value.custom_css,
  (css) => {
    syncCustomCSS(css || '')
  },
  { immediate: true }
)

function latestMessage(item: ChatBubbleItem): ChatMessage | null {
  return item.messages && item.messages.length > 0 ? item.messages[0] : null
}

function isExpandedSlim(item: ChatBubbleItem): boolean {
  return Boolean(item.is_hover_peek || localHoverId.value === item.session_id)
}

function remainingTTLMs(item: ChatBubbleItem): number {
  if (!item.expires_at_ms || item.is_hover_peek || localHoverId.value === item.session_id) {
    return 0
  }
  return Math.max(0, item.expires_at_ms - Date.now())
}

function onBubbleEnter(item: ChatBubbleItem) {
  if (isPassthrough.value) return
  if (hoverLeaveTimer) {
    window.clearTimeout(hoverLeaveTimer)
    hoverLeaveTimer = undefined
  }
  localHoverId.value = item.session_id
  void api.setChatHover(item.session_id, true)
}

function onBubbleLeave(item: ChatBubbleItem) {
  if (isPassthrough.value) return
  if (localHoverId.value === item.session_id) {
    hoverLeaveTimer = window.setTimeout(() => {
      localHoverId.value = ''
      void api.setChatHover('', true)
    }, 140)
  }
}

async function onBubbleClick(item: ChatBubbleItem) {
  if (isPassthrough.value) return
  if (item.session_id === '__chat_preview__') {
    await api.dismissChatBubble(item.session_id)
    return
  }
  try {
    await api.activateSession(item.session_id)
  } catch {
    await api.dismissChatBubble(item.session_id)
  }
}

async function onDismiss(item: ChatBubbleItem, ev: MouseEvent) {
  ev.stopPropagation()
  localHoverId.value = ''
  await api.dismissChatBubble(item.session_id)
}

onMounted(async () => {
  document.documentElement.classList.add('ddt-chat-bubble-root')
  syncThemeModeAttr()

  window.__ddtSetChatBubbles = (nextSnap: ChatBubbleSnapshot) => {
    if (!nextSnap) return
    snap.value = nextSnap
    syncThemeModeAttr()
    syncCustomCSS(nextSnap.custom_css || '')
  }

  await refreshGlobalThemeCSS()
  try {
    const initial = await api.getChatAlertState(initialSide)
    if (initial) {
      snap.value = initial
      syncThemeModeAttr()
      syncCustomCSS(initial.custom_css || '')
    }
  } catch {
    // Ignore cold-load errors; native host pushes snapshot via Eval
  }
})

onBeforeUnmount(() => {
  document.documentElement.classList.remove('ddt-chat-bubble-root')
  delete window.__ddtSetChatBubbles
  if (hoverLeaveTimer) window.clearTimeout(hoverLeaveTimer)
  if (customStyleEl) customStyleEl.remove()
  if (globalThemeStyleEl) globalThemeStyleEl.remove()
})
</script>

<template>
  <div
    class="w-full h-full bg-transparent select-none overflow-hidden"
    :style="{ padding: '10px 14px' }"
  >
    <div class="flex flex-col gap-2 w-full">
      <template v-for="item in snap.items" :key="`${item.session_id}:${item.opened_at_ms}`">
        <div
          v-if="latestMessage(item)"
          data-ddt-part="chat-bubble"
          :data-ddt-side="side"
          :data-ddt-bubble-style="snap.style"
          :data-ddt-mode="snap.theme_mode"
          class="ddt-chat-bubble-item relative w-full"
          :class="[
            isPassthrough ? 'pointer-events-none' : 'pointer-events-auto cursor-pointer',
            side === 'left' ? 'ddt-bubble-enter-left' : 'ddt-bubble-enter-right',
          ]"
          :style="bubbleVarsStyle"
          @mouseenter="onBubbleEnter(item)"
          @mouseleave="onBubbleLeave(item)"
          @click="onBubbleClick(item)"
        >
          <!-- Crisp integrated SVG caret -->
          <svg
            v-if="side === 'right'"
            width="7"
            height="12"
            viewBox="0 0 7 12"
            class="absolute -left-[6px] pointer-events-none"
            :style="{ top: snap.style === 'slim' && !isExpandedSlim(item) ? '11px' : '13px' }"
          >
            <path
              d="M7 0.5 L1 6 L7 11.5"
              :fill="snap.style === 'native' ? palette.accent : palette.caretFill"
              :stroke="snap.style === 'native' ? palette.accent : palette.border"
              stroke-width="1.2"
              stroke-linejoin="round"
            />
            <line
              x1="6.5"
              y1="0.8"
              x2="6.5"
              y2="11.2"
              :stroke="snap.style === 'native' ? palette.accent : palette.caretFill"
              stroke-width="1.8"
            />
          </svg>
          <svg
            v-else
            width="7"
            height="12"
            viewBox="0 0 7 12"
            class="absolute -right-[6px] pointer-events-none"
            :style="{ top: snap.style === 'slim' && !isExpandedSlim(item) ? '11px' : '13px' }"
          >
            <path
              d="M0 0.5 L6 6 L0 11.5"
              :fill="snap.style === 'native' ? palette.accent : palette.caretFill"
              :stroke="snap.style === 'native' ? palette.accent : palette.border"
              stroke-width="1.2"
              stroke-linejoin="round"
            />
            <line
              x1="0.5"
              y1="0.8"
              x2="0.5"
              y2="11.2"
              :stroke="snap.style === 'native' ? palette.accent : palette.caretFill"
              stroke-width="1.8"
            />
          </svg>

          <!-- Style 3: Slim single-line pill (expands smoothly on hover) -->
          <div
            v-if="snap.style === 'slim'"
            data-ddt-part="chat-bubble-box"
            class="ddt-chat-bubble-box overflow-hidden"
          >
            <div class="px-2.5 flex items-center gap-1.5" :class="isExpandedSlim(item) ? 'py-2' : 'h-[34px]'">
              <span
                class="w-2 h-2 rounded-full shrink-0"
                :style="{ background: 'var(--ddt-bubble-accent)' }"
              />
              <div class="min-w-0 flex-1">
                <template v-if="isExpandedSlim(item)">
                  <div class="flex items-center justify-between gap-1.5 mb-0.5">
                    <div class="flex items-center gap-1.5 min-w-0">
                      <span data-ddt-part="chat-bubble-sender" class="text-[12px] font-semibold truncate">
                        {{ latestMessage(item)!.sender }}
                      </span>
                      <span data-ddt-part="chat-bubble-tag" class="px-1 rounded-[2px] text-[10px] leading-[15px] shrink-0">
                        {{ channelLabel(latestMessage(item)!.channel) }}
                      </span>
                      <span
                        v-if="item.unread_count > 1"
                        class="px-1 py-[1px] rounded-[2px] text-[10px] font-semibold leading-none text-white shrink-0"
                        :style="{ background: 'var(--ddt-bubble-accent)' }"
                      >
                        {{ item.unread_count }}
                      </span>
                    </div>
                    <span data-ddt-part="chat-bubble-time" class="text-[10px] font-mono shrink-0">
                      {{ formatTime(latestMessage(item)!.timestamp_ms) }}
                    </span>
                  </div>
                  <div data-ddt-part="chat-bubble-body" class="text-[12px] leading-[1.4] break-words line-clamp-2">
                    {{ latestMessage(item)!.content }}
                  </div>
                  <div
                    v-if="item.messages.length > 1"
                    class="mt-1.5 pt-1 space-y-0.5 text-[11px]"
                    :style="{ borderTop: '1px solid var(--ddt-bubble-border)', color: 'var(--ddt-bubble-muted)' }"
                  >
                    <div v-for="hist in item.messages.slice(1, 3)" :key="hist.id" class="truncate">
                      <span class="font-medium" :style="{ color: 'var(--ddt-bubble-text)' }">{{ hist.sender }}:</span>
                      {{ hist.content }}
                    </div>
                  </div>
                </template>
                <div v-else class="flex items-center gap-1 text-[12px] leading-none min-w-0">
                  <span data-ddt-part="chat-bubble-sender" class="font-semibold shrink-0">
                    {{ latestMessage(item)!.sender }}:
                  </span>
                  <span data-ddt-part="chat-bubble-body" class="truncate opacity-95">
                    {{ latestMessage(item)!.content }}
                  </span>
                </div>
              </div>
              <span
                v-if="!isExpandedSlim(item) && item.unread_count > 1"
                class="px-1 py-[1px] rounded-[2px] text-[10px] font-semibold leading-none text-white shrink-0"
                :style="{ background: 'var(--ddt-bubble-accent)' }"
              >
                {{ item.unread_count }}
              </span>
              <button
                v-if="!isPassthrough && !item.is_hover_peek"
                type="button"
                title="收起气泡（保留红点）"
                class="ddt-chat-close w-4 h-4 rounded-[2px] flex items-center justify-center text-[12px] leading-none hover:bg-black/15 cursor-pointer shrink-0"
                @click="onDismiss(item, $event)"
              >
                ×
              </button>
            </div>
            <div
              v-if="remainingTTLMs(item) > 0"
              class="h-[2px] w-full overflow-hidden"
              style="background: rgba(128, 128, 128, 0.14)"
            >
              <div
                data-ddt-part="chat-bubble-ttl"
                class="h-full ddt-ttl-bar"
                :style="{
                  background: 'var(--ddt-bubble-accent)',
                  animationDuration: `${remainingTTLMs(item)}ms`,
                }"
              />
            </div>
          </div>

          <!-- Style 4: Fluent micro-card with initial avatar & top TTL bar -->
          <div
            v-else-if="snap.style === 'fluent'"
            data-ddt-part="chat-bubble-box"
            class="ddt-chat-bubble-box overflow-hidden"
          >
            <div class="h-[2px] w-full overflow-hidden" style="background: rgba(128, 128, 128, 0.14)">
              <div
                data-ddt-part="chat-bubble-ttl"
                class="h-full"
                :class="remainingTTLMs(item) > 0 ? 'ddt-ttl-bar' : ''"
                :style="{
                  background: 'var(--ddt-bubble-accent)',
                  animationDuration: remainingTTLMs(item) > 0 ? `${remainingTTLMs(item)}ms` : undefined,
                }"
              />
            </div>
            <div class="px-2.5 py-2 flex items-start gap-2">
              <div
                data-ddt-part="chat-bubble-tag"
                class="w-6 h-6 rounded-[3px] shrink-0 flex items-center justify-center text-[11px] font-bold mt-0.5"
              >
                {{ latestMessage(item)!.sender.slice(0, 1) || '聊' }}
              </div>
              <div class="min-w-0 flex-1">
                <div class="flex items-center justify-between gap-1.5">
                  <div class="flex items-center gap-1.5 min-w-0">
                    <span data-ddt-part="chat-bubble-sender" class="text-[12px] font-semibold truncate">
                      {{ latestMessage(item)!.sender }}
                    </span>
                    <span class="text-[10px] shrink-0" :style="{ color: 'var(--ddt-bubble-muted)' }">
                      {{ channelLabel(latestMessage(item)!.channel) }}
                    </span>
                    <span
                      v-if="item.unread_count > 1"
                      class="px-1 py-[1px] rounded-[2px] text-[10px] font-semibold leading-none text-white shrink-0"
                      :style="{ background: 'var(--ddt-bubble-accent)' }"
                    >
                      {{ item.unread_count }}
                    </span>
                  </div>
                  <div class="flex items-center gap-1 shrink-0">
                    <span data-ddt-part="chat-bubble-time" class="text-[10px] font-mono">
                      {{ formatTime(latestMessage(item)!.timestamp_ms) }}
                    </span>
                    <button
                      v-if="!isPassthrough && !item.is_hover_peek"
                      type="button"
                      title="收起气泡（保留红点）"
                      class="ddt-chat-close w-4 h-4 rounded-[2px] flex items-center justify-center text-[12px] leading-none hover:bg-black/15 cursor-pointer"
                      @click="onDismiss(item, $event)"
                    >
                      ×
                    </button>
                  </div>
                </div>
                <div data-ddt-part="chat-bubble-body" class="text-[12px] leading-[1.4] mt-0.5 line-clamp-2 break-words">
                  {{ latestMessage(item)!.content }}
                </div>
                <div
                  v-if="snap.collapsed || item.is_test"
                  class="text-[10px] mt-1 truncate"
                  :style="{ color: 'var(--ddt-bubble-muted)' }"
                >
                  {{ item.is_test ? '预览 · ' : '' }}发给：{{ item.account_label }}
                </div>
                <div
                  v-if="item.is_hover_peek && item.messages.length > 1"
                  class="mt-1.5 pt-1 space-y-0.5 text-[11px]"
                  :style="{ borderTop: '1px solid var(--ddt-bubble-border)', color: 'var(--ddt-bubble-muted)' }"
                >
                  <div v-for="hist in item.messages.slice(1, 3)" :key="hist.id" class="truncate">
                    <span class="font-medium" :style="{ color: 'var(--ddt-bubble-text)' }">{{ hist.sender }}:</span>
                    {{ hist.content }}
                  </div>
                </div>
              </div>
            </div>
          </div>

          <!-- Style 1 (default): Native Workbench Rail & Style 2: Smart Inverted Graphite -->
          <div v-else data-ddt-part="chat-bubble-box" class="ddt-chat-bubble-box relative overflow-hidden">
            <span
              v-if="snap.style === 'native'"
              data-ddt-part="chat-bubble-rail"
              class="absolute inset-y-0 w-[3px]"
              :class="side === 'right' ? 'left-0' : 'right-0'"
              :style="{ background: 'var(--ddt-bubble-accent)' }"
            />
            <div
              class="py-2"
              :class="
                snap.style === 'native'
                  ? side === 'right'
                    ? 'pl-3 pr-2.5'
                    : 'pl-2.5 pr-3'
                  : 'px-2.5'
              "
            >
              <div class="flex items-center justify-between gap-1.5">
                <div class="flex items-center gap-1.5 min-w-0">
                  <span
                    v-if="snap.style === 'graphite'"
                    class="w-1.5 h-1.5 rounded-full shrink-0"
                    :style="{ background: 'var(--ddt-bubble-accent)' }"
                  />
                  <span
                    data-ddt-part="chat-bubble-tag"
                    class="px-1 py-[1px] rounded-[2px] text-[10px] font-medium leading-none shrink-0"
                  >
                    {{ channelLabel(latestMessage(item)!.channel) }}
                  </span>
                  <span data-ddt-part="chat-bubble-sender" class="text-[12px] font-semibold truncate">
                    {{ latestMessage(item)!.sender }}
                  </span>
                  <span
                    v-if="item.unread_count > 1"
                    class="px-1 py-[1px] rounded-[2px] text-[10px] font-semibold leading-none text-white shrink-0"
                    :style="{ background: 'var(--ddt-bubble-accent)' }"
                  >
                    {{ item.unread_count }}
                  </span>
                </div>
                <div class="flex items-center gap-1 shrink-0">
                  <span data-ddt-part="chat-bubble-time" class="text-[10px] font-mono">
                    {{ formatTime(latestMessage(item)!.timestamp_ms) }}
                  </span>
                  <button
                    v-if="!isPassthrough && !item.is_hover_peek"
                    type="button"
                    title="收起气泡（保留红点）"
                    class="ddt-chat-close w-4 h-4 rounded-[2px] flex items-center justify-center text-[12px] leading-none hover:bg-black/15 cursor-pointer"
                    @click="onDismiss(item, $event)"
                  >
                    ×
                  </button>
                </div>
              </div>
              <div data-ddt-part="chat-bubble-body" class="text-[12px] leading-[1.42] mt-1 line-clamp-2 break-words">
                {{ latestMessage(item)!.content }}
              </div>
              <div
                v-if="snap.collapsed || item.is_test"
                class="text-[10px] mt-1 truncate"
                :style="{ color: 'var(--ddt-bubble-muted)' }"
              >
                {{ item.is_test ? '预览 · ' : '' }}接收账号：{{ item.account_label }}
              </div>
              <div
                v-if="item.is_hover_peek && item.messages.length > 1"
                class="mt-1.5 pt-1 space-y-0.5 text-[11px]"
                :style="{ borderTop: '1px solid var(--ddt-bubble-border)', color: 'var(--ddt-bubble-muted)' }"
              >
                <div v-for="hist in item.messages.slice(1, 3)" :key="hist.id" class="truncate">
                  <span class="font-medium" :style="{ color: 'var(--ddt-bubble-text)' }">{{ hist.sender }}:</span>
                  {{ hist.content }}
                </div>
              </div>
            </div>
            <div
              v-if="remainingTTLMs(item) > 0"
              class="h-[2px] w-full overflow-hidden"
              style="background: rgba(128, 128, 128, 0.14)"
            >
              <div
                data-ddt-part="chat-bubble-ttl"
                class="h-full ddt-ttl-bar"
                :style="{
                  background: 'var(--ddt-bubble-accent)',
                  animationDuration: `${remainingTTLMs(item)}ms`,
                }"
              />
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.ddt-chat-bubble-item {
  opacity: var(--ddt-bubble-opacity, 0.92);
  filter: contrast(var(--ddt-bubble-contrast, 1));
  transition: opacity 140ms ease, transform 140ms ease;
}

.ddt-chat-bubble-item:hover {
  opacity: 1;
}

.ddt-chat-bubble-box {
  background: var(--ddt-bubble-bg);
  color: var(--ddt-bubble-text);
  border: 1px solid var(--ddt-bubble-border);
  border-radius: var(--ddt-bubble-radius, 3px);
  box-shadow: var(--ddt-bubble-shadow);
  backdrop-filter: blur(var(--ddt-bubble-blur, 12px));
  -webkit-backdrop-filter: blur(var(--ddt-bubble-blur, 12px));
}

[data-ddt-part='chat-bubble-sender'] {
  color: var(--ddt-bubble-sender);
}

[data-ddt-part='chat-bubble-body'] {
  color: var(--ddt-bubble-text);
}

[data-ddt-part='chat-bubble-time'] {
  color: var(--ddt-bubble-muted);
}

[data-ddt-part='chat-bubble-tag'] {
  background: var(--ddt-bubble-tag-bg);
  color: var(--ddt-bubble-tag-text);
  border: 1px solid var(--ddt-bubble-tag-border);
}

.ddt-chat-close {
  color: var(--ddt-bubble-muted);
  opacity: 0;
  transition: opacity 120ms ease, background-color 120ms ease;
}

.ddt-chat-bubble-item:hover .ddt-chat-close {
  opacity: 0.75;
}

.ddt-chat-close:hover {
  opacity: 1;
}

@keyframes ddtBubbleInRight {
  0% {
    opacity: 0;
    transform: translateX(-6px);
  }
  100% {
    opacity: var(--ddt-bubble-opacity, 0.92);
    transform: translateX(0);
  }
}

@keyframes ddtBubbleInLeft {
  0% {
    opacity: 0;
    transform: translateX(6px);
  }
  100% {
    opacity: var(--ddt-bubble-opacity, 0.92);
    transform: translateX(0);
  }
}

.ddt-bubble-enter-right {
  animation: ddtBubbleInRight 160ms cubic-bezier(0.16, 1, 0.3, 1);
}

.ddt-bubble-enter-left {
  animation: ddtBubbleInLeft 160ms cubic-bezier(0.16, 1, 0.3, 1);
}

@keyframes ddtBubbleTTL {
  from {
    transform: scaleX(1);
  }
  to {
    transform: scaleX(0);
  }
}

.ddt-ttl-bar {
  transform-origin: left center;
  animation-name: ddtBubbleTTL;
  animation-timing-function: linear;
  animation-fill-mode: forwards;
}
</style>
