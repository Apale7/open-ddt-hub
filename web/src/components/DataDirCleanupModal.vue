<script setup lang="ts">
import { ref } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import type { OldDataDirCleanupResult, PostMigrationNotice } from '../types'

const props = defineProps<{
  open: boolean
  notice: PostMigrationNotice | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'notify', message: string, isError?: boolean): void
  (e: 'cleaned', result: OldDataDirCleanupResult): void
}>()

const busy = ref(false)

function formatBytesHuman(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let v = bytes
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return idx >= 2 ? `${v.toFixed(idx === 3 ? 2 : 1)} ${units[idx]}` : `${Math.round(v)} ${units[idx]}`
}

function handleBackdropClose() {
  if (!busy.value) {
    emit('close')
  }
}

async function onConfirmCleanup() {
  if (busy.value || !props.notice) return
  busy.value = true
  try {
    const res = await api.cleanupOldDataDir()
    const freedText = formatBytesHuman(res.freed_bytes || 0)
    if (res.all_cleaned) {
      const pointerSuffix = res.pointer_preserved ? '（已自动保留 C 盘定位文件）' : ''
      emit('notify', `已安全清理旧目录数据，释放 ${freedText} 空间${pointerSuffix}`, false)
    } else {
      const remText = formatBytesHuman(res.remaining_bytes || 0)
      emit(
        'notify',
        `已清理并释放 ${freedText}，但仍有少量文件被占用（剩余约 ${remText}），可稍后重试安全清理`,
        true,
      )
    }
    emit('cleaned', res)
    emit('close')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div
    v-if="open && notice"
    data-ddt-part="datadir-cleanup-modal"
    class="fixed inset-0 z-50 bg-black/50 flex items-center justify-center p-2.5 sm:p-4"
    @click.self="handleBackdropClose"
  >
    <div
      class="w-full max-w-[440px] max-h-[calc(100vh-1.5rem)] flex flex-col overflow-hidden rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] shadow-xl p-3.5 sm:p-4 text-[12px]"
    >
      <div class="flex items-center justify-between gap-2 pb-2.5 shrink-0">
        <h3 class="text-[13px] sm:text-[13.5px] font-semibold text-[var(--ddt-text-primary)]">
          {{ notice.kind === 'cleanup_partial' ? '重试安全清理旧目录残留' : '确认安全清理旧目录数据' }}
        </h3>
        <button
          type="button"
          :disabled="busy"
          class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-subtle)] cursor-pointer disabled:opacity-40"
          @click="handleBackdropClose"
        >
          <Icon name="close" :size="13" />
        </button>
      </div>

      <div class="flex-1 min-h-0 overflow-y-auto space-y-2.5 pr-0.5">
        <div class="space-y-1.5 p-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]">
          <div class="text-[10.5px] text-[var(--ddt-text-muted)]">当前正在使用的新目录</div>
          <div class="font-mono text-[11px] text-[var(--ddt-text-primary)] font-medium break-all select-text">
            {{ notice.to_dir }}
          </div>

          <div class="text-[10.5px] text-[var(--ddt-text-muted)] pt-1">
            待清理的旧目录{{ notice.from_was_portable ? '（原便携目录备份）' : '' }}
          </div>
          <div class="font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all select-text">
            {{ notice.from_dir }}
          </div>

          <template v-if="notice.has_replaced_backup && notice.replaced_backup_dir">
            <div class="text-[10.5px] text-[var(--ddt-text-muted)] pt-1">覆盖迁移前备份目录（将一并清理）</div>
            <div class="font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all select-text">
              {{ notice.replaced_backup_dir }}
            </div>
          </template>

          <div class="flex items-center justify-between text-[10.5px] text-[var(--ddt-text-muted)] pt-1.5 border-t border-[var(--ddt-border)]">
            <span>预计释放磁盘空间</span>
            <span class="font-mono font-medium text-[var(--ddt-text-primary)]">
              约 {{ formatBytesHuman(notice.reclaimable_bytes) }}
            </span>
          </div>
        </div>

        <div class="p-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-info-border)] bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] text-[11px] leading-relaxed space-y-1">
          <div>
            • 程序仅按白名单清理已迁出的本程序数据（账号备份、控件、主题、浏览器缓存等），<strong>绝不删除非本程序文件</strong>。
          </div>
          <div v-if="notice.from_holds_pointer">
            • <strong>会自动保留 C 盘定位文件 <span class="font-mono">data_dir.json</span>（&lt; 1 KB）</strong>；请勿自行手动删除整个旧文件夹，否则下次启动将恢复默认目录。
          </div>
          <div>
            • 若检测到旧目录中的账号配置在迁移后被修改过，程序会自动中止清理以保护数据。
          </div>
        </div>

        <div class="px-2.5 py-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-warn-border)] bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] text-[11px] leading-relaxed">
          请先确认当前账号列表、设置和游戏登录均正常后再清理；清理完成后旧目录备份将无法恢复。
        </div>
      </div>

      <div class="flex items-center justify-end gap-2 pt-3 mt-2 border-t border-[var(--ddt-border)] shrink-0">
        <button
          type="button"
          :disabled="busy"
          class="px-3 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer disabled:opacity-40"
          @click="handleBackdropClose"
        >
          取消
        </button>
        <button
          type="button"
          :disabled="busy"
          class="px-3.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium cursor-pointer disabled:opacity-50"
          @click="onConfirmCleanup"
        >
          {{ busy ? '正在安全清理...' : '确认安全清理' }}
        </button>
      </div>
    </div>
  </div>
</template>
