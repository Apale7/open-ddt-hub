<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import { isLaunchpadLayout } from '../theme/engine'
import { STYLE_TAG_OPTIONS, buildAICustomThemePrompt, type PromptBaseMode } from '../theme/prompt'
import type { AppState, ThemeInfo } from '../types'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

const themeState = computed(() => props.state?.theme)
const prefs = computed(() => props.state?.preferences)
const builtinThemes = computed(() => (themeState.value?.themes || []).filter((t) => t.builtin))
const customThemes = computed(() => (themeState.value?.themes || []).filter((t) => !t.builtin))

// Local slider & scope state for smooth dragging
const localScope = ref<'global' | 'sidebar'>('global')
const localBlur = ref(0)
const localDim = ref(25)
const localOpacity = ref(86)
const wallpaperDims = ref<{ width: number; height: number } | null>(null)

watch(
  () => prefs.value,
  (p) => {
    if (!p) return
    localScope.value = p.theme_wallpaper_scope === 'sidebar' ? 'sidebar' : 'global'
    localBlur.value = p.theme_wallpaper_blur ?? 0
    localDim.value = p.theme_wallpaper_dim ?? 25
    localOpacity.value = p.theme_surface_opacity ?? 86
  },
  { immediate: true }
)

watch(
  () => themeState.value?.wallpaper?.version,
  () => {
    wallpaperDims.value = null
  }
)

// AI Prompt Builder state
const selectedStyleTags = ref<string[]>(['glass'])
const customStyleTags = ref<string[]>([])
const customStyleDraft = ref('')
const promptBaseMode = ref<PromptBaseMode>('dark')
const promptCustomModeNote = ref('')
const promptCustomRequest = ref('')
const showPromptPreview = ref(false)
const copiedPrompt = ref(false)
let copiedPromptTimer: number | undefined

// Single-file CSS Editor / Paste Import state
const showCSSEditor = ref(false)
const cssInputName = ref('')
const cssInputText = ref('')
const editingTargetID = ref('')
const busyImport = ref(false)
const busyWallpaper = ref(false)
const dragOverWallpaper = ref(false)
const dragOverCSS = ref(false)
const confirmDeleteID = ref('')
let confirmDeleteTimer: number | undefined

onBeforeUnmount(() => {
  window.clearTimeout(copiedPromptTimer)
  window.clearTimeout(confirmDeleteTimer)
})

const effectiveCustomStyles = computed(() => {
  const list = [...customStyleTags.value]
  const draft = customStyleDraft.value.trim()
  if (draft && !list.includes(draft)) {
    list.push(draft)
  }
  return list
})

const generatedPrompt = computed(() =>
  buildAICustomThemePrompt({
    stylePresets: selectedStyleTags.value,
    customStyles: effectiveCustomStyles.value,
    baseMode: promptBaseMode.value,
    customModeNote: promptCustomModeNote.value,
    hasWallpaper: Boolean(themeState.value?.wallpaper?.exists),
    wallpaperScope: localScope.value,
    customRequest: promptCustomRequest.value,
  })
)

function addCustomStyleTag() {
  const val = customStyleDraft.value.trim()
  if (!val) return
  if (!customStyleTags.value.includes(val)) {
    customStyleTags.value.push(val)
  }
  customStyleDraft.value = ''
}

function removeCustomStyleTag(tag: string) {
  customStyleTags.value = customStyleTags.value.filter((t) => t !== tag)
}

function toggleStyleTag(id: string) {
  const idx = selectedStyleTags.value.indexOf(id)
  if (idx >= 0) {
    selectedStyleTags.value.splice(idx, 1)
  } else {
    selectedStyleTags.value.push(id)
  }
}

async function copyText(text: string): Promise<boolean> {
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

async function onCopyAIPrompt() {
  const ok = await copyText(generatedPrompt.value)
  if (ok) {
    copiedPrompt.value = true
    window.clearTimeout(copiedPromptTimer)
    copiedPromptTimer = window.setTimeout(() => {
      copiedPrompt.value = false
    }, 2400)
    emit('notify', '已复制 AI 定制指令，粘贴到 DeepSeek / 豆包 / ChatGPT 即可生成')
  } else {
    showPromptPreview.value = true
    emit('notify', '自动复制受限，请在下方展开框中全选复制', true)
  }
}

async function onSelectTheme(t: ThemeInfo) {
  try {
    // Built-ins apply immediately; custom CSS themes enter 10s safety preview
    const preview = !t.builtin
    await api.selectTheme(t.id, preview)
    if (!preview) {
      emit('notify', `已切换主题：${t.name}`)
    } else {
      emit('notify', `正在主窗口预览「${t.name}」，请确认保留样式`)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onConfirmPreview() {
  try {
    await api.confirmThemePreview()
    emit('notify', '已保存当前主题样式')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onCancelPreview() {
  try {
    await api.cancelThemePreview()
    emit('notify', '已还原回原主题')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onResetLight() {
  try {
    await api.resetTheme()
    emit('notify', '已恢复默认浅色主题')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onReloadThemes() {
  try {
    await api.reloadThemes()
    emit('notify', '已重新扫描并刷新主题目录')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onOpenThemesDir() {
  try {
    await api.openThemesDir()
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onEditThemeSource(t: ThemeInfo) {
  try {
    const res = await api.getThemeSource(t.id)
    cssInputText.value = res.css
    if (t.builtin) {
      editingTargetID.value = ''
      cssInputName.value = `${t.name} 改版`
    } else {
      editingTargetID.value = t.id
      cssInputName.value = t.name
    }
    showCSSEditor.value = true
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onExportThemeSource(t: ThemeInfo) {
  try {
    const res = await api.getThemeSource(t.id)
    const blob = new Blob([res.css], { type: 'text/css;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = res.filename || 'theme.css'
    document.body.appendChild(a)
    a.click()
    document.body.removeChild(a)
    URL.revokeObjectURL(url)
    emit('notify', `已导出 ${res.filename}`)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onDeleteTheme(id: string) {
  if (confirmDeleteID.value !== id) {
    confirmDeleteID.value = id
    window.clearTimeout(confirmDeleteTimer)
    confirmDeleteTimer = window.setTimeout(() => {
      confirmDeleteID.value = ''
    }, 2500)
    return
  }
  confirmDeleteID.value = ''
  try {
    await api.deleteTheme(id)
    if (editingTargetID.value === id) {
      editingTargetID.value = ''
    }
    emit('notify', '已删除自定义主题')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function importRawCSSText(raw: string, nameHint: string, targetID = '') {
  if (!raw.trim()) {
    emit('notify', '请先粘贴 AI 生成的 CSS 代码或整段回复', true)
    return
  }
  busyImport.value = true
  try {
    const res = await api.importTheme({
      name: nameHint.trim(),
      text: raw,
      target_id: targetID,
      apply: true,
      preview: true,
    })
    editingTargetID.value = res.theme.id
    cssInputName.value = res.theme.name
    try {
      const src = await api.getThemeSource(res.theme.id)
      if (src?.css) {
        cssInputText.value = src.css
      }
    } catch {
      // Keep current textarea content if source fetch fails
    }
    emit('notify', `已导入「${res.theme.name}」并开启 10 秒预览，请在主窗口或上方确认保留`)
  } catch (e) {
    showCSSEditor.value = true
    emit('notify', (e as Error).message, true)
  } finally {
    busyImport.value = false
  }
}

async function onImportFromClipboard() {
  try {
    const text = await navigator.clipboard.readText()
    if (!text.trim()) {
      showCSSEditor.value = true
      emit('notify', '剪贴板为空，请复制 AI 回复后重试或直接粘贴到下方输入框', true)
      return
    }
    cssInputText.value = text
    await importRawCSSText(text, '', '')
  } catch {
    showCSSEditor.value = true
    emit('notify', '读取剪贴板受限，请直接按 Ctrl+V 粘贴到下方输入框中', true)
  }
}

async function onFillExampleCSS(baseID: 'light' | 'dark') {
  try {
    const res = await api.getThemeSource(baseID)
    cssInputText.value = res.css
    editingTargetID.value = ''
    if (!cssInputName.value.trim()) {
      cssInputName.value = baseID === 'dark' ? '深空暗夜 改版' : '经典浅灰 改版'
    }
    showCSSEditor.value = true
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onPickCSSFile() {
  busyImport.value = true
  try {
    const res = await api.pickThemeCSS()
    if (!res.cancelled && res.theme) {
      emit('notify', `已导入「${res.theme.name}」并开启 10 秒预览`)
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyImport.value = false
  }
}

async function onSubmitCSSEditor() {
  await importRawCSSText(cssInputText.value, cssInputName.value, editingTargetID.value)
}

async function onDropCSS(ev: DragEvent) {
  dragOverCSS.value = false
  const file = ev.dataTransfer?.files?.[0]
  if (!file) return
  if (!file.name.toLowerCase().endsWith('.css')) {
    emit('notify', '请拖入 .css 样式文件', true)
    return
  }
  const text = await file.text()
  cssInputText.value = text
  const hasMetaName = /^\s*(?:\/\*+|\*+)?\s*@name\s*[:：]?\s*\S+/im.test(text)
  const fallbackName = hasMetaName ? '' : file.name.replace(/\.css$/i, '')
  cssInputName.value = fallbackName
  editingTargetID.value = ''
  showCSSEditor.value = true
  await importRawCSSText(text, fallbackName, '')
}

// --- Wallpaper & Sliders ---
async function onPickWallpaper() {
  busyWallpaper.value = true
  try {
    const res = await api.pickWallpaper()
    if (!res.cancelled) {
      emit('notify', '壁纸已更新')
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyWallpaper.value = false
  }
}

async function onDropWallpaper(ev: DragEvent) {
  dragOverWallpaper.value = false
  const file = ev.dataTransfer?.files?.[0]
  if (!file) return
  busyWallpaper.value = true
  try {
    await api.uploadWallpaper(file)
    emit('notify', '壁纸已上传生效')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  } finally {
    busyWallpaper.value = false
  }
}

async function onClearWallpaper() {
  try {
    await api.clearWallpaper()
    emit('notify', '已清除自定义壁纸')
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function commitWallpaperTweaks() {
  try {
    await api.updatePreferences({
      theme_wallpaper_scope: localScope.value,
      theme_wallpaper_blur: Number(localBlur.value),
      theme_wallpaper_dim: Number(localDim.value),
      theme_surface_opacity: Number(localOpacity.value),
    })
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function onChangeWallpaperScope(scope: 'global' | 'sidebar') {
  if (localScope.value === scope) return
  localScope.value = scope
  try {
    await api.updatePreferences({ theme_wallpaper_scope: scope })
    emit(
      'notify',
      scope === 'sidebar'
        ? prefs.value?.home_layout === 'sidebar'
          ? '已切换为「仅侧边栏背景」（当前经典侧栏已实时显示）'
          : '已切换为「仅侧边栏背景」（侧栏视图下显示，网格启动台保持纯色清爽）'
        : '已切换为「全局背景」（启动台与侧边栏均显示壁纸）'
    )
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

function onWallpaperImgLoad(ev: Event) {
  const img = ev.target as HTMLImageElement | null
  if (img && img.naturalWidth > 0 && img.naturalHeight > 0) {
    wallpaperDims.value = { width: img.naturalWidth, height: img.naturalHeight }
  }
}

const wallpaperAspectHint = computed<{ text: string; warn: boolean } | null>(() => {
  if (!themeState.value?.wallpaper?.exists) return null
  if (!wallpaperDims.value) return null
  const { width, height } = wallpaperDims.value
  const ratio = width / height
  if (localScope.value === 'sidebar') {
    if (ratio > 1.15) {
      return {
        warn: true,
        text: `当前图片偏宽（${width}×${height}），在窄竖侧栏中为防变形会等比裁掉左右画面，换用竖图（9:16 / 1:2）构图更完整`,
      }
    }
    return {
      warn: false,
      text: `${width}×${height}（竖向比例适配良好），拖拽侧栏伸缩或折叠为 54px 时均等比裁切、绝不拉扁变形`,
    }
  }
  if (ratio < 0.85) {
    return {
      warn: true,
      text: `当前为竖屏图片（${width}×${height}），在宽屏启动台等比裁切会裁掉较多上下画面；如主要在游戏内查看建议改选「仅侧边栏背景」`,
    }
  }
  return {
    warn: false,
    text: `${width}×${height}（横向比例适配良好），窗口与侧栏伸缩时均按比例裁切、不会拉伸变形`,
  }
})

function formatFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}
</script>

<template>
  <div class="max-w-[500px] space-y-5">
    <div class="flex items-start justify-between gap-2">
      <div>
        <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">外观与主题定制</h2>
        <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
          切换官方主题、搭配本地壁纸毛玻璃，或让网页 AI 生成单文件 CSS 无限魔改界面
        </p>
      </div>
      <button
        type="button"
        class="px-2 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] flex items-center gap-1 shrink-0 cursor-pointer"
        title="紧急或快速恢复为默认浅色样式（全局快捷键 Ctrl+Alt+Shift+R）"
        @click="onResetLight"
      >
        <Icon name="undo" :size="11" />
        <span>恢复默认</span>
      </button>
    </div>

    <!-- Active Preview Confirmation Banner -->
    <div
      v-if="themeState?.previewing"
      class="p-3 rounded-[var(--ddt-radius-md)] border border-emerald-500/60 bg-[var(--ddt-success-bg)] text-[var(--ddt-success-text)] flex items-center justify-between gap-2"
    >
      <div class="text-[11px] min-w-0">
        <div class="font-semibold">正在试运行预览「{{ themeState.active_name }}」</div>
        <div class="opacity-85 mt-0.5">确认界面文字清晰且按钮可点击后，请点击右侧保留</div>
      </div>
      <div class="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] bg-emerald-600 hover:bg-emerald-700 text-white text-[11px] font-medium cursor-pointer"
          @click="onConfirmPreview"
        >
          保留样式
        </button>
        <button
          type="button"
          class="px-2 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] text-[var(--ddt-text-primary)] text-[11px] cursor-pointer"
          @click="onCancelPreview"
        >
          还原
        </button>
      </div>
    </div>

    <!-- 1. Built-in Baseline Themes + Custom Single-File CSS Themes -->
    <section id="sec-theme-gallery" class="space-y-2.5 pb-4 border-b border-[var(--ddt-border)]">
      <div class="flex items-center justify-between">
        <span class="font-medium text-[var(--ddt-text-primary)]">内置基准主题</span>
        <span class="text-[11px] text-[var(--ddt-text-muted)]">急救恢复快捷键：Ctrl+Alt+Shift+R</span>
      </div>

      <div class="grid grid-cols-2 gap-2">
        <button
          v-for="t in builtinThemes"
          :key="t.id"
          type="button"
          class="p-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
          :class="
            themeState?.active_id === t.id
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card)]'
          "
          @click="onSelectTheme(t)"
        >
          <div class="flex items-center justify-between gap-1.5">
            <div class="flex items-center gap-1.5 font-medium">
              <span
                class="w-3 h-3 rounded-full border shrink-0"
                :class="t.mode === 'dark' ? 'bg-[#121722] border-[#4b5563]' : 'bg-[#f3f3f3] border-[#bdbdbd]'"
              />
              <span>{{ t.name }}</span>
            </div>
            <Icon v-if="themeState?.active_id === t.id" name="check" :size="13" class="text-[var(--ddt-accent)]" />
          </div>
          <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">{{ t.description }}</div>
        </button>
      </div>

      <!-- Imported / Custom CSS Theme List -->
      <div class="pt-1 space-y-1.5">
        <div class="flex items-center justify-between text-[11px]">
          <span class="font-medium text-[var(--ddt-text-secondary)]">
            自定义单文件主题 ({{ customThemes.length }})
          </span>
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="text-[var(--ddt-accent)] hover:underline cursor-pointer"
              @click="onReloadThemes"
            >
              重新扫描
            </button>
            <button
              type="button"
              class="text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] cursor-pointer"
              @click="onOpenThemesDir"
            >
              打开目录
            </button>
          </div>
        </div>

        <div
          v-if="customThemes.length === 0"
          class="px-3 py-2 rounded-[var(--ddt-radius-sm)] border border-dashed border-[var(--ddt-border)] text-[11px] text-[var(--ddt-text-muted)]"
        >
          暂无导入的自定义 CSS 主题，可使用下方「AI 定制工作台」生成并一键导入。
        </div>

        <div v-else class="space-y-1.5">
          <div
            v-for="ct in customThemes"
            :key="ct.id"
            class="px-2.5 py-2 rounded-[var(--ddt-radius-sm)] border flex items-center justify-between gap-2 transition"
            :class="
              themeState?.active_id === ct.id
                ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)]'
                : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)]'
            "
          >
            <div class="min-w-0 flex-1 cursor-pointer" @click="onSelectTheme(ct)">
              <div class="flex items-center gap-1.5">
                <span class="font-medium text-[var(--ddt-text-primary)] truncate">{{ ct.name }}</span>
                <span
                  class="px-1 py-[1px] rounded-[var(--ddt-radius-sm)] text-[9.5px] border shrink-0"
                  :class="
                    ct.mode === 'dark'
                      ? 'bg-slate-800 text-slate-200 border-slate-600'
                      : 'bg-[var(--ddt-bg-card)] text-[var(--ddt-text-secondary)] border-[var(--ddt-border)]'
                  "
                >
                  {{ ct.mode === 'dark' ? '深色' : '浅色' }}
                </span>
                <span v-if="ct.author" class="text-[10px] text-[var(--ddt-text-muted)] truncate">
                  by {{ ct.author }}
                </span>
              </div>
              <div v-if="ct.description" class="text-[10.5px] text-[var(--ddt-text-muted)] truncate mt-0.5">
                {{ ct.description }}
              </div>
            </div>

            <div class="flex items-center gap-1 shrink-0">
              <button
                v-if="themeState?.active_id !== ct.id"
                type="button"
                class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] cursor-pointer"
                @click="onSelectTheme(ct)"
              >
                启用
              </button>
              <button
                type="button"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                title="在下方编辑器查看或微调 CSS"
                @click="onEditThemeSource(ct)"
              >
                改代码
              </button>
              <button
                type="button"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
                title="导出为单文件 .css 分享"
                @click="onExportThemeSource(ct)"
              >
                导出
              </button>
              <button
                type="button"
                class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer"
                :class="
                  confirmDeleteID === ct.id
                    ? 'bg-red-600 border-red-600 text-white'
                    : 'border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]'
                "
                @click="onDeleteTheme(ct.id)"
              >
                {{ confirmDeleteID === ct.id ? '确认删' : '删除' }}
              </button>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- 2. Background Wallpaper & Frosted Glass Controls -->
    <section
      class="space-y-3 pb-4 border-b border-[var(--ddt-border)]"
      @dragover.prevent="dragOverWallpaper = true"
      @dragleave.prevent="dragOverWallpaper = false"
      @drop.prevent="onDropWallpaper"
    >
      <div class="flex items-start justify-between gap-2">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">自定义背景图片与毛玻璃透明度</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
            支持 PNG / JPG / WEBP / GIF（可拖拽图片到此区域），始终按原图比例裁切铺满、侧栏伸缩不变形
          </div>
        </div>
      </div>

      <!-- Wallpaper Scope Toggle: Global vs Sidebar-Only -->
      <div class="grid grid-cols-2 gap-2">
        <button
          type="button"
          class="p-2 rounded-[var(--ddt-radius-sm)] border text-left transition cursor-pointer"
          :class="
            localScope === 'global'
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card)]'
          "
          @click="onChangeWallpaperScope('global')"
        >
          <div class="flex items-center justify-between text-[11.5px] font-medium">
            <span>全局背景图</span>
            <Icon v-if="localScope === 'global'" name="check" :size="12" class="text-[var(--ddt-accent)]" />
          </div>
          <div class="text-[10.5px] opacity-80 mt-0.5">启动台 + 侧边栏通用 · 推荐横图 (16:9，≥1600×900)</div>
        </button>

        <button
          type="button"
          class="p-2 rounded-[var(--ddt-radius-sm)] border text-left transition cursor-pointer"
          :class="
            localScope === 'sidebar'
              ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
              : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-card)]'
          "
          @click="onChangeWallpaperScope('sidebar')"
        >
          <div class="flex items-center justify-between text-[11.5px] font-medium">
            <span>仅侧边栏背景图</span>
            <Icon v-if="localScope === 'sidebar'" name="check" :size="12" class="text-[var(--ddt-accent)]" />
          </div>
          <div class="text-[10.5px] opacity-80 mt-0.5">网格启动台保持纯色，侧栏视图显示 · 推荐竖图 (9:16 / 1:2)</div>
        </button>
      </div>

      <img
        v-if="themeState?.wallpaper?.exists"
        :src="`/api/theme/wallpaper?v=${themeState.wallpaper.version}`"
        alt=""
        class="hidden"
        @load="onWallpaperImgLoad"
      />

      <div
        class="p-2.5 rounded-[var(--ddt-radius-md)] border flex items-center justify-between gap-2 transition"
        :class="
          dragOverWallpaper
            ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)]'
            : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)]'
        "
      >
        <div class="flex items-center gap-2.5 min-w-0">
          <div
            v-if="themeState?.wallpaper?.exists"
            class="relative rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] overflow-hidden shrink-0"
            :class="localScope === 'sidebar' ? 'w-7 h-11' : 'w-14 h-9'"
          >
            <div
              class="absolute inset-0 bg-cover bg-center"
              :style="{
                backgroundImage: `url('/api/theme/wallpaper?v=${themeState.wallpaper.version}')`,
                filter: `blur(${Math.min(6, Math.round(localBlur / 2))}px)`,
                transform: 'scale(1.1)',
              }"
            />
            <div
              class="absolute inset-0"
              :style="{ background: `rgba(var(--ddt-wallpaper-scrim-rgb, 0, 0, 0), ${(localDim / 100).toFixed(2)})` }"
            />
          </div>
          <div
            v-else
            class="rounded-[var(--ddt-radius-sm)] border border-dashed border-[var(--ddt-border-strong)] flex items-center justify-center text-[var(--ddt-text-muted)] shrink-0"
            :class="localScope === 'sidebar' ? 'w-7 h-11' : 'w-14 h-9'"
          >
            <Icon name="image" :size="15" />
          </div>
          <div class="min-w-0">
            <div class="text-[12px] font-medium text-[var(--ddt-text-primary)] truncate">
              {{
                themeState?.wallpaper?.exists
                  ? `已启用${localScope === 'sidebar' ? '侧边栏' : '全局'}壁纸 (${formatFileSize(themeState.wallpaper.size)})`
                  : `未设置自定义壁纸（${localScope === 'sidebar' ? '建议准备竖屏 9:16 或 1:2 图片' : '建议准备横屏 16:9 图片'}）`
              }}
            </div>
            <div class="text-[10.5px] text-[var(--ddt-text-muted)] truncate">
              {{
                themeState?.wallpaper?.exists
                  ? localScope === 'sidebar'
                    ? !isLaunchpadLayout(state)
                      ? '当前侧边栏已生效，调整下方滑块可实时微调模糊度与通透度'
                      : '当前在网格启动台不展示，切到左侧边栏后自动透出'
                    : '调整下方滑块可实时微调背景模糊度、遮罩与面板通透度'
                  : '点击右侧选图，或直接把本地图片文件拖进此框'
              }}
            </div>
          </div>
        </div>

        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            :disabled="busyWallpaper"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] disabled:opacity-50 cursor-pointer"
            @click="onPickWallpaper"
          >
            {{ busyWallpaper ? '处理中...' : themeState?.wallpaper?.exists ? '更换壁纸' : '选择图片...' }}
          </button>
          <button
            v-if="themeState?.wallpaper?.exists"
            type="button"
            class="px-2 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] text-[11px] cursor-pointer"
            @click="onClearWallpaper"
          >
            清除
          </button>
        </div>
      </div>

      <div
        v-if="wallpaperAspectHint"
        class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] border text-[10.5px]"
        :class="
          wallpaperAspectHint.warn
            ? 'bg-[var(--ddt-warn-bg)] border-[var(--ddt-warn-border)] text-[var(--ddt-warn-text)]'
            : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-muted)]'
        "
      >
        {{ wallpaperAspectHint.text }}
      </div>

      <div v-if="themeState?.wallpaper?.exists" class="grid grid-cols-3 gap-3 pt-0.5">
        <div class="space-y-1">
          <div class="flex items-center justify-between text-[11px]">
            <span class="text-[var(--ddt-text-secondary)]">背景模糊</span>
            <span class="font-mono text-[var(--ddt-accent)]">{{ localBlur }}px</span>
          </div>
          <input
            v-model.number="localBlur"
            type="range"
            min="0"
            max="24"
            step="1"
            class="w-full accent-[var(--ddt-accent)] cursor-pointer"
            @change="commitWallpaperTweaks"
          />
        </div>

        <div class="space-y-1">
          <div class="flex items-center justify-between text-[11px]">
            <span class="text-[var(--ddt-text-secondary)]">{{ themeState?.active_mode === 'dark' ? '暗角遮罩' : '柔光遮罩' }}</span>
            <span class="font-mono text-[var(--ddt-accent)]">{{ localDim }}%</span>
          </div>
          <input
            v-model.number="localDim"
            type="range"
            min="0"
            max="85"
            step="5"
            class="w-full accent-[var(--ddt-accent)] cursor-pointer"
            @change="commitWallpaperTweaks"
          />
        </div>

        <div class="space-y-1">
          <div class="flex items-center justify-between text-[11px]">
            <span class="text-[var(--ddt-text-secondary)]">卡片不透明度</span>
            <span class="font-mono text-[var(--ddt-accent)]">{{ localOpacity }}%</span>
          </div>
          <input
            v-model.number="localOpacity"
            type="range"
            min="35"
            max="100"
            step="2"
            class="w-full accent-[var(--ddt-accent)] cursor-pointer"
            @change="commitWallpaperTweaks"
          />
        </div>
      </div>
    </section>

    <!-- 3. AI Single-File CSS Theme Generator & Importer -->
    <section
      id="sec-theme-ai"
      class="space-y-3"
      @dragover.prevent="dragOverCSS = true"
      @dragleave.prevent="dragOverCSS = false"
      @drop.prevent="onDropCSS"
    >
      <div class="flex items-center justify-between">
        <div>
          <div class="font-medium text-[var(--ddt-text-primary)]">AI 定制主题工作台（单文件 CSS）</div>
          <div class="text-[11px] text-[var(--ddt-text-muted)]">
            免 API Key：复制定制指令发给免费网页 AI（DeepSeek / 豆包 / Kimi / ChatGPT），整段复制回来即可导入
          </div>
        </div>
      </div>

      <!-- Step 1: Describe preferences -->
      <div class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5">
        <div class="flex items-center justify-between gap-2">
          <div>
            <span class="text-[11px] font-medium text-[var(--ddt-text-secondary)]">1. 选择想要的风格与明暗基调</span>
            <div class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5">预设标签仅为快捷灵感（可全不选），支持下方任意自定义风格词与基调</div>
          </div>
          <div class="flex items-center gap-1 text-[11px] shrink-0">
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border cursor-pointer transition"
              :class="
                promptBaseMode === 'dark'
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                  : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)]'
              "
              @click="promptBaseMode = 'dark'"
            >
              深色系
            </button>
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border cursor-pointer transition"
              :class="
                promptBaseMode === 'light'
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                  : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)]'
              "
              @click="promptBaseMode = 'light'"
            >
              浅色系
            </button>
            <button
              type="button"
              class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border cursor-pointer transition"
              :class="
                promptBaseMode === 'custom'
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                  : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)]'
              "
              @click="promptBaseMode = 'custom'"
            >
              自定义/不限
            </button>
          </div>
        </div>

        <input
          v-if="promptBaseMode === 'custom'"
          v-model="promptCustomModeNote"
          type="text"
          placeholder="自定义明暗说明（选填）：例如“暗色侧边栏配浅灰卡片”、“莫兰迪中灰护眼”，留空则由 AI 自由决定"
          class="w-full px-2.5 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11.5px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
        />

        <div class="flex flex-wrap gap-1.5">
          <button
            v-for="tag in STYLE_TAG_OPTIONS"
            :key="tag.id"
            type="button"
            class="px-2 py-1 rounded-[var(--ddt-radius-sm)] border text-[11px] cursor-pointer transition"
            :class="
              selectedStyleTags.includes(tag.id)
                ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-medium'
                : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:border-[var(--ddt-border-strong)]'
            "
            :title="tag.hint"
            @click="toggleStyleTag(tag.id)"
          >
            {{ tag.label }}
          </button>
          <span
            v-for="ctag in customStyleTags"
            :key="`custom-${ctag}`"
            class="px-2 py-1 rounded-[var(--ddt-radius-sm)] border bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] text-[11px] font-medium inline-flex items-center gap-1"
          >
            <span>{{ ctag }}</span>
            <button
              type="button"
              class="opacity-70 hover:opacity-100 cursor-pointer leading-none"
              title="移除该自定义风格"
              @click="removeCustomStyleTag(ctag)"
            >
              ×
            </button>
          </span>
        </div>

        <div class="flex items-center gap-1.5">
          <input
            v-model="customStyleDraft"
            type="text"
            placeholder="+ 自定义风格词（如：水墨国风、苹果液态玻璃、WinXP怀旧、蒸汽波...）"
            class="flex-1 px-2.5 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11.5px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
            @keydown.enter.prevent="addCustomStyleTag"
          />
          <button
            type="button"
            :disabled="!customStyleDraft.trim()"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] disabled:opacity-45 cursor-pointer shrink-0"
            @click="addCustomStyleTag"
          >
            + 添加标签
          </button>
        </div>

        <input
          v-model="promptCustomRequest"
          type="text"
          placeholder="补充你的想法（选填）：例如“黑金配色，卡片圆角大一点，悬浮发光，出手提醒要金色呼吸边框”"
          class="w-full px-2.5 py-1.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[12px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
        />

        <!-- Step 2 & 3 Action Row -->
        <div class="flex items-center flex-wrap gap-1.5 pt-0.5">
          <button
            type="button"
            class="px-3 py-1.5 rounded-[var(--ddt-radius-sm)] text-[11px] font-medium flex items-center gap-1.5 cursor-pointer transition"
            :class="
              copiedPrompt
                ? 'bg-emerald-600 text-white'
                : 'bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)]'
            "
            @click="onCopyAIPrompt"
          >
            <Icon :name="copiedPrompt ? 'check' : 'clipboard'" :size="12" />
            <span>{{ copiedPrompt ? '已复制指令，去问 AI 吧' : '2. 一键复制 AI 定制指令' }}</span>
          </button>

          <button
            type="button"
            :disabled="busyImport"
            class="px-3 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)] hover:bg-[var(--ddt-bg-active)] text-[var(--ddt-text-on-active)] text-[11px] font-medium flex items-center gap-1 cursor-pointer disabled:opacity-50 transition"
            title="整段复制 AI 回复（含中文解释和 ```css 代码块）后直接点击即可自动提取并预览"
            @click="onImportFromClipboard"
          >
            <Icon name="import" :size="12" />
            <span>{{ busyImport ? '解析中...' : '3. 从剪贴板导入预览' }}</span>
          </button>

          <button
            type="button"
            :disabled="busyImport"
            class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] text-[11px] cursor-pointer"
            @click="onPickCSSFile"
          >
            导入 .css 文件...
          </button>

          <button
            type="button"
            class="ml-auto px-2 py-1 text-[11px] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-accent)] cursor-pointer"
            @click="showPromptPreview = !showPromptPreview"
          >
            {{ showPromptPreview ? '收起指令' : '查看指令' }}
          </button>
          <button
            type="button"
            class="px-2 py-1 text-[11px] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-accent)] cursor-pointer"
            @click="showCSSEditor = !showCSSEditor"
          >
            {{ showCSSEditor ? '收起编辑器' : '手动粘贴 / 编辑 CSS' }}
          </button>
        </div>

        <pre
          v-if="showPromptPreview"
          class="max-h-[160px] overflow-y-auto thin-scroll p-2.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] rounded-[var(--ddt-radius-sm)] font-mono text-[10.5px] leading-relaxed text-[var(--ddt-text-secondary)] whitespace-pre-wrap select-all"
        >{{ generatedPrompt }}</pre>
      </div>

      <!-- Manual CSS Paste / Code Editor -->
      <div
        v-if="showCSSEditor"
        class="p-3 rounded-[var(--ddt-radius-md)] border space-y-2 transition"
        :class="
          dragOverCSS
            ? 'border-[var(--ddt-accent)] bg-[var(--ddt-accent-soft)]'
            : 'border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)]'
        "
      >
        <div class="flex items-center gap-2">
          <label class="text-[11px] font-medium text-[var(--ddt-text-secondary)] shrink-0">主题名称</label>
          <input
            v-model="cssInputName"
            type="text"
            placeholder="留空则读取下方 CSS 内的 @name；填写并在右下角点保存即生效"
            class="flex-1 px-2.5 py-1 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] text-[11.5px] text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] focus:outline-none focus:border-[var(--ddt-accent)]"
          />
        </div>

        <div class="flex items-center justify-between gap-2 pt-0.5">
          <span class="text-[11px] text-[var(--ddt-text-muted)]">CSS 样式代码（支持直接粘贴整段 AI 回复或拖入 .css 文件）</span>
          <div class="flex items-center gap-1 shrink-0 text-[10.5px]">
            <span class="text-[var(--ddt-text-muted)]">手写参考：</span>
            <button
              type="button"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
              title="可选：将官方「经典浅灰」完整 CSS 填入下方文本框供手写微调参考（不会直接切换主题）"
              @click="onFillExampleCSS('light')"
            >
              浅灰示例
            </button>
            <button
              type="button"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-secondary)] cursor-pointer"
              title="可选：将官方「深空暗夜」完整 CSS 填入下方文本框供手写微调参考（不会直接切换主题）"
              @click="onFillExampleCSS('dark')"
            >
              暗夜示例
            </button>
            <button
              v-if="cssInputText.trim()"
              type="button"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-danger-bg)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-danger-text)] cursor-pointer"
              @click="cssInputText = ''"
            >
              清空
            </button>
          </div>
        </div>

        <textarea
          v-model="cssInputText"
          rows="8"
          placeholder="可直接整段粘贴 AI 的 Markdown 回复（含 ```css 代码块）或纯 CSS 代码，也支持将 .css 文件拖入此处..."
          class="w-full p-2.5 bg-[var(--ddt-bg-card)] border border-[var(--ddt-border-strong)] rounded-[var(--ddt-radius-sm)] font-mono text-[11px] leading-relaxed text-[var(--ddt-text-primary)] placeholder:text-[var(--ddt-text-muted)] resize-y focus:outline-none focus:border-[var(--ddt-accent)]"
        />

        <div class="flex items-center justify-between gap-2">
          <span class="text-[10.5px] text-[var(--ddt-text-muted)]">
            {{ editingTargetID ? '保存将更新当前编辑的主题并开启 10 秒预览' : '支持自动剥离外链与拦截截断语法，预览 10 秒未确认自动回滚' }}
          </span>
          <div class="flex items-center gap-1.5 shrink-0">
            <button
              v-if="editingTargetID"
              type="button"
              class="px-2 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[11px] text-[var(--ddt-text-secondary)] cursor-pointer"
              @click="editingTargetID = ''; cssInputName = ''"
            >
              另存新主题
            </button>
            <button
              type="button"
              :disabled="busyImport || !cssInputText.trim()"
              class="px-3 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium disabled:opacity-50 cursor-pointer"
              @click="onSubmitCSSEditor"
            >
              {{ busyImport ? '校验中...' : editingTargetID ? '保存并预览' : '解析并预览' }}
            </button>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>
