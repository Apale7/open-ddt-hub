<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import DataDirCleanupModal from './DataDirCleanupModal.vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { edition } from '../edition'
import type { AppState, DataDirInspection, LoadingAccelMode, PerfOverview, Preferences } from '../types'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

const isMacOS = typeof navigator !== 'undefined' && /Mac/i.test(navigator.platform || navigator.userAgent || '')

const LOADING_MODE_LABELS: Record<LoadingAccelMode, string> = {
  standard: '标准',
  fast: '高速',
  turbo: '极速',
}

const prefs = computed(() => props.state?.preferences)
const activeSessionId = computed(() => props.state?.active_session_id || '')

const showManualOCX = ref(false)
const manualOCXPath = ref('')
const busyOCX = ref(false)
const busyRefreshRuntime = ref(false)
const runtimeChangedWhileOnline = ref(false)

const busyDiag = ref(false)
const busyExportLog = ref(false)
const busyResetPerf = ref(false)
const copiedDiag = ref(false)
const showDiagPreview = ref(false)
const diagText = ref('')
const perfOverview = ref<PerfOverview | null>(null)
let copiedDiagTimer: number | undefined
let perfPollTimer: number | undefined

const busyPluginAPIToggle = ref(false)
const busyRotatePluginToken = ref(false)
const copiedPluginPath = ref(false)
let copiedPluginPathTimer: number | undefined
const pluginAPI = computed(() => props.state?.plugin_api)

const busyDataDirPick = ref(false)
const busyDataDirMigrate = ref(false)
const dataDirInspect = ref<DataDirInspection | null>(null)
const dataDirAction = ref<'migrate' | 'use_existing'>('migrate')
const dataDirKeepOld = ref(false)
const showOldDataCleanupModal = ref(false)
const confirmKeepOldForever = ref(false)
const busyDismissMigrationNotice = ref(false)

function loadingModeLabel(mode?: LoadingAccelMode) {
  return mode ? LOADING_MODE_LABELS[mode] : undefined
}

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onRestartActiveSession() {
  if (!activeSessionId.value) return
  try {
    await api.restartSession(activeSessionId.value)
    runtimeChangedWhileOnline.value = false
    emit('notify', '正在重启当前活跃账号...')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

// --- Runtime & OCX Maintenance ---
async function onClearCache() {
  try {
    const res = await api.clearCache()
    emit('notify', `已清理游戏资源缓存（${res.removed} 项，音量设置已保留）`)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onPickOCXDialog() {
  busyOCX.value = true
  try {
    const res = await api.pickOCX()
    if (!res.cancelled) {
      if ((props.state?.sessions.length || 0) > 0) {
        runtimeChangedWhileOnline.value = true
      }
      emit('notify', 'Flash 控件已导入并切换就绪')
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyOCX.value = false
  }
}

async function onManualImportOCX() {
  if (!manualOCXPath.value.trim()) return
  busyOCX.value = true
  try {
    await api.importOCX(manualOCXPath.value.trim())
    manualOCXPath.value = ''
    showManualOCX.value = false
    if ((props.state?.sessions.length || 0) > 0) {
      runtimeChangedWhileOnline.value = true
    }
    emit('notify', 'Flash 控件已导入并切换就绪')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyOCX.value = false
  }
}

async function onSelectFlashOCX(val: string) {
  busyOCX.value = true
  try {
    await api.updatePreferences({ flash_ocx_path: val || 'auto' })
    if ((props.state?.sessions.length || 0) > 0) {
      runtimeChangedWhileOnline.value = true
    }
    emit('notify', val ? '已切换 Flash 运行时（新开或重启生效）' : '已切换为自动选择运行时')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyOCX.value = false
  }
}

async function onRefreshRuntime() {
  busyRefreshRuntime.value = true
  try {
    const rt = await api.refreshRuntime()
    if (rt.ocx_ready) {
      emit('notify', `已检测到 ${rt.candidates?.length || 1} 个可用 Flash 运行时`)
    } else {
      emit('notify', '暂未检测到可用的 64 位 Flash 运行时', true)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyRefreshRuntime.value = false
  }
}

const ocxSourceBadge = computed(() => {
  const rt = props.state?.runtime
  if (!rt?.ocx_ready) {
    return edition.isRuntimeSyncing(props.state) ? '正在同步 19.0.0.162...' : '未就绪'
  }
  const verSuffix = rt.ocx_version ? ` · ${rt.ocx_version}` : ''
  switch (rt.ocx_source) {
    case 'builtin':
      return `已就绪 · 内置纯净版${verSuffix}`
    case 'system':
      return `已就绪 · 系统级 Flash${verSuffix}`
    default:
      return `已就绪 · 本地导入版${verSuffix}`
  }
})

const runtimeNotice = computed(() => edition.getRuntimeNotice(props.state))

function onRuntimeSwitched() {
  if ((props.state?.sessions.length || 0) > 0) {
    runtimeChangedWhileOnline.value = true
  }
}

// --- Data Directory & Migration ---
async function onOpenDataDir() {
  try {
    await api.openDataDir()
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onKeepOldForever() {
  if (busyDismissMigrationNotice.value) return
  busyDismissMigrationNotice.value = true
  try {
    await api.dismissPostMigrationNotice('all')
    confirmKeepOldForever.value = false
    emit('notify', '已保留旧目录备份并关闭清理提醒')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyDismissMigrationNotice.value = false
  }
}

const dataDirModeMeta = computed(() => {
  const rt = props.state?.runtime
  const mode = rt?.data_dir_mode || (rt?.portable ? 'portable' : 'standard')
  if (mode === 'portable') {
    return { label: '便携目录', cls: 'bg-purple-500/15 text-purple-500 border-purple-400/35' }
  }
  if (mode === 'custom') {
    return { label: '自定义目录', cls: 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border-emerald-500/35' }
  }
  return { label: '默认目录', cls: 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-secondary)] border-[var(--ddt-border)]' }
})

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

function openDataDirInspectionModal(ins: DataDirInspection) {
  if (!ins.can_migrate) {
    emit('notify', ins.error || '所选目录不可用', true)
    return
  }
  dataDirInspect.value = ins
  if (ins.can_use_existing) {
    dataDirAction.value = 'use_existing'
  } else {
    dataDirAction.value = 'migrate'
  }
  dataDirKeepOld.value = true
}

async function onPickDataDir() {
  busyDataDirPick.value = true
  try {
    const res = await api.pickDataDir()
    if (!res.cancelled && res.inspection) {
      openDataDirInspectionModal(res.inspection)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyDataDirPick.value = false
  }
}

async function onInspectPresetDataDir(mode: 'portable' | 'standard') {
  busyDataDirPick.value = true
  try {
    const ins = await api.inspectDataDir({ target_mode: mode })
    openDataDirInspectionModal(ins)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyDataDirPick.value = false
  }
}

async function onConfirmDataDirMigrate() {
  const ins = dataDirInspect.value
  if (!ins || busyDataDirMigrate.value) return
  if (dataDirAction.value === 'use_existing' && !ins.can_use_existing) {
    emit('notify', ins.existing_error || '目标目录中的数据无效，无法直接切换', true)
    return
  }
  if (dataDirAction.value === 'migrate' && !ins.can_overwrite_migrate) {
    emit('notify', ins.space_error || '目标目录空间不足，无法执行迁移', true)
    return
  }
  busyDataDirMigrate.value = true
  try {
    await api.migrateDataDir({
      target_dir: ins.selected_dir || ins.target_dir,
      target_mode: ins.target_mode,
      action: dataDirAction.value,
      keep_old: dataDirAction.value === 'migrate' ? dataDirKeepOld.value : false,
      expected_target_dir: ins.target_dir,
      expected_existing_sha256: ins.existing_store_sha256 || '',
      allow_overwrite_existing: dataDirAction.value === 'migrate' && ins.has_existing_data,
    })
    emit('notify', '正在关闭当前会话并迁移数据，完成后将自动重启…')
  } catch (e) {
    busyDataDirMigrate.value = false
    emit('notify', (e as Error).message, true)
  }
}

// --- Diagnostics & Live Perf Sampling ---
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
  busyDiag.value = true
  try {
    const res = await api.getDiagnostics()
    diagText.value = res.text || ''
    if (!diagText.value) {
      emit('notify', '未获取到诊断信息', true)
      return
    }
    const ok = await copyTextWithFallback(diagText.value)
    if (ok) {
      copiedDiag.value = true
      window.clearTimeout(copiedDiagTimer)
      copiedDiagTimer = window.setTimeout(() => {
        copiedDiag.value = false
      }, 2500)
      emit('notify', '环境与诊断信息已复制，可直接粘贴发送')
    } else {
      showDiagPreview.value = true
      emit('notify', '自动写入剪贴板受限，请在下方展开框中全选复制', true)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyDiag.value = false
  }
}

async function onToggleDiagPreview() {
  if (showDiagPreview.value) {
    showDiagPreview.value = false
    return
  }
  busyDiag.value = true
  try {
    const res = await api.getDiagnostics()
    diagText.value = res.text || ''
    showDiagPreview.value = true
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyDiag.value = false
  }
}

async function refreshPerfOverview() {
  if (!prefs.value?.perf_telemetry_enabled) {
    perfOverview.value = null
    return
  }
  try {
    perfOverview.value = await api.getPerfOverview()
  } catch {
    // Ignore transient polling errors
  }
}

function stopPerfPolling() {
  if (perfPollTimer !== undefined) {
    window.clearInterval(perfPollTimer)
    perfPollTimer = undefined
  }
}

function syncPerfPolling() {
  const shouldPoll = Boolean(prefs.value?.perf_telemetry_enabled) && !document.hidden
  if (!shouldPoll) {
    stopPerfPolling()
    if (!prefs.value?.perf_telemetry_enabled) {
      perfOverview.value = null
    }
    return
  }
  void refreshPerfOverview()
  if (perfPollTimer === undefined) {
    perfPollTimer = window.setInterval(() => {
      if (document.hidden || !prefs.value?.perf_telemetry_enabled) {
        stopPerfPolling()
        return
      }
      void refreshPerfOverview()
    }, 3000)
  }
}

async function onResetPerfTelemetry() {
  if (busyResetPerf.value) return
  busyResetPerf.value = true
  try {
    perfOverview.value = await api.resetPerfTelemetry()
    emit('notify', '已清空本次采样统计、卡顿明细与慢请求记录')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyResetPerf.value = false
  }
}

function formatPerfTime(tsMs?: number) {
  if (!tsMs) return '--:--:--'
  const d = new Date(tsMs)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

async function onExportErrorLog() {
  if (busyExportLog.value) return
  busyExportLog.value = true
  try {
    const res = await api.exportErrorLog()
    if (res.cancelled) return
    const fileName = (res.path || '').split(/[\\/]/).pop() || '错误日志.txt'
    emit('notify', `错误日志已导出：${fileName}`)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyExportLog.value = false
  }
}

watch(
  () => prefs.value?.perf_telemetry_enabled,
  () => {
    syncPerfPolling()
  }
)

onMounted(() => {
  document.addEventListener('visibilitychange', syncPerfPolling)
  syncPerfPolling()
})

async function onTogglePluginAPI(enabled: boolean) {
  if (busyPluginAPIToggle.value) return
  busyPluginAPIToggle.value = true
  try {
    await api.updatePreferences({ plugin_api_enabled: enabled })
    emit('notify', enabled ? '已开启本地插件只读 API (v1)' : '已关闭本地插件只读 API，连接凭据已清理')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyPluginAPIToggle.value = false
  }
}

async function onRotatePluginAPIToken() {
  if (busyRotatePluginToken.value) return
  busyRotatePluginToken.value = true
  try {
    await api.rotatePluginAPIToken()
    emit('notify', '已重置插件访问令牌，旧令牌立即失效')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyRotatePluginToken.value = false
  }
}

async function onCopyPluginDiscoveryPath() {
  const path = pluginAPI.value?.discovery_path || ''
  if (!path) return
  try {
    await navigator.clipboard.writeText(path)
    copiedPluginPath.value = true
    window.clearTimeout(copiedPluginPathTimer)
    copiedPluginPathTimer = window.setTimeout(() => {
      copiedPluginPath.value = false
    }, 1800)
    emit('notify', '已复制发现文件路径')
  } catch {
    emit('notify', '复制失败，请手动选中路径复制', true)
  }
}

onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', syncPerfPolling)
  stopPerfPolling()
  window.clearTimeout(copiedDiagTimer)
  window.clearTimeout(copiedPluginPathTimer)
})
</script>

<template>
  <div class="max-w-[520px] space-y-5">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">存储与维护</h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        {{ isMacOS ? '本地数据存储位置、Flash 缓存清理、内置运行时状态及问题排查日志' : edition.runtimeSubtitle }}
      </p>
    </div>

    <!-- 1. Active Data Directory & Migration -->
    <section id="sec-data-dir" class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
      <div class="flex items-center justify-between gap-2 flex-wrap">
        <div class="flex items-center gap-2">
          <span class="font-medium text-[var(--ddt-text-primary)]">本地数据存储目录</span>
          <span
            v-if="!isMacOS"
            class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] border"
            :class="dataDirModeMeta.cls"
          >
            {{ dataDirModeMeta.label }}
          </span>
        </div>
        <button
          type="button"
          class="px-2.5 py-1 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] flex items-center gap-1 cursor-pointer"
          @click="onOpenDataDir"
        >
          <Icon name="folder-open" :size="13" />
          <span>打开目录</span>
        </button>
      </div>
      <div class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all select-text">
        {{ state?.runtime.data_dir || '-' }}
      </div>
      <div v-if="!isMacOS" class="flex items-center gap-2 flex-wrap">
        <button
          type="button"
          :disabled="busyDataDirPick || busyDataDirMigrate"
          class="px-3 py-1.5 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] text-[11.5px] font-medium disabled:opacity-50 cursor-pointer transition"
          @click="onPickDataDir"
        >
          {{ busyDataDirPick ? '选择目录中...' : '更改目录…' }}
        </button>
        <button
          v-if="state?.runtime.data_dir_mode !== 'portable' && !state?.runtime.portable"
          type="button"
          :disabled="busyDataDirPick || busyDataDirMigrate"
          class="px-2.5 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11.5px] text-[var(--ddt-text-primary)] disabled:opacity-50 cursor-pointer transition"
          title="将配置与数据迁移到程序同级 ddthub-data 文件夹（便携模式）"
          @click="onInspectPresetDataDir('portable')"
        >
          迁至程序目录（便携）
        </button>
        <button
          v-if="(state?.runtime.data_dir_mode && state.runtime.data_dir_mode !== 'standard') || state?.runtime.portable"
          type="button"
          :disabled="busyDataDirPick || busyDataDirMigrate"
          class="px-2.5 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11.5px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] disabled:opacity-50 cursor-pointer transition"
          title="迁回系统默认 %AppData%\ddt-hub 目录"
          @click="onInspectPresetDataDir('standard')"
        >
          恢复默认目录
        </button>
      </div>
      <div v-if="!isMacOS" class="text-[10.5px] text-[var(--ddt-text-muted)] leading-relaxed">
        可将账号配置、Flash 控件、字体、主题与浏览器缓存整体迁至其他磁盘（C 盘仅保留 &lt; 1 KB 定位文件）。迁移时默认保留原目录备份，重启确认正常后可在界面中一键安全清理旧数据。确认后将自动关闭当前账号、迁移数据并重启程序。
      </div>

      <!-- Post-Migration Pending Old Data Cleanup Area -->
      <div
        v-if="!isMacOS && state?.post_migration_notice?.can_cleanup"
        data-ddt-part="settings-old-datadir-cleanup"
        class="mt-2 p-3 rounded-[var(--ddt-radius-sm)] border space-y-2"
        :class="
          state.post_migration_notice.kind === 'cleanup_partial'
            ? 'border-[var(--ddt-warn-border)] bg-[var(--ddt-warn-bg)]'
            : 'border-[var(--ddt-info-border)] bg-[var(--ddt-info-bg)]'
        "
      >
        <div class="flex items-center justify-between gap-2 flex-wrap">
          <div
            class="font-medium text-[11.5px] flex items-center gap-1.5"
            :class="
              state.post_migration_notice.kind === 'cleanup_partial'
                ? 'text-[var(--ddt-warn-text)]'
                : 'text-[var(--ddt-info-text)]'
            "
          >
            <Icon
              :name="state.post_migration_notice.kind === 'cleanup_partial' ? 'alert' : 'broom'"
              :size="13"
            />
            <span>
              {{
                state.post_migration_notice.kind === 'cleanup_partial'
                  ? '旧目录存在未清理残留'
                  : '待清理的旧目录备份数据'
              }}
            </span>
          </div>
          <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] font-mono text-[10.5px] text-[var(--ddt-text-primary)]">
            可释放约 {{ formatBytesHuman(state.post_migration_notice.reclaimable_bytes) }}
          </span>
        </div>

        <div class="space-y-1 text-[10.5px]">
          <div class="text-[var(--ddt-text-muted)]">
            旧目录路径{{ state.post_migration_notice.from_was_portable ? '（原便携目录备份）' : '' }}：
          </div>
          <div class="px-2 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all select-text">
            {{ state.post_migration_notice.from_dir }}
          </div>
          <template v-if="state.post_migration_notice.has_replaced_backup && state.post_migration_notice.replaced_backup_dir">
            <div class="text-[var(--ddt-text-muted)] pt-0.5">覆盖迁移前备份目录（将一并清理）：</div>
            <div class="px-2 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all select-text">
              {{ state.post_migration_notice.replaced_backup_dir }}
            </div>
          </template>
        </div>

        <div
          class="text-[10.5px] leading-relaxed"
          :class="
            state.post_migration_notice.kind === 'cleanup_partial'
              ? 'text-[var(--ddt-warn-text)]'
              : 'text-[var(--ddt-info-text)]'
          "
        >
          <template v-if="state.post_migration_notice.from_holds_pointer">
            确认新目录账号与设置正常后，请使用下方按钮一键安全清理。程序会自动保留 C 盘定位文件 <span class="font-mono">data_dir.json</span>（&lt; 1 KB）及非本程序文件，<strong>切勿手动删除整个旧文件夹</strong>。
          </template>
          <template v-else>
            确认新目录账号与设置正常后，可一键安全清理旧目录中的本程序备份文件，绝不删除非本程序文件。
          </template>
        </div>

        <div class="flex items-center gap-2 flex-wrap pt-0.5">
          <button
            type="button"
            class="px-3 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11.5px] font-medium flex items-center gap-1 cursor-pointer transition"
            @click="showOldDataCleanupModal = true"
          >
            <Icon name="broom" :size="12" />
            <span>{{ state.post_migration_notice.kind === 'cleanup_partial' ? '重试安全清理' : '一键安全清理旧数据' }}</span>
          </button>

          <template v-if="!confirmKeepOldForever">
            <button
              type="button"
              :disabled="busyDismissMigrationNotice"
              class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] text-[11.5px] cursor-pointer disabled:opacity-50 transition"
              @click="confirmKeepOldForever = true"
            >
              永久保留备份，不再提示
            </button>
          </template>
          <template v-else>
            <span class="text-[11px] text-[var(--ddt-text-secondary)]">确认不再提醒清理？</span>
            <button
              type="button"
              :disabled="busyDismissMigrationNotice"
              class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] text-[11px] font-medium cursor-pointer disabled:opacity-50"
              @click="onKeepOldForever"
            >
              {{ busyDismissMigrationNotice ? '保存中...' : '确认保留' }}
            </button>
            <button
              type="button"
              :disabled="busyDismissMigrationNotice"
              class="px-2 py-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] text-[11px] cursor-pointer disabled:opacity-50"
              @click="confirmKeepOldForever = false"
            >
              取消
            </button>
          </template>
        </div>
      </div>
    </section>

    <!-- 2. Flash Cache & OCX Runtime -->
    <div id="sec-flash-runtime" class="space-y-5">
      <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] flex items-center justify-between gap-3">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">清理本地资源缓存</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">清理共享静态资源缓存及旧版 Flash 冗余资源缓存（保留游戏音量设置，不影响在线账号）</div>
        </div>
        <button
          type="button"
          class="px-3 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] flex items-center gap-1 shrink-0 cursor-pointer"
          @click="onClearCache"
        >
          <Icon name="broom" :size="13" />
          <span>立即清理</span>
        </button>
      </section>

      <section class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
        <div class="flex items-center justify-between gap-2">
          <span class="font-medium text-[var(--ddt-text-primary)]">Flash 运行时组件</span>
          <div class="flex items-center gap-1.5">
            <span
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[11px] border"
              :class="
                state?.runtime.ocx_ready
                  ? state?.runtime.ocx_source === 'system'
                    ? runtimeNotice?.tone === 'warn'
                      ? 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border-[var(--ddt-warn-border)]'
                      : 'bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] border-[var(--ddt-info-border)]'
                    : 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                  : edition.isRuntimeSyncing(state)
                    ? 'bg-[var(--ddt-info-bg)] text-[var(--ddt-info-text)] border-[var(--ddt-info-border)]'
                    : 'bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] border-[var(--ddt-warn-border)]'
              "
            >
              {{ ocxSourceBadge }}
            </span>
            <button
              v-if="!isMacOS"
              type="button"
              :disabled="busyRefreshRuntime"
              class="px-2 py-0.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11px] flex items-center gap-1 text-[var(--ddt-text-secondary)] disabled:opacity-50 cursor-pointer"
              title="重新扫描本地与系统已安装的 64 位 Flash 运行时"
              @click="onRefreshRuntime"
            >
              <Icon name="refresh" :size="10" />
              <span>{{ busyRefreshRuntime ? '扫描中' : '重新检测' }}</span>
            </button>
          </div>
        </div>

        <div v-if="!isMacOS && (state?.runtime.candidates?.length || 0) > 0" class="space-y-1">
          <div class="text-[11px] text-[var(--ddt-text-secondary)]">选择使用的运行时（共检测到 {{ state?.runtime.candidates.length }} 项）：</div>
          <select
            :disabled="busyOCX"
            :value="prefs?.flash_ocx_path || ''"
            class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[12px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)] disabled:opacity-50 cursor-pointer"
            @change="onSelectFlashOCX(($event.target as HTMLSelectElement).value)"
          >
            <option value="">{{ edition.runtimeAutoOptionLabel }}</option>
            <option
              v-for="cand in state?.runtime.candidates || []"
              :key="cand.path"
              :value="cand.path"
            >
              {{ cand.label }}
            </option>
          </select>
        </div>

        <div v-if="state?.runtime.ocx_path" class="font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all">
          当前路径：{{ state.runtime.ocx_path }}
        </div>
        <div
          v-else-if="!runtimeNotice"
          class="text-[11px] text-[var(--ddt-warn-text)] leading-relaxed"
        >
          {{ edition.getMissingOcxText(state) }}
        </div>

        <div
          v-if="runtimeNotice"
          class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[11px] leading-relaxed"
          :class="
            runtimeNotice.tone === 'warn'
              ? 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
              : 'bg-[var(--ddt-info-bg)] border-[var(--ddt-info-border)] text-[var(--ddt-info-text)]'
          "
        >
          {{ runtimeNotice.text }}
        </div>

        <div
          v-if="runtimeChangedWhileOnline && activeSessionId"
          class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] flex items-center justify-between gap-2 text-[11px]"
        >
          <span>切换 Flash 运行时后，已在线的账号需要重启后生效。</span>
          <button
            type="button"
            class="px-2 py-0.5 bg-amber-600 hover:bg-amber-700 text-white rounded-[var(--ddt-radius-sm)] shrink-0 cursor-pointer"
            @click="onRestartActiveSession"
          >
            重启当前账号
          </button>
        </div>

        <div v-if="!isMacOS" class="flex items-center flex-wrap gap-2 pt-1">
          <component
            :is="edition.RuntimeSetupAction"
            v-if="edition.RuntimeSetupAction && (!state?.runtime.has_builtin_ocx || state?.runtime.ocx_source !== 'builtin')"
            v-model:busy="busyOCX"
            :has-system="state?.runtime.has_system_ocx"
            :state="state"
            @switched="onRuntimeSwitched"
            @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
          />
          <button
            type="button"
            :disabled="busyOCX"
            class="px-3 py-1.5 bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] rounded-[var(--ddt-radius-sm)] disabled:opacity-50 cursor-pointer"
            @click="onPickOCXDialog"
          >
            {{ isMacOS ? '选择本地 Flash 插件 (.plugin)...' : '选择本地 Flash 控件 (.ocx)...' }}
          </button>
          <button
            type="button"
            class="px-2.5 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-secondary)] cursor-pointer"
            @click="showManualOCX = !showManualOCX"
          >
            手动输入路径
          </button>
        </div>

        <form v-if="!isMacOS && showManualOCX" class="flex gap-1.5 pt-1" @submit.prevent="onManualImportOCX">
          <input
            v-model="manualOCXPath"
            type="text"
            required
            :placeholder="isMacOS ? '/Library/Internet Plug-Ins/Flash Player.plugin' : 'C:\\...\\Flash64_*.ocx'"
            class="flex-1 px-2 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
          />
          <button
            type="submit"
            :disabled="busyOCX"
            class="px-3 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] hover:bg-[var(--ddt-bg-card-hover)] rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-primary)] shrink-0 cursor-pointer"
          >
            导入
          </button>
        </form>
      </section>
    </div>

    <!-- 3. Troubleshooting & Environment Diagnostics -->
    <section id="sec-diagnostics" class="p-3.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
      <div class="space-y-2">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">问题排查与错误日志</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
            遇到进程异常退出或进服失败时，可一键导出完整脱敏错误日志（含主/子进程输出、崩溃堆栈及系统崩溃记录，不含账号密码与 Cookie）
          </div>
        </div>
        <div class="flex items-center flex-wrap gap-1.5">
          <button
            type="button"
            :disabled="busyExportLog"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium flex items-center gap-1 cursor-pointer disabled:opacity-50 transition bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)]"
            @click="onExportErrorLog"
          >
            <Icon name="import" :size="12" />
            <span>{{ busyExportLog ? '正在导出...' : '导出错误日志 (.txt)' }}</span>
          </button>
          <button
            type="button"
            :disabled="busyDiag"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium flex items-center gap-1 cursor-pointer disabled:opacity-50 transition border"
            :class="
              copiedDiag
                ? 'bg-emerald-600 text-white border-emerald-600'
                : 'bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
            "
            @click="onCopyDiagnostics"
          >
            <Icon :name="copiedDiag ? 'check' : 'clipboard'" :size="12" />
            <span>{{ copiedDiag ? '已复制' : busyDiag ? '采集中...' : '复制环境摘要' }}</span>
          </button>
          <button
            type="button"
            :disabled="busyDiag"
            class="px-2 py-1.5 bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer disabled:opacity-50"
            @click="onToggleDiagPreview"
          >
            {{ showDiagPreview ? '收起' : '预览' }}
          </button>
        </div>
      </div>

      <pre
        v-if="showDiagPreview"
        class="max-h-[190px] overflow-y-auto thin-scroll p-2.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[10.5px] leading-[1.45] text-[var(--ddt-text-primary)] whitespace-pre-wrap break-all select-all"
      >{{ diagText }}</pre>

      <!-- Opt-in Performance Diagnostics Sampling (Default OFF) -->
      <div class="pt-2.5 border-t border-[var(--ddt-border)]/70">
        <label
          class="flex items-center justify-between gap-3 cursor-pointer"
          title="默认关闭（零采集开销）。排查卡顿或 CPU/内存异常时临时开启，游玩 1~2 分钟后点击上方「导出错误日志」即可附带详细采样数据，排查完成后建议关闭。"
        >
          <div class="min-w-0">
            <div class="flex items-center gap-1.5">
              <span class="text-[12px] font-medium text-[var(--ddt-text-primary)]">性能诊断采集</span>
              <span
                v-if="prefs?.perf_telemetry_enabled"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
              >
                采集中 · 导出日志自动附带
              </span>
              <span v-else class="text-[10.5px] text-[var(--ddt-text-muted)] font-normal">默认关闭</span>
            </div>
            <div class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
              排查卡顿或 CPU/内存异常时临时开启，游玩片刻后点击上方「导出错误日志」即可附带实时采样，排查后建议关闭
            </div>
          </div>
          <input
            type="checkbox"
            class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
            :checked="prefs?.perf_telemetry_enabled ?? false"
            @change="
              patchPref(
                { perf_telemetry_enabled: ($event.target as HTMLInputElement).checked },
                ($event.target as HTMLInputElement).checked
                  ? '已开启性能诊断采集，游玩 1~2 分钟后导出错误日志即可附带采样数据'
                  : '已关闭性能诊断采集'
              )
            "
          />
        </label>

        <div
          v-if="prefs?.perf_telemetry_enabled"
          class="mt-2.5 p-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] space-y-2"
        >
          <div class="flex items-center justify-between gap-2">
            <div class="text-[10.5px] text-[var(--ddt-text-secondary)] font-medium">
              实时采样摘要
              <span class="font-mono text-[10px] text-[var(--ddt-text-muted)] ml-1">
                {{ formatPerfTime(perfOverview?.timestamp_ms) }}
              </span>
            </div>
            <div class="flex items-center gap-1.5">
              <button
                type="button"
                class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-secondary)] cursor-pointer"
                @click="refreshPerfOverview"
              >
                刷新
              </button>
              <button
                type="button"
                :disabled="busyResetPerf"
                class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-primary)] cursor-pointer disabled:opacity-50"
                title="清空当前采样周期内的慢请求、卡顿事件与峰值记录（不清除已缓存的游戏静态资源）"
                @click="onResetPerfTelemetry"
              >
                {{ busyResetPerf ? '清空中...' : '清空本次采样' }}
              </button>
            </div>
          </div>

          <div v-if="perfOverview" class="space-y-1.5 font-mono text-[10px] leading-[1.45] text-[var(--ddt-text-secondary)]">
            <div v-if="perfOverview.shell" class="flex flex-wrap gap-x-2.5 gap-y-0.5">
              <span class="text-[var(--ddt-text-primary)] font-semibold">主进程</span>
              <span>CPU {{ perfOverview.shell.cpu_pct.toFixed(1) }}%</span>
              <span>内存 {{ perfOverview.shell.ws_mb.toFixed(0) }}/{{ perfOverview.shell.private_mb.toFixed(0) }}MB</span>
              <span>Heap {{ perfOverview.shell.heap_alloc_mb.toFixed(1) }}MB</span>
              <span>GCmax {{ perfOverview.shell.max_gc_pause_ms.toFixed(1) }}ms</span>
              <span>SSE {{ perfOverview.shell.sse_broadcasts_s.toFixed(1) }}/s</span>
              <span>上报 {{ perfOverview.shell.worker_reports_s.toFixed(1) }}/s</span>
            </div>

            <div v-if="perfOverview.asset_cache_trace" class="flex flex-wrap gap-x-2.5 gap-y-0.5">
              <span class="text-[var(--ddt-text-primary)] font-semibold">资源缓存</span>
              <span>并发 {{ perfOverview.asset_cache_trace.in_flight }}(峰{{ perfOverview.asset_cache_trace.peak_in_flight }})</span>
              <span>落盘队列 {{ perfOverview.asset_cache_trace.disk_queue_len }}(峰{{ perfOverview.asset_cache_trace.peak_disk_queue_len }})</span>
              <span :class="(perfOverview.asset_cache_trace.slow_requests?.length || 0) > 0 ? 'text-amber-500 font-semibold' : ''">
                慢请求 {{ perfOverview.asset_cache_trace.slow_requests?.length || 0 }}条
              </span>
              <span v-if="perfOverview.asset_cache">
                命中 {{ perfOverview.asset_cache.mem_hits }}/{{ perfOverview.asset_cache.disk_hits }}/{{ perfOverview.asset_cache.revalidated_304 }}/{{ perfOverview.asset_cache.misses }}
              </span>
            </div>

            <div v-if="perfOverview.sessions.length > 0" class="pt-1 border-t border-[var(--ddt-border)]/60 space-y-1">
              <div
                v-for="se in perfOverview.sessions"
                :key="se.session_id"
                class="px-2 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]/60 space-y-0.5"
              >
                <div class="flex items-center justify-between gap-2">
                  <span class="text-[var(--ddt-text-primary)] font-semibold">
                    #{{ se.index }}{{ se.active ? ' ★' : '' }} [{{ se.server_key }}]
                    <span v-if="se.loading_accel_mode" class="ml-1">{{ loadingModeLabel(se.loading_accel_mode) }}档</span>
                    <span v-if="se.in_battle" class="text-rose-500 ml-1">战斗中</span>
                    <span v-else-if="se.in_room" class="text-amber-500 ml-1">房间内</span>
                    <span v-else class="text-[var(--ddt-text-muted)] ml-1">{{ se.stage }}</span>
                  </span>
                  <span v-if="se.perf" class="text-[var(--ddt-text-muted)]">
                    {{ se.perf.present_mode.toUpperCase() }} · {{ se.perf.speed_eff.toFixed(1) }}x · PID {{ se.perf.pid }}
                  </span>
                </div>

                <template v-if="se.perf">
                  <div class="flex flex-wrap gap-x-2.5 gap-y-0.5">
                    <span>CPU {{ se.perf.cpu_pct.toFixed(1) }}%</span>
                    <span>私有 {{ se.perf.private_mb.toFixed(0) }}MB</span>
                    <span>帧 {{ (se.perf.msg_tick_s ?? 0).toFixed(1) }}/s</span>
                    <span :class="(se.perf.tick_drop_s ?? 0) >= 0.5 ? 'text-amber-500 font-semibold' : ''">
                      掉帧 {{ (se.perf.tick_drop_s ?? 0).toFixed(1) }}/s(最大{{ (se.perf.tick_gap_max_ms ?? 0).toFixed(0) }}ms)
                    </span>
                    <span :class="se.perf.ui_stalls > 0 || se.perf.ui_max_ms >= 50 ? 'text-rose-500 font-semibold' : ''">
                      卡顿 {{ se.perf.ui_stalls }}次(max {{ se.perf.ui_max_ms.toFixed(0) }}ms / 画{{ se.perf.paint_max_ms.toFixed(0) }}ms)
                    </span>
                  </div>
                  <div class="flex flex-wrap gap-x-2.5 gap-y-0.5 text-[var(--ddt-text-muted)]">
                    <span>IO 读{{ (se.perf.io_r_kb_s ?? 0).toFixed(0) }}/写{{ (se.perf.io_w_kb_s ?? 0).toFixed(0) }}KB/s</span>
                    <span>GDI/U {{ se.perf.gdi_objs ?? 0 }}/{{ se.perf.user_objs ?? 0 }}</span>
                    <span>TCP {{ (se.perf.tcp_rx_p_s ?? 0).toFixed(0) }}/{{ (se.perf.tcp_tx_p_s ?? 0).toFixed(0) }}p/s</span>
                    <span v-if="se.perf.top_threads && se.perf.top_threads.length > 0">
                      热点 {{ se.perf.top_threads.slice(0, 2).map((t) => `${t.label}(${t.u_ms_s.toFixed(0)}/${t.k_ms_s.toFixed(0)})`).join(' ') }}
                    </span>
                  </div>
                  <div
                    v-if="se.perf.recent_stalls && se.perf.recent_stalls.length > 0"
                    class="text-rose-500/90 truncate"
                  >
                    最近卡顿:
                    {{ se.perf.recent_stalls[se.perf.recent_stalls.length - 1].msg_name }}
                    总{{ se.perf.recent_stalls[se.perf.recent_stalls.length - 1].dur_ms.toFixed(0) }}ms
                    (绘制{{ se.perf.recent_stalls[se.perf.recent_stalls.length - 1].paint_ms.toFixed(0) }}ms)
                  </div>
                </template>
                <div v-else class="text-[var(--ddt-text-muted)]">等待首个 5 秒采样...</div>
              </div>
            </div>
            <div v-else class="text-[var(--ddt-text-muted)]">暂无运行中账号会话</div>
          </div>
          <div v-else class="text-[10.5px] text-[var(--ddt-text-muted)]">正在拉取实时性能采样...</div>
        </div>
      </div>
    </section>

    <!-- 3.5 Local Read-Only Plugin API v1 -->
    <section
      v-if="!isMacOS"
      id="sec-plugin-api"
      class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] p-4 space-y-3"
    >
      <div class="flex items-start justify-between gap-3">
        <div class="min-w-0">
          <div class="flex items-center gap-2 flex-wrap">
            <h3 class="text-[12.5px] font-semibold text-[var(--ddt-text-primary)]">本地插件只读 API (v1)</h3>
            <span
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-medium border"
              :class="
                pluginAPI?.running
                  ? 'bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] border-[var(--ddt-success-border)]'
                  : 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-muted)] border-[var(--ddt-border)]'
              "
            >
              {{ pluginAPI?.running ? '运行中 · 仅本机只读' : '已关闭（默认）' }}
            </span>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
            向本机第三方小工具（多账号看板、角色资料卡、资产与秘境统计）开放受控只读 JSON 接口。仅监听 127.0.0.1，使用独立访问令牌，不含登录凭据、原始数据流或游戏控制能力。
          </p>
        </div>
        <label class="flex items-center gap-2 shrink-0 pt-0.5 cursor-pointer">
          <input
            type="checkbox"
            class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer disabled:opacity-50"
            :disabled="busyPluginAPIToggle"
            :checked="prefs?.plugin_api_enabled ?? false"
            @change="onTogglePluginAPI(($event.target as HTMLInputElement).checked)"
          />
        </label>
      </div>

      <div
        v-if="pluginAPI?.last_error"
        class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)] text-[11px]"
      >
        启动本地插件 API 失败：{{ pluginAPI.last_error }}
      </div>

      <div
        v-if="pluginAPI?.running"
        class="p-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] space-y-2 text-[11px]"
      >
        <div class="flex items-center justify-between gap-2">
          <span class="text-[var(--ddt-text-muted)]">监听地址</span>
          <span class="font-mono text-[var(--ddt-text-primary)] select-all">{{ pluginAPI.base_url }}/api/v1</span>
        </div>
        <div class="space-y-1">
          <div class="text-[var(--ddt-text-muted)]">发现文件（含本机只读 Bearer 令牌）</div>
          <div
            class="px-2 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] font-mono text-[10.5px] text-[var(--ddt-text-secondary)] break-all select-all"
          >
            {{ pluginAPI.discovery_path }}
          </div>
        </div>
        <div class="flex items-center flex-wrap gap-1.5 pt-1">
          <button
            type="button"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] border text-[11px] font-medium flex items-center gap-1 cursor-pointer transition"
            :class="
              copiedPluginPath
                ? 'bg-emerald-600 text-white border-emerald-600'
                : 'bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)]'
            "
            @click="onCopyPluginDiscoveryPath"
          >
            <Icon :name="copiedPluginPath ? 'check' : 'clipboard'" :size="11" />
            <span>{{ copiedPluginPath ? '已复制路径' : '复制发现路径' }}</span>
          </button>
          <button
            type="button"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
            @click="onOpenDataDir"
          >
            打开所在目录
          </button>
          <button
            type="button"
            :disabled="busyRotatePluginToken"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-warn-border)] bg-[var(--ddt-warn-bg)] hover:opacity-90 text-[11px] font-medium text-[var(--ddt-warn-text)] cursor-pointer disabled:opacity-50"
            title="立即作废当前插件令牌并生成新令牌，需外部插件重新读取 plugin_api.json"
            @click="onRotatePluginAPIToken"
          >
            {{ busyRotatePluginToken ? '重置中...' : '重置访问令牌' }}
          </button>
        </div>
      </div>
    </section>

    <!-- 4. Edition Runtime Footer Extension -->
    <component
      :is="edition.RuntimeFooterSection"
      v-if="edition.RuntimeFooterSection"
      :state="state"
      @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
    />

    <!-- Data Directory Migration Confirmation Modal -->
    <div
      v-if="dataDirInspect"
      class="fixed inset-0 z-40 bg-black/50 flex items-center justify-center p-4"
      @click.self="!busyDataDirMigrate && (dataDirInspect = null)"
    >
      <div
        class="w-full max-w-[460px] max-h-[calc(100vh-2rem)] flex flex-col overflow-hidden rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] shadow-xl p-4 text-[12px]"
      >
        <div class="flex items-center justify-between gap-2 pb-2.5 shrink-0">
          <h3 class="text-[13.5px] font-semibold text-[var(--ddt-text-primary)]">确认更改数据存储目录</h3>
          <button
            type="button"
            :disabled="busyDataDirMigrate"
            class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-subtle)] cursor-pointer disabled:opacity-40"
            @click="dataDirInspect = null"
          >
            <Icon name="close" :size="13" />
          </button>
        </div>

        <div class="flex-1 min-h-0 overflow-y-auto space-y-3 pr-0.5">
          <div class="space-y-1.5 p-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]">
            <div class="text-[10.5px] text-[var(--ddt-text-muted)]">当前目录</div>
            <div class="font-mono text-[11px] text-[var(--ddt-text-secondary)] break-all">{{ dataDirInspect.current_dir }}</div>
            <div class="text-[10.5px] text-[var(--ddt-text-muted)] pt-1">目标目录</div>
            <div class="font-mono text-[11px] text-[var(--ddt-text-primary)] font-medium break-all">{{ dataDirInspect.target_dir }}</div>
            <div v-if="dataDirInspect.auto_appended" class="text-[10.5px] text-[var(--ddt-accent)] pt-0.5">
              已自动追加专属子目录 <span class="font-mono">ddt-hub</span>，避免与其他文件混淆。
            </div>
            <div class="flex items-center justify-between text-[10.5px] text-[var(--ddt-text-muted)] pt-1 border-t border-[var(--ddt-border)]">
              <span>预计迁移体积：{{ formatBytesHuman(dataDirInspect.source_bytes) }}</span>
              <span v-if="dataDirInspect.target_free_bytes > 0">目标盘剩余：{{ formatBytesHuman(dataDirInspect.target_free_bytes) }}</span>
            </div>
          </div>

          <div
            v-if="(dataDirInspect.active_session_count || 0) > 0"
            class="px-2.5 py-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-warn-border)] bg-[var(--ddt-warn-bg)] text-[var(--ddt-warn-text)] text-[11px] leading-relaxed"
          >
            当前有 {{ dataDirInspect.active_session_count }} 个在线游戏账号。点击确认后将自动关闭全部账号进行迁移，完成后自动重新启动。
          </div>

          <div
            v-if="dataDirInspect.has_existing_data"
            class="p-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-info-border)] bg-[var(--ddt-info-bg)] space-y-2 text-[11px]"
          >
            <div class="font-medium text-[var(--ddt-info-text)]">
              目标目录中已存在 store.json
              <template v-if="dataDirInspect.existing_valid && dataDirInspect.existing_summary">
                （{{ dataDirInspect.existing_summary.account_count }} 个账号 · {{ dataDirInspect.existing_summary.group_count }} 个区服组）
              </template>
            </div>
            <div
              v-if="!dataDirInspect.existing_valid"
              class="text-[10.5px] text-[var(--ddt-warn-text)] leading-relaxed"
            >
              {{ dataDirInspect.existing_error || '目标目录中的 store.json 不是有效的 DDT Hub 账号库，不可直接切换，仅支持覆盖迁移。' }}
            </div>
            <label
              class="flex items-start gap-2 text-[var(--ddt-text-primary)]"
              :class="dataDirInspect.can_use_existing ? 'cursor-pointer' : 'opacity-50 cursor-not-allowed'"
            >
              <input
                v-model="dataDirAction"
                type="radio"
                value="use_existing"
                class="mt-0.5"
                :disabled="busyDataDirMigrate || !dataDirInspect.can_use_existing"
              />
              <span><strong>直接切换到目标目录</strong>（保留并使用目标目录里的已有账号和设置，不覆盖）</span>
            </label>
            <label
              class="flex items-start gap-2 text-[var(--ddt-text-primary)]"
              :class="dataDirInspect.can_overwrite_migrate ? 'cursor-pointer' : 'opacity-50 cursor-not-allowed'"
            >
              <input
                v-model="dataDirAction"
                type="radio"
                value="migrate"
                class="mt-0.5"
                :disabled="busyDataDirMigrate || !dataDirInspect.can_overwrite_migrate"
              />
              <span><strong>迁移当前数据并覆盖目标目录</strong>（用当前配置事务替换目标目录中的旧数据）</span>
            </label>
            <div
              v-if="dataDirInspect.space_error"
              class="text-[10.5px] text-[var(--ddt-warn-text)] leading-relaxed"
            >
              {{ dataDirInspect.space_error }}
            </div>
          </div>

          <label
            v-if="dataDirAction === 'migrate'"
            class="flex items-start gap-2 text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer leading-relaxed"
          >
            <input v-model="dataDirKeepOld" type="checkbox" class="mt-0.5" :disabled="busyDataDirMigrate" />
            <span>保留原目录中的旧文件作为备份（推荐：重启确认账号正常后，可在主界面或设置中一键安全清理旧数据释放空间；取消勾选则在迁移时立即清理已迁出的本程序文件）</span>
          </label>
        </div>

        <div class="flex items-center justify-end gap-2 pt-3 mt-2 border-t border-[var(--ddt-border)] shrink-0">
          <button
            type="button"
            :disabled="busyDataDirMigrate"
            class="px-3 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer disabled:opacity-40"
            @click="dataDirInspect = null"
          >
            取消
          </button>
          <button
            type="button"
            :disabled="
              busyDataDirMigrate ||
              (dataDirAction === 'use_existing' && !dataDirInspect.can_use_existing) ||
              (dataDirAction === 'migrate' && !dataDirInspect.can_overwrite_migrate)
            "
            class="px-3.5 py-1.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] font-medium cursor-pointer disabled:opacity-50"
            @click="onConfirmDataDirMigrate"
          >
            {{
              busyDataDirMigrate
                ? '正在准备重启迁移...'
                : dataDirAction === 'use_existing'
                  ? '确认切换并重启'
                  : '确认迁移并重启'
            }}
          </button>
        </div>
      </div>
    </div>

    <!-- Safe Old Data Directory Cleanup Confirmation Modal -->
    <DataDirCleanupModal
      :open="showOldDataCleanupModal"
      :notice="state?.post_migration_notice || null"
      @close="showOldDataCleanupModal = false"
      @notify="(msg, isErr) => emit('notify', msg, isErr)"
    />
  </div>
</template>
