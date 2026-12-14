<script setup lang="ts">
import { computed, ref } from 'vue'
import type { AccountView, Group, Team } from '../types'
import { api } from '../api'
import Icon from './Icon.vue'

const props = defineProps<{
  teams: Team[]
  groups: Group[]
  accounts: AccountView[]
  editing?: Team
  initialIds: string[]
  serverLabel: (group: Group) => string
}>()
const emit = defineEmits<{ close: []; saved: [message: string] }>()
const name = ref(props.editing?.name ?? '')
const targetId = ref('')
const selected = ref([...new Set(props.editing?.account_ids ?? props.initialIds)])
const query = ref('')
const busy = ref(false)
const error = ref('')
const onlySelected = ref(false)
const deleting = ref(false)
const target = computed(() => props.teams.find(t => t.id === targetId.value))
const existing = computed(() => new Set(target.value?.account_ids))
const selectedSet = computed(() => new Set(selected.value))
const chosenCount = computed(() => new Set([...existing.value, ...selected.value]).size)
const dragged = ref('')
const dropTarget = ref('')
const catalogs = computed(() => {
  const byGroup = new Map<string, AccountView[]>()
  for (const a of props.accounts) {
    if (!byGroup.has(a.group_id)) byGroup.set(a.group_id, [])
    byGroup.get(a.group_id)!.push(a)
  }
  return props.groups.map(g => {
    const badge = props.serverLabel(g)
    return { id: g.id, label: g.name === badge ? g.name : g.name + ' · ' + badge, accounts: byGroup.get(g.id) || [] }
  })
})
const filtered = computed(() => {
  const q = query.value.toLowerCase().trim()
  return catalogs.value.map(g => {
    const whole = !q || g.label.toLowerCase().includes(q)
    const accounts = whole ? g.accounts : g.accounts.filter(a => [a.username, a.remark, a.role_nick].some(v => v?.toLowerCase().includes(q)))
    return { ...g, accounts }
  }).filter(g => g.accounts.length > 0)
})
const selectedRows = computed(() => {
  const found = new Map(filtered.value.flatMap(g => g.accounts.map(a => [a.id, { account: a, group: g.label }] as const)))
  return [...new Set([...existing.value, ...selected.value])].flatMap(id => found.get(id) ?? [])
})
function move(id: string, to: number) {
  const ids = [...selected.value]
  const from = ids.indexOf(id)
  if (from < 0 || to < 0 || from === to || to >= ids.length) return
  ids.splice(from, 1)
  ids.splice(to, 0, id)
  selected.value = ids
}
function drop(id: string) {
  move(dragged.value, selected.value.indexOf(id))
  dragged.value = dropTarget.value = ''
}
function checked(id: string) {
  return selectedSet.value.has(id) || existing.value.has(id)
}
function toggle(ids: string[]) {
  const next = new Set(selected.value)
  const add = !ids.every(checked)
  for (const id of ids) {
    if (existing.value.has(id)) continue
    if (add) next.add(id)
    else next.delete(id)
  }
  selected.value = Array.from(next)
  deleting.value = false
}
function cancel() {
  if (!busy.value) emit('close')
}
async function submit(remove = false) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    if (remove && props.editing) {
      if (!deleting.value) {
        deleting.value = true
        return
      }
      await api.updateTeams({ action: 'delete', id: props.editing.id })
      emit('saved', '已解散分组，账号资料和登录状态已保留')
    } else {
      if (targetId.value && !target.value) throw new Error('目标分组已不存在')
      const title = target.value?.name || name.value.trim()
      if (!title) throw new Error('请填写分组名称')
      const ids = [...new Set([...existing.value, ...selected.value])]
      await api.updateTeams({ action: 'save', id: props.editing?.id || targetId.value, name: title, account_ids: ids })
      emit('saved', '已保存「' + title + '」 · ' + ids.length + ' 个账号')
    }
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="absolute inset-0 z-40 flex items-center justify-center bg-[var(--ddt-bg-overlay)]" @mousedown.self="cancel">
    <form class="team-editor" role="dialog" aria-modal="true" aria-label="管理分组" data-ddt-part="drawer-panel"
      @submit.prevent="submit()" @keydown.esc.stop.prevent="cancel">
      <header>
        <strong class="text-[13px]">{{ editing ? '编辑分组' : initialIds.length ? '添加到分组' : '新建分组' }}</strong>
        <button type="button" title="关闭" @click="cancel"><Icon name="close" :size="14" /></button>
      </header>
      <div class="fields">
        <select v-if="!editing && initialIds.length && teams.length" v-model="targetId" aria-label="目标分组">
          <option value="">＋ 新建分组</option>
          <option v-for="t in teams" :key="t.id" :value="t.id">{{ t.name }}（{{ t.account_ids.length }}）</option>
        </select>
        <input v-if="!targetId" v-model="name" autofocus aria-label="分组名称" placeholder="分组名称，如副本一队" @input="deleting = false" />
        <div class="flex items-center justify-between gap-1">
          <span>从已有账号添加</span>
          <button type="button" class="shrink-0 text-[var(--ddt-accent)]" :aria-pressed="onlySelected" @click="onlySelected = !onlySelected">
            {{ onlySelected ? '返回全部' : '已选 ' + chosenCount }}
          </button>
        </div>
        <input v-model="query" type="search" aria-label="搜索区服及账号" placeholder="搜索区服、备注或账号" />
      </div>
      <div class="min-h-0 flex-1 overflow-y-auto thin-scroll" data-ddt-guard="scroll">
        <div v-if="onlySelected ? !selectedRows.length : !filtered.length" class="py-6 px-2 text-center text-[var(--ddt-text-muted)]">
          {{ query.trim() ? '未找到匹配的账号' : onlySelected ? '尚未选择账号' : '请先在「全部账号」中录入账号' }}
        </div>
        <section v-if="onlySelected">
          <div v-for="{ account: a, group } in selectedRows" :key="a.id" class="chosen"
            :class="{ drop: dropTarget === a.id }" :draggable="!existing.has(a.id) && !query.trim()"
            @dragstart="dragged = a.id" @dragend="dragged = dropTarget = ''"
            @dragover.prevent="dropTarget = a.id" @drop.prevent="drop(a.id)">
            <Icon name="grip" :size="12" />
            <div class="flex-1 min-w-0">
              <div class="truncate">{{ a.remark || a.role_nick || a.username }}</div>
              <div class="truncate text-[11px] text-[var(--ddt-text-muted)]">{{ group }}</div>
            </div>
            <template v-if="!existing.has(a.id)">
              <button type="button" title="上移" :disabled="selected[0] === a.id || !!query.trim()" @click="move(a.id, selected.indexOf(a.id) - 1)">↑</button>
              <button type="button" title="下移" :disabled="selected.at(-1) === a.id || !!query.trim()" @click="move(a.id, selected.indexOf(a.id) + 1)">↓</button>
              <button type="button" title="取消选择" @click="toggle([a.id])"><Icon name="close" :size="12" /></button>
            </template>
          </div>
        </section>
        <section v-for="g in onlySelected ? [] : filtered" :key="g.id">
          <label class="server">
            <input type="checkbox" :checked="g.accounts.every(a => checked(a.id))"
              :indeterminate="g.accounts.some(a => checked(a.id)) && !g.accounts.every(a => checked(a.id))"
              :disabled="g.accounts.every(a => existing.has(a.id))" @change="toggle(g.accounts.map(a => a.id))" />
            <span class="truncate" :title="g.label">{{ g.label }}</span>
            <span class="ml-auto tabular-nums text-[var(--ddt-text-muted)]">{{ g.accounts.length }}</span>
          </label>
          <label
            v-for="a in g.accounts"
            :key="a.id"
            class="member"
            :title="(a.remark ? [a.remark, a.role_nick] : [a.role_nick, a.username]).filter(Boolean).join(' · ')"
          >
            <input type="checkbox" :checked="checked(a.id)" :disabled="existing.has(a.id)" @change="toggle([a.id])" />
            <span class="truncate">{{ a.remark || a.role_nick || a.username }}</span>
            <span v-if="existing.has(a.id)" class="ml-auto shrink-0 text-[var(--ddt-text-muted)]">已在组内</span>
            <span v-else-if="a.remark && a.role_nick && a.role_nick.trim() !== a.remark.trim()" class="ml-auto truncate max-w-[45%] text-[var(--ddt-text-muted)]">{{ a.role_nick }}</span>
            <span v-else-if="!a.remark && a.role_nick" class="ml-auto truncate max-w-[45%] text-[var(--ddt-text-muted)]">{{ a.username }}</span>
          </label>
        </section>
      </div>
      <div v-if="error || deleting" role="alert" class="px-3 py-1 text-[var(--ddt-danger-text)]">
        {{ error || '解散后仅移除分组及其布局，保留账号。' }}
      </div>
      <footer>
        <button v-if="editing" type="button" class="text-[var(--ddt-danger-text)]" :disabled="busy" @click="submit(true)">
          {{ deleting ? '确认解散' : '解散' }}
        </button>
        <button type="button" class="ml-auto" @click="cancel">取消</button>
        <button type="submit" class="primary" :disabled="busy">{{ targetId ? '添加' : editing ? '保存' : '创建' }}</button>
      </footer>
    </form>
  </div>
</template>

<style scoped>
.team-editor {
  display: flex;
  flex-direction: column;
  width: min(460px, 100%);
  height: min(590px, 100%);
  border-radius: var(--ddt-radius-md);
  overflow: hidden;
  background: var(--ddt-bg-menu);
  color: var(--ddt-text-primary);
  box-shadow: var(--ddt-shadow-menu);
  font-size: 12px;
}
header, footer, label { display: flex; align-items: center; gap: 6px; padding: 6px 10px; }
header { justify-content: space-between; font-weight: 500; }
footer { border-top: 1px solid var(--ddt-border); flex-wrap: wrap; }
.fields { display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; padding: 0 10px 8px; }
.fields input, select {
  width: 100%; padding: 5px 7px; border-radius: var(--ddt-radius-sm);
  border: 1px solid var(--ddt-border-strong); background: var(--ddt-bg-card);
}
.server { position: sticky; top: 0; background: var(--ddt-bg-toolbar); font-weight: 500; }
.member { padding-left: 23px; content-visibility: auto; contain-intrinsic-size: auto 18px; }
.chosen { display: flex; align-items: center; gap: 4px; padding: 4px 8px; border-top: 1px solid var(--ddt-border); }
.chosen[draggable="true"] { cursor: grab; }
.chosen.drop { border-top-color: var(--ddt-accent); background: var(--ddt-accent-soft); }
input[type="checkbox"] { accent-color: var(--ddt-accent); flex-shrink: 0; }
button, label { cursor: pointer; }
button { padding: 4px 6px; border-radius: var(--ddt-radius-sm); }
button:hover, .member:hover { background: var(--ddt-bg-card-hover); }
.primary, .primary:hover { background: var(--ddt-accent); color: var(--ddt-text-on-accent); }
button:disabled { opacity: .5; }
</style>
