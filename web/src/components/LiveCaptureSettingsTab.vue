<script setup lang="ts">
import { computed } from 'vue'
import { api } from '../api'
import { edition } from '../edition'
import { STREAMER_ENABLED, StreamerCapturePerspectiveExtra } from '../edition/streamer'
import type { AppState, Preferences } from '../types'

const props = defineProps<{
  state: AppState | null
}>()

const emit = defineEmits<{
  (e: 'notify', msg: string, isErr?: boolean): void
  (e: 'select-tab', tab: string): void
}>()

const LIVE_RESOLUTION_PRESETS: { key: '1000x600' | '1250x750' | '1500x900'; label: string; sub: string }[] = [
  { key: '1000x600', label: '1000 × 600', sub: '标准 · 推荐' },
  { key: '1250x750', label: '1250 × 750', sub: '高清 1.25×' },
  { key: '1500x900', label: '1500 × 900', sub: '超清 1.5×' },
]

const prefs = computed(() => props.state?.preferences)
const liveCapture = computed(() => props.state?.live_capture)
const activeSessionId = computed(() => props.state?.active_session_id || '')
const lockableSessions = computed(() =>
  (props.state?.sessions || []).filter((s) => s.stage !== 'browser_login' && s.stage !== 'error')
)
const hasAudiencePrivacyCard = computed(() => Boolean(edition.MeasureExtra) || STREAMER_ENABLED)

function sessionDisplayLabel(s: { remark?: string; role_nick?: string; username: string; server_short?: string }) {
  const name = (s.remark || '').trim() || (s.role_nick || '').trim() || s.username
  return s.server_short ? `${name} [${s.server_short}]` : name
}

async function patchPref(patch: Partial<Preferences>, okMsg = '') {
  try {
    await api.updatePreferences(patch)
    if (okMsg) emit('notify', okMsg)
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}

async function patchArbitraryPref(patch: Record<string, unknown>, okMsg = '') {
  await patchPref(patch as Partial<Preferences>, okMsg)
}

async function onSetLiveCaptureLock(sessionID: string) {
  try {
    await api.setLiveCaptureLock(sessionID)
    if (sessionID) {
      const found = lockableSessions.value.find((s) => s.id === sessionID)
      emit('notify', `已锁定直播画面：${found ? sessionDisplayLabel(found) : '指定账号'}`)
    } else {
      emit('notify', '已切回「跟随当前账号」直播视角')
    }
  } catch (e) {
    emit('notify', (e as Error).message, true)
  }
}
</script>

<template>
  <div class="max-w-[560px] space-y-4">
    <div>
      <h2 class="text-[14px] font-semibold text-[var(--ddt-text-primary)]">
        {{ STREAMER_ENABLED ? '直播画布采集' : '直播与录屏' }}
      </h2>
      <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5">
        {{
          STREAMER_ENABLED
            ? '选择零开销区域采集或纯 GPU 独立「直播画布」窗口，并集中控制观众防穿帮与直播视角'
            : '选择零开销区域采集，或在后台维护固定 5:3 纯净「直播画布」窗口对接抖音直播伴侣与 OBS'
        }}
      </p>
    </div>

    <!-- 1. Dual-Track Live Streaming Guide (Zero-Overhead Region Capture vs Pure-GPU Live Canvas) -->
    <div class="rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] p-3 space-y-2 text-[11px]">
      <div class="flex items-center justify-between gap-2">
        <span class="font-semibold text-[var(--ddt-text-primary)]">两种采集方案说明（按需选择）</span>
        <span class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 font-medium">
          推荐先用方案 A
        </span>
      </div>
      <div class="grid grid-cols-1 gap-2">
        <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-emerald-500/30 p-2.5 space-y-1">
          <div class="flex items-center gap-1.5 font-medium text-[var(--ddt-text-primary)]">
            <span class="w-1.5 h-1.5 rounded-full bg-emerald-500 shrink-0" />
            <span>方案 A · 直接用抖音伴侣 / OBS「区域采集」（零开销模式）</span>
          </div>
          <p class="text-[var(--ddt-text-secondary)] leading-relaxed">
            <span class="font-medium text-[var(--ddt-text-primary)]">无需开启下方「直播画布」</span>，直接在抖音直播伴侣/OBS 中用显示器/区域采集框选游戏画面即可。<template v-if="STREAMER_ENABLED"><span class="font-medium text-[var(--ddt-text-primary)]">同样自动支持上帝视角 / 第一视角切换与隐藏辅助线（防穿帮）</span>，</template><template v-else-if="edition.MeasureExtra"><span class="font-medium text-[var(--ddt-text-primary)]">同样自动支持截图与录屏隐藏辅助线（防穿帮）</span>，</template>不启动任何额外采集进程，性能开销为零。
          </p>
        </div>
        <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] p-2.5 space-y-1">
          <div class="flex items-center gap-1.5 font-medium text-[var(--ddt-text-primary)]">
            <span class="w-1.5 h-1.5 rounded-full bg-sky-500 shrink-0" />
            <span>方案 B · 开启独立「直播画布」窗口（纯 GPU 零读回 · 按需开启）</span>
          </div>
          <p class="text-[var(--ddt-text-secondary)] leading-relaxed">
            仅在需要「自由缩放/最大化主窗口而不改变直播画幅」或「锁定单个大号、同时切小号不被观众看到」时开启；采用 WGC + D3D11 显存直出（事件驱动、静止零渲染）。<span class="text-[var(--ddt-text-primary)]">下播后建议在主界面侧栏一键关闭</span>，避免后台空转。
          </p>
        </div>
      </div>
    </div>

    <!-- 2. Audience Anti-Leak & Perspective Mirror Card (Two-way synced with Measure / Playmod) -->
    <section
      v-if="hasAudiencePrivacyCard"
      class="p-3 rounded-[var(--ddt-radius-md)] border border-[var(--ddt-border)] bg-[var(--ddt-bg-subtle)] space-y-2.5"
    >
      <div class="flex items-center justify-between gap-2">
        <span class="font-semibold text-[12px] text-[var(--ddt-text-primary)]">观众画面与防穿帮控制</span>
        <span class="text-[10.5px] text-[var(--ddt-accent)]">实时生效 · 跨页同步</span>
      </div>

      <component
        :is="edition.MeasureExtra"
        v-if="edition.MeasureExtra"
        :state="state"
        @notify="(msg: string, isErr?: boolean) => emit('notify', msg, isErr)"
      />

      <StreamerCapturePerspectiveExtra
        v-if="STREAMER_ENABLED"
        :state="state"
        @patch="patchArbitraryPref"
        @select-tab="(t) => emit('select-tab', t)"
      />
    </section>

    <!-- 3. Independent Live Canvas Window Configuration -->
    <section id="sec-live-capture" class="space-y-3 pt-1">
      <label
        class="flex items-center justify-between gap-3"
        :class="liveCapture && !liveCapture.supported ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer'"
      >
        <div>
          <div class="flex items-center gap-1.5 flex-wrap">
            <span class="font-medium text-[var(--ddt-text-primary)]">独立「直播画布」采集（抖音伴侣 / OBS）</span>
            <span
              v-if="liveCapture && !liveCapture.supported"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-bg-subtle)] text-[var(--ddt-text-muted)]"
            >
              系统不支持
            </span>
            <span
              v-else-if="prefs?.live_capture_enabled && liveCapture?.last_error"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-danger-bg)] text-[var(--ddt-danger-text)]"
            >
              硬件采集异常
            </span>
            <span
              v-else-if="prefs?.live_capture_enabled && liveCapture?.running"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
            >
              GPU 显存直出中
            </span>
            <span
              v-else-if="prefs?.live_capture_enabled"
              class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
            >
              画布待命中
            </span>
            <span v-else class="text-[11px] text-[var(--ddt-accent)] font-normal">纯 GPU 零读回 · 固定画幅 · 可锁单号</span>
          </div>
          <p class="text-[11px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
            在后台独立进程维护固定 5:3 纯净窗口「直播画布」（自动藏在主窗口正后方不打扰），缩放主窗口不影响采集大小，支持锁定单账号与独立鼠标层。
          </p>
        </div>
        <input
          type="checkbox"
          class="w-4 h-4 accent-[var(--ddt-accent)] shrink-0"
          :class="liveCapture && !liveCapture.supported ? 'cursor-not-allowed' : 'cursor-pointer'"
          :disabled="Boolean(liveCapture && !liveCapture.supported)"
          :checked="prefs?.live_capture_enabled ?? false"
          @change="
            patchPref(
              { live_capture_enabled: ($event.target as HTMLInputElement).checked },
              ($event.target as HTMLInputElement).checked ? '已开启直播画布' : '已关闭直播画布'
            )
          "
        />
      </label>

      <p
        v-if="liveCapture && !liveCapture.supported"
        class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-md)] px-2.5 py-1.5 leading-relaxed"
      >
        当前 Windows 版本不支持硬件 Windows Graphics Capture（需 Win10 1903+）。请直接使用上方的「方案 A · 抖音伴侣 / OBS 区域采集」（零开销）。
      </p>

      <div
        v-else-if="prefs?.live_capture_enabled"
        class="p-3 rounded-[var(--ddt-radius-md)] bg-[var(--ddt-bg-subtle)] border border-[var(--ddt-border)] space-y-3"
      >
        <!-- Runtime Status Pill -->
        <div class="flex items-center justify-between gap-2 text-[11px]">
          <div class="flex items-center gap-1.5 min-w-0">
            <span
              class="w-2 h-2 rounded-full shrink-0"
              :class="liveCapture?.running ? 'bg-emerald-500' : liveCapture?.canvas_ready ? 'bg-sky-500' : 'bg-amber-500'"
            />
            <span class="truncate text-[var(--ddt-text-primary)]">
              <template v-if="liveCapture?.running">
                {{ liveCapture.canvas_title || '直播画布' }}（{{ liveCapture.canvas_width || 1000 }}×{{ liveCapture.canvas_height || 600 }}{{ liveCapture.cursor_active ? ' · 含鼠标' : '' }}）
              </template>
              <template v-else-if="liveCapture?.canvas_ready">
                画布窗口已就绪 · 等待登录游戏账号...
              </template>
              <template v-else>正在初始化直播画布窗口...</template>
            </span>
          </div>
          <span class="shrink-0 text-[10px] text-[var(--ddt-text-muted)] max-w-[150px] truncate">
            <template v-if="liveCapture?.locked_session_id">
              锁定：{{ liveCapture.target_label || '指定账号' }}
            </template>
            <template v-else-if="liveCapture?.target_label">
              跟随：{{ liveCapture.target_label }}
            </template>
            <template v-else>待命中</template>
          </span>
        </div>

        <p
          v-if="prefs?.background_capture"
          class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2.5 py-1.5 leading-relaxed"
        >
          性能提示：当前同时开启了「后台画面保活」，所有非当前账号也会持续渲染完整画质。若未使用脚本后台抓图，建议关闭「后台画面保活」（直播画布本身已自动保活当前采集账号），可显著降低多开直播 CPU 占用。
        </p>
        <p
          v-if="liveCapture && !liveCapture.borderless"
          class="text-[11px] text-[var(--ddt-warn-text)] bg-[var(--ddt-warn-bg)] border border-[var(--ddt-warn-border)] rounded-[var(--ddt-radius-sm)] px-2 py-1"
        >
          当前 Win10 版本低于 21H1，采集时系统可能在游戏窗周围显示黄色边框（Win10 21H1+ / Win11 自动隐藏）。
        </p>
        <div
          v-if="liveCapture?.last_error"
          class="text-[11px] text-[var(--ddt-danger-text)] bg-[var(--ddt-danger-bg)] border border-[var(--ddt-danger-border)] rounded-[var(--ddt-radius-sm)] px-2.5 py-2 space-y-1.5"
        >
          <div class="leading-relaxed break-all">{{ liveCapture.last_error }}</div>
          <button
            type="button"
            class="px-2 py-0.5 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-danger-border)] bg-[var(--ddt-bg-card)] hover:bg-[var(--ddt-bg-card-hover)] text-[var(--ddt-danger-text)] font-medium text-[11px] cursor-pointer transition"
            @click="patchPref({ live_capture_enabled: false }, '已关闭直播画布，可直接使用区域采集（零开销）')"
          >
            关闭画布，改用区域采集（零开销）
          </button>
        </div>

        <!-- Usage Guide for Douyin Live Companion & OBS -->
        <div class="rounded-[var(--ddt-radius-sm)] bg-[var(--ddt-bg-card)] border border-[var(--ddt-border)] p-2.5 space-y-1 text-[11px]">
          <div class="font-medium text-[var(--ddt-text-primary)]">抖音直播伴侣 / OBS 采集说明</div>
          <ol class="list-decimal pl-4 space-y-1 text-[var(--ddt-text-secondary)] leading-relaxed">
            <li>
              抖音直播伴侣请优先使用「添加素材 → 游戏进程」（Windows 10 / WGC 模式），OBS 请使用「窗口采集」并将采集方式设为「Windows 10 (1903 及以上)」，选择
              <span class="font-semibold text-[var(--ddt-text-primary)]">「直播画布」</span>
              <span class="text-[var(--ddt-text-muted)]">（若开启本开关前列表已打开，重开一次列表即可看到）</span>；
            </li>
            <li>
              该画布窗口会自动藏在 DDT Hub 主窗口正后方且不在任务栏占位，<span class="font-medium text-[var(--ddt-text-primary)]">不会遮挡或打扰游玩</span>；
            </li>
            <li>
              之后无论怎么拉伸/最大化主窗口、收起侧栏或开辅助线，采集到的画面尺寸始终锁死不变，且不暴露账号列表。
            </li>
          </ol>
        </div>

        <!-- Fixed Canvas Output Resolution -->
        <div class="space-y-1.5">
          <div class="flex items-center justify-between text-[11px]">
            <span class="text-[var(--ddt-text-secondary)]">固定画布分辨率（独立于主窗口缩放）</span>
            <span class="text-[10px] text-[var(--ddt-text-muted)]">固定 5:3 比例</span>
          </div>
          <div class="grid grid-cols-3 gap-1.5">
            <button
              v-for="res in LIVE_RESOLUTION_PRESETS"
              :key="res.key"
              type="button"
              class="py-1.5 px-2 rounded-[var(--ddt-radius-sm)] border text-center transition cursor-pointer"
              :class="
                (prefs?.live_capture_resolution || '1000x600') === res.key
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                  : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
              "
              @click="patchPref({ live_capture_resolution: res.key }, `已将直播画布设为 ${res.label}`)"
            >
              <div class="text-[11.5px] font-medium">{{ res.label }}</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5">{{ res.sub }}</div>
            </button>
          </div>
          <p v-if="(prefs?.live_capture_resolution || '1000x600') !== '1000x600'" class="text-[10px] text-[var(--ddt-text-muted)]">
            提示：当主窗口小于所选画布尺寸时，画布仍保持在主窗口后方不遮挡游戏，边缘可能轻微露出。
          </p>
        </div>

        <!-- Target Policy: Follow Active vs Lock Single Session -->
        <div class="space-y-1.5 pt-1 border-t border-[var(--ddt-border)]">
          <div class="text-[11px] text-[var(--ddt-text-secondary)]">输出视角策略</div>
          <div class="grid grid-cols-2 gap-1.5">
            <button
              type="button"
              class="py-1.5 px-2 rounded-[var(--ddt-radius-sm)] border text-left transition cursor-pointer"
              :class="
                !liveCapture?.locked_session_id
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)]'
                  : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)]'
              "
              @click="onSetLiveCaptureLock('')"
            >
              <div class="text-[12px] font-medium">跟随当前账号</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5">切号自动切换，永不断流</div>
            </button>
            <button
              type="button"
              class="py-1.5 px-2 rounded-[var(--ddt-radius-sm)] border text-left transition"
              :class="
                liveCapture?.locked_session_id
                  ? 'bg-[var(--ddt-accent-soft)] border-[var(--ddt-accent)] text-[var(--ddt-text-on-active)] cursor-pointer'
                  : lockableSessions.length === 0
                    ? 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-muted)] opacity-60 cursor-not-allowed'
                    : 'bg-[var(--ddt-bg-card)] border-[var(--ddt-border)] text-[var(--ddt-text-secondary)] hover:bg-[var(--ddt-bg-card-hover)] cursor-pointer'
              "
              :disabled="lockableSessions.length === 0 && !liveCapture?.locked_session_id"
              @click="
                !liveCapture?.locked_session_id &&
                  lockableSessions.length > 0 &&
                  onSetLiveCaptureLock(
                    lockableSessions.find((s) => s.id === activeSessionId)?.id || lockableSessions[0].id
                  )
              "
            >
              <div class="text-[12px] font-medium">锁定单个账号</div>
              <div class="text-[10px] text-[var(--ddt-text-muted)] mt-0.5">切其他小号不改变直播画面</div>
            </button>
          </div>

          <div v-if="liveCapture?.locked_session_id && lockableSessions.length > 0" class="flex items-center gap-2 pt-0.5">
            <span class="text-[11px] text-[var(--ddt-text-muted)] shrink-0">锁定目标</span>
            <select
              class="flex-1 min-w-0 h-7 px-2 rounded-[var(--ddt-radius-sm)] border border-[var(--ddt-border-strong)] bg-[var(--ddt-bg-card)] text-[12px] text-[var(--ddt-text-primary)] outline-none focus:border-[var(--ddt-accent)]"
              :value="liveCapture.locked_session_id"
              @change="onSetLiveCaptureLock(($event.target as HTMLSelectElement).value)"
            >
              <option v-for="s in lockableSessions" :key="s.id" :value="s.id">
                {{ sessionDisplayLabel(s) }}
              </option>
            </select>
          </div>
          <p v-if="liveCapture?.locked_session_id" class="text-[10px] text-[var(--ddt-text-muted)] leading-relaxed">
            已自动仅对锁定账号开启后台保活，其他未锁定小号照常后台降耗；也可直接在侧栏已登录账号右键切换锁定。
          </p>
        </div>

        <!-- Cursor Overlay & Compat Mode -->
        <div class="pt-2 border-t border-[var(--ddt-border)] space-y-2.5">
          <label class="flex items-center justify-between gap-3 cursor-pointer">
            <div>
              <div class="text-[12px] font-medium text-[var(--ddt-text-primary)]">
                在直播画布中绘制鼠标指针
              </div>
              <p class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                以 GPU 精灵层硬件合成游戏内鼠标指针（仅在鼠标移动时更新，锁定大号切去玩小号时自动隐藏防止串光）。
              </p>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] cursor-pointer shrink-0"
              :checked="prefs?.live_capture_cursor ?? true"
              @change="
                patchPref(
                  { live_capture_cursor: ($event.target as HTMLInputElement).checked },
                  ($event.target as HTMLInputElement).checked ? '已开启直播画布鼠标绘制' : '已隐藏直播画布鼠标'
                )
              "
            />
          </label>

          <label
            class="flex items-center justify-between gap-3 pt-2 border-t border-[var(--ddt-border)]"
            :class="liveCapture?.compat_override ? 'opacity-75 cursor-not-allowed' : 'cursor-pointer'"
          >
            <div>
              <div class="flex items-center gap-1.5 flex-wrap">
                <span class="text-[12px] font-medium text-[var(--ddt-text-primary)]">
                  直播兼容模式
                </span>
                <span
                  v-if="liveCapture?.compat_override"
                  class="px-1.5 py-0.5 rounded-[var(--ddt-radius-sm)] text-[10px] font-normal bg-[var(--ddt-accent-soft)] text-[var(--ddt-accent)]"
                >
                  启动参数 --compat-capture 已接管
                </span>
              </div>
              <p class="text-[10.5px] text-[var(--ddt-text-muted)] mt-0.5 leading-relaxed">
                默认关闭（保留高性能 DXGI Flip 模型，请优先使用 Windows 10 (WGC) 模式采集）。
              </p>
            </div>
            <input
              type="checkbox"
              class="w-4 h-4 accent-[var(--ddt-accent)] shrink-0"
              :class="liveCapture?.compat_override ? 'cursor-not-allowed' : 'cursor-pointer'"
              :disabled="Boolean(liveCapture?.compat_override)"
              :checked="liveCapture?.compat_mode ?? prefs?.live_capture_compat ?? false"
              @change="
                patchPref(
                  { live_capture_compat: ($event.target as HTMLInputElement).checked },
                  ($event.target as HTMLInputElement).checked
                    ? '已开启直播兼容模式（D3D11 DISCARD 单缓冲）'
                    : '已切回高性能 DXGI Flip 模型'
                )
              "
            />
          </label>
        </div>
      </div>
    </section>
  </div>
</template>
