<script setup lang="ts">
import { onBeforeUnmount, onMounted } from 'vue'
import Icon from './Icon.vue'

const props = defineProps<{
  open: boolean
  busy?: boolean
}>()

const emit = defineEmits<{
  (e: 'confirm'): void
  (e: 'cancel'): void
}>()

function onKeyDown(ev: KeyboardEvent) {
  if (!props.open) return
  if (ev.key === 'Escape' && !props.busy) {
    ev.preventDefault()
    ev.stopPropagation()
    emit('cancel')
  }
}

onMounted(() => {
  window.addEventListener('keydown', onKeyDown, true)
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeyDown, true)
})
</script>

<template>
  <Teleport to="body">
    <div
      v-if="open"
      data-ddt-part="speed-disclaimer-modal"
      class="fixed inset-0 z-[90] bg-black/45 flex items-center justify-center p-4 select-none"
      @click.self="!busy && emit('cancel')"
    >
      <div
        class="w-full max-w-[400px] rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] shadow-2xl p-4 space-y-3 text-[12px]"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 min-w-0">
            <span class="w-6 h-6 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] flex items-center justify-center shrink-0">
              <Icon name="shield" :size="14" />
            </span>
            <h3 class="text-[13.5px] font-semibold truncate">变速功能使用说明</h3>
          </div>
          <button
            type="button"
            :disabled="busy"
            class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-subtle)] cursor-pointer disabled:opacity-40"
            @click="emit('cancel')"
          >
            <Icon name="close" :size="13" />
          </button>
        </div>

        <div class="space-y-2 text-[11.5px] text-[var(--ddt-text-secondary)] leading-relaxed">
          <p>
            游戏变速属于调整客户端时间流速的辅助功能，原则上不符合游戏运营条款。常规游玩通常影响不大，但仍存在被官方抽查或触发风控的潜在风险。
          </p>
          <p class="p-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] text-[11px] text-[var(--ddt-text-muted)]">
            确认开启即表示您已知悉上述说明，并自愿承担使用该功能可能产生的后果。确认后本设备将记住您的选择，不再重复提示（后续可随时在「设置 → 画面与性能」中重置）。
          </p>
        </div>

        <div class="flex items-center justify-end gap-2 pt-1">
          <button
            type="button"
            :disabled="busy"
            class="h-[28px] px-3 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[11.5px] text-[var(--ddt-text-secondary)] cursor-pointer disabled:opacity-40 transition"
            @click="emit('cancel')"
          >
            暂不开启
          </button>
          <button
            type="button"
            :disabled="busy"
            class="h-[28px] px-3.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11.5px] font-medium cursor-pointer disabled:opacity-50 transition"
            @click="emit('confirm')"
          >
            {{ busy ? '正在开启...' : '已知悉，确认开启' }}
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>
