<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { edition } from '../edition'
import type { AppState } from '../types'

defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
  (e: 'select-tab', tab: string): void
}>()

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')
const busyDiag = ref(false)
const copiedDiag = ref(false)
let copiedTimer: number | undefined

onBeforeUnmount(() => {
  window.clearTimeout(copiedTimer)
})

async function copyTextWithFallback(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    try {
      const ta = document.createElement('textarea')
      ta.value = text
      ta.setAttribute('readonly', '')
      ta.style.position = 'fixed'
      ta.style.left = '-9999px'
      document.body.appendChild(ta)
      ta.select()
      const ok = document.execCommand('copy')
      document.body.removeChild(ta)
      return ok
    } catch {
      return false
    }
  }
}

async function onCopyDiagnostics() {
  if (busyDiag.value) return
  busyDiag.value = true
  try {
    const res = await api.getDiagnostics()
    const txt = res.text || ''
    if (!txt) {
      emit('notify', '未获取到诊断信息', true)
      return
    }
    const ok = await copyTextWithFallback(txt)
    if (ok) {
      copiedDiag.value = true
      window.clearTimeout(copiedTimer)
      copiedTimer = window.setTimeout(() => {
        copiedDiag.value = false
      }, 2400)
      emit('notify', '环境与诊断信息已复制，可直接粘贴发送')
    } else {
      emit('select-tab', 'runtime#sec-diagnostics')
      emit('notify', '剪贴板写入受限，已为您跳转至诊断预览区', true)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyDiag.value = false
  }
}
</script>

<template>
  <div class="max-w-[520px] space-y-5">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">关于 {{ edition.appName }}</h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        {{
          !isMacOS && edition.SettingsVersionCard
            ? '客户端版本更新、历史版本回退、用户交流群与问题反馈指引'
            : '客户端版本信息、运行架构说明与问题排查反馈指引'
        }}
      </p>
    </div>

    <!-- 1. Version & Update Card (Pro Windows) OR Self-Contained App Plate (macOS / OSS) -->
    <div id="sec-about-version">
      <div id="sec-version-update">
        <component
          :is="edition.SettingsVersionCard"
          v-if="!isMacOS && edition.SettingsVersionCard"
          :state="state"
          @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
        />
        <section
          v-else
          class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5"
        >
          <div class="flex items-center justify-between gap-2 flex-wrap">
            <div class="flex items-center gap-2 flex-wrap">
              <span class="font-semibold text-[13px] text-[var(--ddt-text-primary)]">{{ edition.appName }}</span>
              <span class="px-1.5 py-0.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[11px] text-[var(--ddt-accent)]">
                v{{ state?.app_version || '1.0.1' }}
              </span>
              <span
                v-if="!isMacOS"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] border"
                :class="
                  state?.runtime.portable
                    ? 'bg-purple-500/15 text-purple-400 border-purple-400/35'
                    : 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-secondary)] border-[var(--ddt-border)]'
                "
              >
                {{ state?.runtime.portable ? '便携模式' : '标准模式' }}
              </span>
            </div>
            <span class="text-[11px] text-[var(--ddt-text-muted)]">
              {{ isMacOS ? 'macOS 原生轻量版' : '开源本地版' }}
            </span>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
            采用单账号进程隔离与本地免注册 Flash 宿主架构，账号配置仅加密保存在本机数据目录；内置 5:3 等比舞台、屏距标尺、自定义力度速查表、秘境 60 层 Buff 助手与单文件 CSS 主题换肤引擎。
          </p>
        </section>
      </div>
    </div>

    <!-- 2. Edition Community Card (QQ Group & QR Code, Pro/Streamer only) -->
    <component
      :is="edition.AboutCommunityCard"
      v-if="edition.AboutCommunityCard"
      :state="state"
      @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
    />

    <!-- 3. Universal Troubleshooting & Feedback Shortcut Card -->
    <section
      id="sec-feedback-guide"
      class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3 flex-wrap"
    >
      <div class="min-w-0 flex-1 space-y-0.5">
        <div class="font-medium text-[12px] text-[var(--ddt-text-primary)]">遇到白屏、闪退或卡顿如何反馈？</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)] leading-relaxed">
          反馈问题时附上脱敏运行环境摘要或错误日志（不含账号密码与 Cookie），可大幅加快排查定位
        </div>
      </div>

      <div class="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          :disabled="busyDiag"
          class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium flex items-center gap-1 cursor-pointer disabled:opacity-50 transition border"
          :class="
            copiedDiag
              ? 'bg-emerald-600 text-white border-emerald-600'
              : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
          "
          @click="onCopyDiagnostics"
        >
          <Icon :name="copiedDiag ? 'check' : 'clipboard'" :size="12" />
          <span>{{ copiedDiag ? '已复制摘要' : busyDiag ? '采集中...' : '复制环境摘要' }}</span>
        </button>

        <button
          type="button"
          class="h-[26px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium cursor-pointer transition"
          @click="emit('select-tab', 'runtime#sec-diagnostics')"
        >
          前往导出日志 ›
        </button>
      </div>
    </section>
  </div>
</template>
