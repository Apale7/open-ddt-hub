<script setup lang="ts">
import { computed } from 'vue'
import type { SessionView, Team, WindowAction } from '../types'
import Icon from './Icon.vue'

const props = defineProps<{
  x: number
  y: number
  sessions: Record<string, SessionView>
  accountIds: string[]
  team?: Team
  grid: boolean
  allWindows?: boolean
  muted?: boolean
}>()
const emit = defineEmits<{ action: [action: WindowAction, ids: string[], teamId?: string]; close: []; toggleMute: [] }>()
const online = computed(() => props.accountIds.filter(id => {
  const session = props.sessions[id]
  return session && session.stage !== 'error' && (!props.team || session.team_id === props.team.id)
}))
const detached = computed(() => online.value.filter(id => props.sessions[id].detached))
const actions = computed(() => {
  const result: { key: WindowAction; label: string; ids: string[]; icon: InstanceType<typeof Icon>['$props']['name'] }[] = []
  const all = online.value
  const windows = detached.value
  if (!props.grid) result.push({ key: 'detach', label: '弹出独立窗口', ids: all.filter(id => !props.sessions[id].detached), icon: 'external' })
  const wholeTeam = props.team && props.accountIds.length === props.team.account_ids?.length
  result.push({ key: 'show', label: wholeTeam ? '显示本组窗口' : '显示独立窗口', ids: windows, icon: 'monitor' })
  if (all.length > 1) {
    result.push({ key: 'tile', label: '平铺排列', ids: all, icon: 'grid' })
    result.push({ key: 'corners', label: '四角排列', ids: all, icon: 'maximize' })
  }
  if (props.team) {
    result.push({ key: 'save', label: '保存当前布局', ids: windows, icon: 'layers' })
    const saved = new Set(props.team.placements?.map(p => p.account_id))
    if (all.some(id => saved.has(id))) result.push({ key: 'restore', label: '恢复分组布局', ids: all, icon: 'undo' })
  }
  result.push({ key: 'minimize', label: '最小化', ids: windows, icon: 'dock-bottom' })
  if (!props.grid) result.push({ key: 'dock', label: '收回主工作台', ids: windows, icon: 'sidebar' })
  return result.filter(item => item.ids.length)
})
const style = computed(() => {
  const height = actions.value.length * 30 + (props.allWindows ? 120 : 100)
  return {
    left: Math.max(4, Math.min(props.x, window.innerWidth - 194)) + 'px',
    top: Math.max(4, Math.min(props.y, window.innerHeight - height - 4)) + 'px',
  }
})
</script>

<template>
  <div class="absolute inset-0 z-50" @mousedown.self="emit('close')" @contextmenu.prevent.stop="emit('close')">
    <div :style="style" data-ddt-part="context-menu" role="group" aria-label="管理独立窗口"
      class="absolute w-[190px] max-w-[calc(100%-8px)] max-h-[calc(100%-8px)] overflow-y-auto py-1 bg-[var(--ddt-bg-menu)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] rounded-[var(--ddt-radius-md)] shadow-[var(--ddt-shadow-menu)] text-[12px]" @click.stop>
      <div class="py-1 px-2.5 mb-1 text-[11px] text-[var(--ddt-text-secondary)] border-b border-[var(--ddt-border)]">
        <div v-if="team" class="font-medium truncate">{{ team.name }}</div>
        <div v-else-if="allWindows" class="font-medium">全部游戏窗口</div>
        <template v-if="!online.length">暂无可操作的窗口</template>
        <template v-else-if="online.length === detached.length">已弹出 {{ detached.length }} 个窗口</template>
        <template v-else>已登录 {{ online.length }} · 已弹出 {{ detached.length }}</template>
      </div>
      <button v-for="item in actions" :key="item.key" type="button"
        class="flex items-center gap-2 w-full h-[30px] px-2.5 text-left cursor-pointer hover:bg-[var(--ddt-bg-active-soft)]"
        @click="emit('action', item.key, item.ids, team?.id)">
        <Icon :name="item.icon" :size="13" class="text-[var(--ddt-accent)]" />
        {{ item.label }}
      </button>
      <button v-if="allWindows" type="button"
        class="flex items-center gap-2 w-full h-[30px] px-2.5 text-left cursor-pointer border-t border-[var(--ddt-border)] hover:bg-[var(--ddt-bg-active-soft)]"
        @click="emit('close'); emit('toggleMute')">
        <Icon :name="muted ? 'vol-on' : 'vol-off'" :size="13" class="text-[var(--ddt-accent)]" />
        {{ muted ? '解除全局静音' : '全局静音' }}
      </button>
      <div v-if="!grid && online.length > detached.length && (online.length > 1 || actions.some(item => item.key === 'restore'))" class="px-2.5 py-1 text-[11px] text-[var(--ddt-text-muted)]">
        应用布局会弹出对应账号
      </div>
    </div>
  </div>
</template>
