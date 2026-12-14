<script setup lang="ts">
import { computed, ref } from 'vue'
import Icon from './Icon.vue'
import { api } from '../api'
import type { AppState, PowerMethodConfig, Preferences } from '../types'
import {
  BUILTIN_POWER_METHOD_BY_ID,
  createCustomPowerMethodId,
  formatPowerCell,
  isSameAsFactoryPowerMethod,
  normalizePowerArray,
  parseBulkPowersText,
  parsePowerCellInput,
  resolveCoreDefaultMethodIds,
  resolvePowerCatalog,
  toPowerMethodConfig,
  type ResolvedPowerMethod,
} from '../utils/powerTable'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
}>()

const prefs = computed(() => props.state?.preferences)
const catalog = computed(() => resolvePowerCatalog(prefs.value))
const visibleMethods = computed(() => catalog.value.visibleMethods)
const hiddenBuiltins = computed(() => catalog.value.hiddenBuiltins)
const selectedIdSet = computed(() => new Set(prefs.value?.power_table_methods ?? resolveCoreDefaultMethodIds(prefs.value)))

const pendingDeleteCustomId = ref('')
const busySaving = ref(false)

// Editor modal state
const editorOpen = ref(false)
const editorMode = ref<'create' | 'edit-builtin' | 'edit-custom'>('create')
const editorTargetId = ref('')
const editorLabel = ref('')
const editorWindNote = ref('')
const editorCells = ref<string[]>(Array.from({ length: 20 }, () => ''))
const editorError = ref('')
const bulkPasteOpen = ref(false)
const bulkPasteText = ref('')
const templateSourceId = ref('')

const DISTS_1_10 = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
const DISTS_11_20 = [11, 12, 13, 14, 15, 16, 17, 18, 19, 20]

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

function toggleSelectedMethod(id: string) {
  const cur = new Set(selectedIdSet.value)
  if (cur.has(id)) {
    cur.delete(id)
  } else {
    cur.add(id)
  }
  const ordered = visibleMethods.value.filter((m) => cur.has(m.id)).map((m) => m.id)
  void patchPref({ power_table_methods: ordered })
}

function selectCoreDefaults() {
  void patchPref({ power_table_methods: resolveCoreDefaultMethodIds(prefs.value) })
}

function selectAllVisible() {
  void patchPref({ power_table_methods: visibleMethods.value.map((m) => m.id) })
}

function summarizePowers(m: ResolvedPowerMethod): string {
  const picks = [1, 5, 10, 15, 20]
    .map((d) => {
      const v = m.powers[d - 1]
      return v === null || v === undefined ? null : `${d}距:${v}`
    })
    .filter(Boolean)
  return picks.length > 0 ? picks.join(' · ') : '未填写力度数值'
}

function openCreateEditor() {
  editorMode.value = 'create'
  editorTargetId.value = ''
  editorLabel.value = ''
  editorWindNote.value = ''
  editorCells.value = Array.from({ length: 20 }, () => '')
  editorError.value = ''
  bulkPasteOpen.value = false
  bulkPasteText.value = ''
  templateSourceId.value = ''
  editorOpen.value = true
}

function openEditEditor(m: ResolvedPowerMethod) {
  editorMode.value = m.isBuiltin ? 'edit-builtin' : 'edit-custom'
  editorTargetId.value = m.id
  editorLabel.value = m.label
  editorWindNote.value = m.windNote
  editorCells.value = m.powers.map((v) => (v === null || v === undefined ? '' : String(v)))
  editorError.value = ''
  bulkPasteOpen.value = false
  bulkPasteText.value = ''
  templateSourceId.value = ''
  editorOpen.value = true
}

function closeEditor() {
  if (busySaving.value) return
  editorOpen.value = false
  editorError.value = ''
}

function onApplyTemplateFromExisting(sourceId: string) {
  templateSourceId.value = sourceId
  if (!sourceId) return
  const src = catalog.value.byId.get(sourceId)
  if (!src) return
  if (!editorLabel.value.trim()) {
    editorLabel.value = `${src.label}改`.slice(0, 12)
  }
  editorWindNote.value = src.windNote
  editorCells.value = src.powers.map((v) => (v === null || v === undefined ? '' : String(v)))
  editorError.value = ''
}

function onApplyBulkPaste() {
  const res = parseBulkPowersText(bulkPasteText.value)
  if ('error' in res) {
    editorError.value = res.error
    return
  }
  editorCells.value = res.powers.map((v) => (v === null ? '' : String(v)))
  editorError.value = ''
  bulkPasteOpen.value = false
  emit('notify', `已填入前 ${res.count} 距力度数值`)
}

function onFillFactoryInEditor() {
  if (editorMode.value !== 'edit-builtin') return
  const factory = BUILTIN_POWER_METHOD_BY_ID.get(editorTargetId.value)
  if (!factory) return
  editorLabel.value = factory.label
  editorWindNote.value = factory.windNote
  editorCells.value = factory.powers.map((v) => (v === null || v === undefined ? '' : String(v)))
  editorError.value = ''
}

async function onSaveEditor() {
  if (busySaving.value) return
  const label = editorLabel.value.trim()
  if (!label) {
    editorError.value = '请填写打法名称（如 65°、变角50°、半抛微调）'
    return
  }
  if ([...label].length > 12) {
    editorError.value = '打法名称最多 12 个字符'
    return
  }
  const windNote = editorWindNote.value.trim()
  if ([...windNote].length > 24) {
    editorError.value = '风力变角备注最多 24 个字符'
    return
  }

  const parsedPowers: Array<number | null> = []
  let hasAnyValue = false
  for (let i = 0; i < 20; i++) {
    const parsed = parsePowerCellInput(editorCells.value[i] || '')
    if (parsed === 'invalid') {
      editorError.value = `第 ${i + 1} 距数值无效：请输入 0–100 之间的数字，或留空表示不适用`
      return
    }
    if (parsed !== null) hasAnyValue = true
    parsedPowers.push(parsed)
  }
  if (!hasAnyValue) {
    editorError.value = '请至少填写 1 个距离的力度数值'
    return
  }

  editorError.value = ''
  busySaving.value = true
  try {
    if (editorMode.value === 'edit-builtin') {
      const id = editorTargetId.value
      const factory = BUILTIN_POWER_METHOD_BY_ID.get(id)
      const nextOverrides: Record<string, PowerMethodConfig> = { ...(prefs.value?.power_table_overrides || {}) }
      if (factory && isSameAsFactoryPowerMethod({ label, windNote, powers: parsedPowers }, factory)) {
        delete nextOverrides[id]
        await api.updatePreferences({ power_table_overrides: nextOverrides })
        emit('notify', `「${label}」与出厂默认一致，已还原默认配置`)
      } else {
        nextOverrides[id] = toPowerMethodConfig({ id, label, windNote, powers: parsedPowers })
        await api.updatePreferences({ power_table_overrides: nextOverrides })
        emit('notify', `已保存对内置力度表「${label}」的修改`)
      }
    } else if (editorMode.value === 'edit-custom') {
      const id = editorTargetId.value
      const existing = prefs.value?.power_table_custom_methods || []
      const nextCustom = existing.map((item) =>
        item.id === id ? toPowerMethodConfig({ id, label, windNote, powers: parsedPowers }) : item
      )
      await api.updatePreferences({ power_table_custom_methods: nextCustom })
      emit('notify', `已更新自定义力度表「${label}」`)
    } else {
      const existing = prefs.value?.power_table_custom_methods || []
      if (existing.length >= 30) {
        editorError.value = '最多支持创建 30 个自定义力度表'
        return
      }
      const newId = createCustomPowerMethodId(existing.map((c) => c.id))
      const created = toPowerMethodConfig({ id: newId, label, windNote, powers: parsedPowers })
      const nextCustom = [...existing, created]
      const nextSelected = [...Array.from(selectedIdSet.value), newId]
      await api.updatePreferences({
        power_table_custom_methods: nextCustom,
        power_table_methods: nextSelected,
      })
      emit('notify', `已新增自定义力度表「${label}」并自动勾选展示`)
    }
    editorOpen.value = false
  } catch (e) {
    editorError.value = (e as Error).message
  } finally {
    busySaving.value = false
  }
}

async function onResetBuiltinOverride(m: ResolvedPowerMethod) {
  if (!m.isBuiltin || !m.isModified) return
  const nextOverrides: Record<string, PowerMethodConfig> = { ...(prefs.value?.power_table_overrides || {}) }
  delete nextOverrides[m.id]
  await patchPref({ power_table_overrides: nextOverrides }, `已将「${m.factory?.label || m.label}」还原为出厂数值`)
}

async function onHideBuiltin(m: ResolvedPowerMethod) {
  if (!m.isBuiltin) return
  const curHidden = new Set(prefs.value?.power_table_hidden_builtins || [])
  curHidden.add(m.id)
  const nextSelected = Array.from(selectedIdSet.value).filter((id) => id !== m.id)
  await patchPref(
    {
      power_table_hidden_builtins: Array.from(curHidden),
      power_table_methods: nextSelected,
    },
    `已隐藏内置力度表「${m.label}」，可在下方随时恢复`
  )
}

async function onRestoreBuiltin(m: ResolvedPowerMethod) {
  const nextHidden = (prefs.value?.power_table_hidden_builtins || []).filter((id) => id !== m.id)
  const nextSelected = Array.from(new Set([...Array.from(selectedIdSet.value), m.id]))
  await patchPref(
    {
      power_table_hidden_builtins: nextHidden,
      power_table_methods: nextSelected,
    },
    `已恢复内置力度表「${m.label}」`
  )
}

async function onRestoreAllBuiltins() {
  if (hiddenBuiltins.value.length === 0) return
  await patchPref(
    {
      power_table_hidden_builtins: [],
    },
    `已恢复全部 ${hiddenBuiltins.value.length} 个已隐藏内置力度表`
  )
}

async function onDeleteCustomMethod(m: ResolvedPowerMethod) {
  const nextCustom = (prefs.value?.power_table_custom_methods || []).filter((c) => c.id !== m.id)
  const nextSelected = Array.from(selectedIdSet.value).filter((id) => id !== m.id)
  pendingDeleteCustomId.value = ''
  await patchPref(
    {
      power_table_custom_methods: nextCustom,
      power_table_methods: nextSelected,
    },
    `已删除自定义力度表「${m.label}」`
  )
}

function previewFactoryCell(idx: number): string {
  const factory = BUILTIN_POWER_METHOD_BY_ID.get(editorTargetId.value)
  if (!factory) return ''
  return formatPowerCell(factory.powers[idx])
}

const normalizedDraftCount = computed(() => {
  const vals = editorCells.value.map((c) => {
    const p = parsePowerCellInput(c)
    return p === 'invalid' ? null : p
  })
  return normalizePowerArray(vals).filter((v) => v !== null).length
})
</script>

<template>
  <section id="sec-power-table" class="space-y-3.5 pt-4 border-t border-[var(--ddt-border)]">
    <!-- Master Toggle -->
    <div class="flex items-center justify-between">
      <div>
        <div class="font-medium text-[var(--ddt-text-primary)]">平地力度速查表（1–20 距常用打法）</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)]">
          支持「底部贴靠栏」与「独立置顶浮窗」双模式，并支持直接修改内置表、新增自定义表或隐藏内置表
        </div>
      </div>
      <input
        type="checkbox"
        class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
        :checked="prefs?.power_table_enabled ?? false"
        @change="patchPref({ power_table_enabled: ($event.target as HTMLInputElement).checked })"
      />
    </div>

    <!-- Dock vs Float Mode -->
    <div class="grid grid-cols-2 gap-2">
      <button
        type="button"
        class="py-1.5 px-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
        :class="
          (prefs?.power_table_mode || 'dock') === 'dock'
            ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
            : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
        "
        @click="patchPref({ power_table_mode: 'dock' })"
      >
        <div class="text-[12px]">底部贴靠栏</div>
        <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">固定在游戏画面正下方，1–20 距横向一字排开</div>
      </button>

      <button
        type="button"
        class="py-1.5 px-2.5 rounded-[var(--ddt-radius-md)] border text-left transition cursor-pointer"
        :class="
          prefs?.power_table_mode === 'float'
            ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] font-semibold'
            : 'bg-[var(--ddt-bg-subtle)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card)]'
        "
        @click="patchPref({ power_table_mode: 'float' })"
      >
        <div class="text-[12px]">独立置顶浮窗</div>
        <div class="text-[10px] text-[var(--ddt-text-muted)] font-normal">可自由拖放至屏幕角落或副屏常驻</div>
      </button>
    </div>

    <!-- Power Table List & Customization Manager -->
    <div class="space-y-2">
      <div class="flex items-center justify-between gap-2 flex-wrap">
        <div class="flex items-center gap-2 text-[11.5px]">
          <span class="font-medium text-[var(--ddt-text-primary)]">力度表管理与勾选展示</span>
          <span class="text-[10.5px] text-[var(--ddt-text-muted)]">
            已勾选 {{ selectedIdSet.size }} / {{ visibleMethods.length }}
          </span>
        </div>

        <div class="flex items-center gap-2 text-[11px]">
          <button
            type="button"
            class="text-[var(--ddt-accent)] hover:underline cursor-pointer"
            @click="selectCoreDefaults"
          >
            常用6种
          </button>
          <span class="text-[var(--ddt-border-strong)]">|</span>
          <button
            type="button"
            class="text-[var(--ddt-accent)] hover:underline cursor-pointer"
            @click="selectAllVisible"
          >
            全选
          </button>
          <button
            type="button"
            class="h-[24px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium flex items-center gap-1 cursor-pointer transition"
            @click="openCreateEditor"
          >
            <Icon name="plus" :size="11" />
            <span>新增力度表</span>
          </button>
        </div>
      </div>

      <div
        v-if="visibleMethods.length === 0"
        class="p-3 rounded-[var(--ddt-radius-md)] border border-dashed border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] text-center text-[11px] text-[var(--ddt-text-muted)] space-y-1.5"
      >
        <div>当前没有可显示的力度表</div>
        <div class="flex items-center justify-center gap-2">
          <button
            v-if="hiddenBuiltins.length > 0"
            type="button"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-text-primary)] cursor-pointer"
            @click="onRestoreAllBuiltins"
          >
            恢复内置力度表
          </button>
          <button
            type="button"
            class="px-2.5 py-1 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] text-[var(--ddt-text-on-accent)] cursor-pointer"
            @click="openCreateEditor"
          >
            新增自定义力度表
          </button>
        </div>
      </div>

      <div
        v-else
        class="rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] divide-y divide-[var(--ddt-border)] max-h-[296px] overflow-y-auto thin-scroll"
      >
        <div
          v-for="m in visibleMethods"
          :key="m.id"
          class="px-2.5 py-1.5 flex items-center justify-between gap-2 hover:bg-[var(--ddt-bg-card)]/70 transition"
        >
          <label class="flex items-center gap-2 min-w-0 flex-1 cursor-pointer">
            <input
              type="checkbox"
              class="w-3.5 h-3.5 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
              :checked="selectedIdSet.has(m.id)"
              @change="toggleSelectedMethod(m.id)"
            />
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1.5 flex-wrap">
                <span class="font-mono font-semibold text-[12px] text-[var(--ddt-text-primary)]">{{ m.label }}</span>
                <span
                  v-if="!m.isBuiltin"
                  class="px-1 py-[1px] rounded-[2px] text-[9.5px] bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border border-emerald-500/30"
                >
                  自定义
                </span>
                <span
                  v-else-if="m.isModified"
                  class="px-1 py-[1px] rounded-[2px] text-[9.5px] bg-amber-500/15 text-amber-600 dark:text-amber-400 border border-amber-500/35"
                >
                  内置 · 已修改
                </span>
                <span
                  v-if="m.windNote"
                  class="text-[10.5px] font-mono text-[var(--ddt-accent)] truncate"
                >
                  {{ m.windNote }}
                </span>
              </div>
              <div class="text-[10px] font-mono text-[var(--ddt-text-muted)] truncate mt-0.5">
                {{ summarizePowers(m) }}
              </div>
            </div>
          </label>

          <div class="flex items-center gap-1 shrink-0">
            <button
              type="button"
              class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-[var(--ddt-text-secondary)] hover:text-[var(--ddt-text-primary)] flex items-center gap-0.5 cursor-pointer transition"
              title="编辑名称、变角口诀与 1–20 距力度数值"
              @click="openEditEditor(m)"
            >
              <Icon name="edit" :size="11" />
              <span>编辑</span>
            </button>

            <button
              v-if="m.isBuiltin && m.isModified"
              type="button"
              class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[10.5px] text-amber-600 dark:text-amber-400 flex items-center gap-0.5 cursor-pointer transition"
              title="恢复该内置力度表的出厂默认数值"
              @click="onResetBuiltinOverride(m)"
            >
              <Icon name="undo" :size="11" />
              <span>还原</span>
            </button>

            <template v-if="m.isBuiltin">
              <button
                type="button"
                class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:border-[var(--ddt-danger-border)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] text-[10.5px] text-[var(--ddt-text-muted)] flex items-center gap-0.5 cursor-pointer transition"
                title="从力度表界面中隐藏此内置打法（不会丢失，可在下方随时恢复）"
                @click="onHideBuiltin(m)"
              >
                <Icon name="eye-off" :size="11" />
                <span>隐藏</span>
              </button>
            </template>
            <template v-else>
              <template v-if="pendingDeleteCustomId === m.id">
                <button
                  type="button"
                  class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] bg-red-600 hover:bg-red-700 text-white text-[10.5px] font-medium cursor-pointer"
                  @click="onDeleteCustomMethod(m)"
                >
                  确认删
                </button>
                <button
                  type="button"
                  class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] text-[10.5px] text-[var(--ddt-text-secondary)] cursor-pointer"
                  @click="pendingDeleteCustomId = ''"
                >
                  取消
                </button>
              </template>
              <button
                v-else
                type="button"
                class="h-[22px] px-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-card)] hover:border-[var(--ddt-danger-border)] hover:bg-[var(--ddt-danger-bg)] hover:text-[var(--ddt-danger-text)] text-[10.5px] text-[var(--ddt-text-muted)] flex items-center gap-0.5 cursor-pointer transition"
                title="永久删除该自定义力度表"
                @click="pendingDeleteCustomId = m.id"
              >
                <Icon name="trash" :size="11" />
                <span>删除</span>
              </button>
            </template>
          </div>
        </div>
      </div>

      <!-- Restorable Soft-Deleted Built-in Power Tables -->
      <div
        v-if="hiddenBuiltins.length > 0"
        class="p-2.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2"
      >
        <div class="flex items-center justify-between gap-2">
          <div class="text-[11px] font-medium text-[var(--ddt-text-secondary)] flex items-center gap-1.5">
            <Icon name="eye-off" :size="12" class="text-[var(--ddt-text-muted)]" />
            <span>已隐藏的内置力度表（{{ hiddenBuiltins.length }}）</span>
          </div>
          <button
            type="button"
            class="text-[11px] text-[var(--ddt-accent)] hover:underline cursor-pointer"
            @click="onRestoreAllBuiltins"
          >
            全部恢复
          </button>
        </div>
        <div class="flex flex-wrap gap-1.5">
          <button
            v-for="m in hiddenBuiltins"
            :key="m.id"
            type="button"
            class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:border-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-soft)] text-[11px] text-[var(--ddt-text-primary)] flex items-center gap-1 cursor-pointer transition"
            :title="`点击恢复内置力度表「${m.label}」`"
            @click="onRestoreBuiltin(m)"
          >
            <span class="font-mono font-medium">{{ m.label }}</span>
            <span v-if="m.isModified" class="text-[9.5px] text-amber-500">·改</span>
            <span class="text-[10px] text-[var(--ddt-accent)]">恢复</span>
          </button>
        </div>
      </div>
    </div>

    <!-- Wind Notes Toggle -->
    <label class="flex items-center justify-between cursor-pointer">
      <div>
        <div class="font-medium text-[var(--ddt-text-primary)]">附带精简风力变角备注</div>
        <div class="text-[11px] text-[var(--ddt-text-muted)]">仅对配置了变角口诀的打法展示一行极简备注，未填则自动留白</div>
      </div>
      <input
        type="checkbox"
        class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0 ml-3"
        :checked="prefs?.power_table_show_notes ?? true"
        @change="patchPref({ power_table_show_notes: ($event.target as HTMLInputElement).checked })"
      />
    </label>

    <!-- Power Method Editor Modal -->
    <Teleport to="body">
      <div
        v-if="editorOpen"
        class="fixed inset-0 z-50 bg-black/50 flex items-center justify-center p-4 select-none"
        @click.self="closeEditor"
      >
        <div
          class="w-full max-w-[600px] max-h-[calc(100vh-2rem)] flex flex-col overflow-hidden rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] shadow-2xl p-4 text-[12px]"
        >
          <!-- Modal Header -->
          <div class="flex items-center justify-between gap-2 pb-2.5 border-b border-[var(--ddt-border)] shrink-0">
            <div class="flex items-center gap-2 min-w-0">
              <Icon name="table" :size="15" class="text-[var(--ddt-accent)]" />
              <h3 class="text-[13.5px] font-semibold truncate">
                {{
                  editorMode === 'create'
                    ? '新增自定义力度表'
                    : editorMode === 'edit-builtin'
                      ? `修改内置力度表：${BUILTIN_POWER_METHOD_BY_ID.get(editorTargetId)?.label || editorTargetId}`
                      : `编辑自定义力度表`
                }}
              </h3>
            </div>
            <button
              type="button"
              :disabled="busySaving"
              class="p-1 rounded-[var(--ddt-radius-sm)] text-[var(--ddt-text-muted)] hover:text-[var(--ddt-text-primary)] hover:bg-[var(--ddt-bg-subtle)] cursor-pointer disabled:opacity-40"
              @click="closeEditor"
            >
              <Icon name="close" :size="14" />
            </button>
          </div>

          <!-- Modal Body -->
          <div class="flex-1 min-h-0 overflow-y-auto thin-scroll py-3 space-y-3 pr-0.5">
            <!-- Basic Info Row -->
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
              <div class="space-y-1">
                <label class="block text-[11px] font-medium text-[var(--ddt-text-secondary)]">
                  打法名称 <span class="text-rose-500">*</span>
                  <span class="font-normal text-[var(--ddt-text-muted)]">（≤12 字）</span>
                </label>
                <input
                  v-model="editorLabel"
                  type="text"
                  maxlength="12"
                  placeholder="例如：65°、45°定力、高抛微调"
                  class="w-full h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] text-[12px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                />
              </div>

              <div class="space-y-1">
                <label class="block text-[11px] font-medium text-[var(--ddt-text-secondary)]">
                  风力变角口诀
                  <span class="font-normal text-[var(--ddt-text-muted)]">（选填，≤24 字）</span>
                </label>
                <input
                  v-model="editorWindNote"
                  type="text"
                  maxlength="24"
                  placeholder="例如：顺+逆- 0.44风1°（可留空）"
                  class="w-full h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] text-[12px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                />
              </div>
            </div>

            <!-- Helper Strip: Copy Template (Create mode) + Bulk Paste -->
            <div class="flex items-center justify-between gap-2 flex-wrap px-2.5 py-2 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)]">
              <div class="flex items-center gap-2 flex-wrap">
                <template v-if="editorMode === 'create'">
                  <span class="text-[11px] text-[var(--ddt-text-secondary)]">参考模板：</span>
                  <select
                    :value="templateSourceId"
                    class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[11px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)] cursor-pointer"
                    @change="onApplyTemplateFromExisting(($event.target as HTMLSelectElement).value)"
                  >
                    <option value="">空白表（从头填写）</option>
                    <option v-for="m in visibleMethods" :key="m.id" :value="m.id">
                      复制自 {{ m.label }}
                    </option>
                  </select>
                </template>
                <span v-else class="text-[11px] text-[var(--ddt-text-muted)]">
                  已填 {{ normalizedDraftCount }} / 20 距（留空或填 - 表示不适用）
                </span>
              </div>

              <button
                type="button"
                class="h-[24px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-accent)] cursor-pointer"
                @click="bulkPasteOpen = !bulkPasteOpen"
              >
                {{ bulkPasteOpen ? '收起批量粘贴' : '批量粘贴 1–20 距数值' }}
              </button>
            </div>

            <!-- Optional Bulk Paste Box -->
            <div
              v-if="bulkPasteOpen"
              class="p-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-accent-border)] bg-[var(--ddt-accent-soft)]/35 space-y-2"
            >
              <div class="text-[11px] text-[var(--ddt-text-secondary)]">
                粘贴空格、逗号或制表符分隔的 1–20 距数值（空缺处用 <span class="font-mono">-</span> 表示）：
              </div>
              <div class="flex items-center gap-1.5">
                <input
                  v-model="bulkPasteText"
                  type="text"
                  placeholder="如：15 22 28 33.5 38 42 46.5 50 53.5 57 ..."
                  class="flex-1 h-[28px] px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] font-mono text-[11px] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                  @keydown.enter.prevent="onApplyBulkPaste"
                />
                <button
                  type="button"
                  class="h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11px] font-medium shrink-0 cursor-pointer"
                  @click="onApplyBulkPaste"
                >
                  一键填入
                </button>
              </div>
            </div>

            <!-- 1~10 & 11~20 Grid Inputs -->
            <div class="space-y-2.5">
              <div
                v-for="(slice, sIdx) in [DISTS_1_10, DISTS_11_20]"
                :key="sIdx"
                class="p-2.5 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-1.5"
              >
                <div class="text-[10.5px] font-medium text-[var(--ddt-text-secondary)]">
                  {{ sIdx === 0 ? '1 – 10 距力度' : '11 – 20 距力度' }}
                </div>
                <div class="grid grid-cols-5 sm:grid-cols-10 gap-1.5">
                  <div v-for="d in slice" :key="d" class="space-y-0.5">
                    <div
                      class="text-center font-mono text-[10px]"
                      :class="d % 5 === 0 ? 'text-[var(--ddt-accent)] font-semibold' : 'text-[var(--ddt-text-muted)]'"
                    >
                      {{ d }}距
                    </div>
                    <input
                      v-model="editorCells[d - 1]"
                      type="text"
                      inputmode="decimal"
                      :placeholder="editorMode === 'edit-builtin' ? previewFactoryCell(d - 1) : '—'"
                      class="w-full h-[28px] px-1 text-center font-mono text-[11.5px] rounded-[var(--ddt-radius-sm)] border bg-[var(--ddt-bg-card)] text-[var(--ddt-text-primary)] focus:outline-none focus:border-[var(--ddt-accent)]"
                      :class="
                        d % 5 === 0
                          ? 'border-[var(--ddt-accent-border)]'
                          : 'border-[var(--ddt-border-strong)]'
                      "
                    />
                  </div>
                </div>
              </div>
            </div>

            <div
              v-if="editorError"
              class="px-2.5 py-1.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-danger-border)] bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)] text-[11px]"
            >
              {{ editorError }}
            </div>
          </div>

          <!-- Modal Footer -->
          <div class="flex items-center justify-between gap-2 pt-3 border-t border-[var(--ddt-border)] shrink-0">
            <div>
              <button
                v-if="editorMode === 'edit-builtin'"
                type="button"
                :disabled="busySaving"
                class="h-[28px] px-2.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[11px] text-[var(--ddt-text-secondary)] flex items-center gap-1 cursor-pointer disabled:opacity-40"
                @click="onFillFactoryInEditor"
              >
                <Icon name="undo" :size="11" />
                <span>填入出厂默认</span>
              </button>
            </div>
            <div class="flex items-center gap-2">
              <button
                type="button"
                :disabled="busySaving"
                class="h-[28px] px-3 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-subtle)] hover:bg-[var(--ddt-bg-card-hover)] text-[11.5px] text-[var(--ddt-text-secondary)] cursor-pointer disabled:opacity-40"
                @click="closeEditor"
              >
                取消
              </button>
              <button
                type="button"
                :disabled="busySaving"
                class="h-[28px] px-3.5 rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-accent)] hover:bg-[var(--ddt-accent-hover)] text-[var(--ddt-text-on-accent)] text-[11.5px] font-medium cursor-pointer disabled:opacity-50"
                @click="onSaveEditor"
              >
                {{ busySaving ? '保存中...' : '保存力度表' }}
              </button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>
  </section>
</template>
