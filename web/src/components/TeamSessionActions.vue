<script setup lang="ts">
import type { SessionView } from '../types'
import { formatSpeedChip } from '../utils/speed'
import Icon from './Icon.vue'

defineProps<{ session: SessionView; turn: number }>()
defineEmits<{ activate: []; mute: []; close: []; retry: []; menu: [ev: MouseEvent] }>()
</script>

<template>
  <div class="flex items-center gap-1 shrink-0" @pointerdown.stop @auxclick.stop @contextmenu.prevent.stop="$emit('menu', $event)">
    <span v-if="turn" class="text-[10px] rounded px-1 bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]">{{ turn }}s</span>
    <span v-else-if="session.speed_enabled && session.effective_speed !== 1" class="text-[11px] font-mono text-[var(--ddt-accent)]">{{ formatSpeedChip(session.effective_speed) }}</span>
    <button type="button" class="p-1 cursor-pointer hover:bg-[var(--ddt-bg-card-hover)] rounded-[var(--ddt-radius-sm)]"
      :title="session.muted ? '恢复声音' : '静音此号'" @click="$emit('mute')">
      <Icon :name="session.muted ? 'vol-off' : 'vol-on'" :size="12" />
    </button>
    <button type="button" class="flex items-center gap-1 py-0.5 px-1.5 text-[11px] rounded-[var(--ddt-radius-sm)] cursor-pointer"
      :class="session.stage === 'error' ? 'bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]' : 'bg-[var(--ddt-accent-soft)] text-[var(--ddt-text-on-active)]'"
      :title="session.stage === 'error' ? session.error || '重试登录' : '显示游戏窗口 · 右键更多操作'"
      @click="session.stage === 'error' ? $emit('retry') : $emit('activate')">
      <Icon v-if="session.detached" name="external" :size="11" />
      {{ session.stage === 'error' ? '重试' : session.stage === 'browser_login' ? '选服' : session.stage === 'online' ? '显示' : '登录中' }}
    </button>
    <button type="button" class="p-1 cursor-pointer hover:text-[var(--ddt-danger-text)] hover:bg-[var(--ddt-danger-bg)] rounded-[var(--ddt-radius-sm)]"
      title="退出此账号" @click="$emit('close')"><Icon name="close" :size="12" /></button>
  </div>
</template>
