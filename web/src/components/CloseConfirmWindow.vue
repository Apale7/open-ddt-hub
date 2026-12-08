<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { api } from '../api'
import { syncAppTheme } from '../theme/engine'
import Icon from './Icon.vue'

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')
const selectedAction = ref<'tray' | 'exit'>('tray')
const rememberChoice = ref(false)
const activeCount = ref(0)
const submitting = ref(false)

async function onConfirm() {
  if (submitting.value) return
  submitting.value = true
  try {
    await api.submitCloseDecision({
      action: selectedAction.value,
      remember: rememberChoice.value,
    })
  } catch {
    submitting.value = false
  }
}

async function onCancel() {
  if (submitting.value) return
  submitting.value = true
  try {
    await api.submitCloseDecision({ action: 'cancel' })
  } catch {
    submitting.value = false
  }
}

function onKeyDown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    void onCancel()
  } else if (e.key === 'Enter') {
    e.preventDefault()
    void onConfirm()
  }
}

onMounted(async () => {
  window.addEventListener('keydown', onKeyDown)
  try {
    const st = await api.getState()
    activeCount.value = st.sessions?.length ?? 0
    void syncAppTheme(st, { allowCustomCSS: false, allowWallpaper: false })
  } catch {
    // Ignore transient init errors; defaults remain usable.
  }
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeyDown)
})
</script>

<template>
  <div class="h-screen w-screen flex flex-col justify-between bg-[var(--ddt-bg-app)] text-[var(--ddt-text-primary)] p-4 select-none overflow-hidden">
    <div class="space-y-3">
      <div class="flex items-start gap-2.5">
        <div class="w-8 h-8 rounded-[var(--ddt-radius-md)] bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)] flex items-center justify-center shrink-0 mt-0.5">
          <Icon name="close" :size="16" />
        </div>
        <div class="min-w-0">
          <h2 class="text-[13.5px] font-semibold leading-snug text-[var(--ddt-text-primary)]">
            关闭 DDT Hub 主窗口
          </h2>
          <p class="text-[11.5px] text-[var(--ddt-text-secondary)] mt-0.5 leading-relaxed">
            <template v-if="activeCount > 0">
              当前有 <span class="font-semibold text-[var(--ddt-accent)]">{{ activeCount }}</span> 个账号正在运行，请选择关闭方式：
            </template>
            <template v-else>
              请选择点击窗口关闭按钮时的操作：
            </template>
          </p>
        </div>
      </div>

      <div class="space-y-2">
        <label
          class="flex items-start gap-2.5 p-2.5 rounded-[var(--ddt-radius-md)] border cursor-pointer transition"
          :class="
            selectedAction === 'tray'
              ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)]/70'
              : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)]'
          "
        >
          <input
            v-model="selectedAction"
            type="radio"
            name="close-action"
            value="tray"
            class="mt-0.5 accent-[var(--ddt-accent)] cursor-pointer"
          />
          <div class="min-w-0">
            <div class="text-[12.5px] font-medium text-[var(--ddt-text-primary)]">
              {{ isMacOS ? '隐藏到后台（程序坞 / 菜单栏）' : '最小化到系统托盘' }}
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
              {{ isMacOS ? '隐藏主窗口，后台保持所有账号在线，可从程序坞或顶部菜单栏图标恢复' : '隐藏主窗口，后台保持所有账号在线，可从右下角托盘图标恢复' }}
            </div>
          </div>
        </label>

        <label
          class="flex items-start gap-2.5 p-2.5 rounded-[var(--ddt-radius-md)] border cursor-pointer transition"
          :class="
            selectedAction === 'exit'
              ? 'border-[var(--ddt-danger-border)] bg-[var(--ddt-danger-bg)]/60'
              : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)]'
          "
        >
          <input
            v-model="selectedAction"
            type="radio"
            name="close-action"
            value="exit"
            class="mt-0.5 accent-[var(--ddt-danger-text)] cursor-pointer"
          />
          <div class="min-w-0">
            <div class="text-[12.5px] font-medium text-[var(--ddt-text-primary)]">
              直接退出程序
            </div>
            <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
              关闭全部已登录账号窗口并完全退出 DDT Hub
            </div>
          </div>
        </label>
      </div>
    </div>

    <div class="pt-3 border-t border-[var(--ddt-border)] flex items-center justify-between gap-2">
      <label class="inline-flex items-center gap-1.5 text-[11.5px] text-[var(--ddt-text-secondary)] cursor-pointer" title="可在「设置 → 界面与窗口」中随时重新修改">
        <input
          v-model="rememberChoice"
          type="checkbox"
          class="rounded border-[var(--ddt-border)] accent-[var(--ddt-accent)] cursor-pointer"
        />
        <span>下次不再询问</span>
      </label>

      <div class="flex items-center gap-2 shrink-0">
        <button
          type="button"
          class="px-3 py-1.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[12px] text-[var(--ddt-text-primary)] cursor-pointer transition"
          :disabled="submitting"
          @click="onCancel"
        >
          取消
        </button>
        <button
          type="button"
          class="px-3.5 py-1.5 rounded-[var(--ddt-radius-md)] text-[12px] font-medium text-white cursor-pointer transition disabled:opacity-60"
          :class="
            selectedAction === 'exit'
              ? 'bg-[var(--ddt-danger-text)] hover:opacity-90'
              : 'bg-[var(--ddt-accent)] hover:opacity-90'
          "
          :disabled="submitting"
          @click="onConfirm"
        >
          确定
        </button>
      </div>
    </div>
  </div>
</template>
