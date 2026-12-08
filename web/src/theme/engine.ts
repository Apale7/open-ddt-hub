import type { AppState } from '../types'

const USER_STYLE_ID = 'ddt-user-theme'
const RUNTIME_TWEAK_ID = 'ddt-runtime-tweaks'

let lastLoadedCSSKey = ''
let cachedUserCSS = ''
let pendingFetchKey = ''
let lastRuntimeTweaksKey = ''

const SCALED_SURFACE_VARS = [
  '--ddt-bg-toolbar',
  '--ddt-bg-section-header',
  '--ddt-bg-section-header-hover',
  '--ddt-bg-panel',
  '--ddt-bg-card',
  '--ddt-bg-card-hover',
  '--ddt-bg-subtle',
  '--ddt-bg-menu',
] as const

function ensureStyleTag(id: string): HTMLStyleElement {
  let el = document.getElementById(id) as HTMLStyleElement | null
  if (!el) {
    el = document.createElement('style')
    el.id = id
    document.head.appendChild(el)
  }
  return el
}

function parseColorAlpha(rawColor: string): { r: number; g: number; b: number; a: number } | null {
  const s = rawColor.trim()
  const m = /^rgba?\(\s*([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)(?:\s*[,/]\s*([\d.]+%?))?\s*\)$/i.exec(s)
  if (!m) return null
  const r = Math.max(0, Math.min(255, Math.round(Number(m[1]))))
  const g = Math.max(0, Math.min(255, Math.round(Number(m[2]))))
  const b = Math.max(0, Math.min(255, Math.round(Number(m[3]))))
  let a = 1
  if (m[4]) {
    a = m[4].endsWith('%') ? parseFloat(m[4]) / 100 : parseFloat(m[4])
    if (Number.isNaN(a)) a = 1
  }
  return { r, g, b, a: Math.max(0, Math.min(1, a)) }
}

function resolveCSSColor(varName: string): { r: number; g: number; b: number; a: number } | null {
  const probe = document.createElement('div')
  probe.style.position = 'fixed'
  probe.style.left = '-9999px'
  probe.style.visibility = 'hidden'
  probe.style.backgroundColor = `var(${varName})`
  document.body.appendChild(probe)
  const resolved = getComputedStyle(probe).backgroundColor
  document.body.removeChild(probe)
  return parseColorAlpha(resolved)
}

function applyRuntimeTweaks(state: AppState | null, allowWallpaper: boolean) {
  const tweakEl = ensureStyleTag(RUNTIME_TWEAK_ID)
  const prefs = state?.preferences
  const wall = state?.theme?.wallpaper
  const scope = prefs?.theme_wallpaper_scope === 'sidebar' ? 'sidebar' : 'global'
  const inLaunchpad = (state?.sessions?.length ?? 0) === 0
  const hasWallpaper = Boolean(allowWallpaper && wall?.exists && !(scope === 'sidebar' && inLaunchpad))

  const blurPx = Math.max(0, Math.min(24, prefs?.theme_wallpaper_blur ?? 0))
  const dimPct = Math.max(0, Math.min(85, prefs?.theme_wallpaper_dim ?? 25))
  const surfPct = Math.max(35, Math.min(100, prefs?.theme_surface_opacity ?? 86))
  const tweaksKey = hasWallpaper
    ? `1|${lastLoadedCSSKey}|${state?.theme?.active_id || 'light'}|${state?.theme?.active_mode || 'light'}|${state?.theme?.revision || 0}|${wall?.version || 1}|${blurPx}|${dimPct}|${surfPct}`
    : '0'

  if (tweaksKey === lastRuntimeTweaksKey) {
    return
  }
  lastRuntimeTweaksKey = tweaksKey

  document.documentElement.classList.toggle('has-ddt-wallpaper', hasWallpaper)

  if (!hasWallpaper) {
    if (tweakEl.textContent !== '') {
      tweakEl.textContent = ''
    }
    return
  }

  // Clear previous bg overrides before reading base theme colors so repeated slider moves don't compound alpha!
  tweakEl.textContent = ''

  const lines: string[] = [
    `--ddt-wallpaper: url('/api/theme/wallpaper?v=${wall?.version || 1}');`,
    `--ddt-wallpaper-blur: ${blurPx}px;`,
    `--ddt-wallpaper-dim: ${(dimPct / 100).toFixed(2)};`,
    `--ddt-bg-app: transparent;`,
    `--ddt-bg-workbench: transparent;`,
  ]

  if (surfPct < 100) {
    const scale = surfPct / 100
    lines.push(`--ddt-card-blur: ${surfPct <= 95 ? 10 : 0}px;`)
    for (const v of SCALED_SURFACE_VARS) {
      const rgba = resolveCSSColor(v)
      if (rgba) {
        const nextAlpha = Math.max(0.08, Math.min(1, rgba.a * scale))
        lines.push(`${v}: rgba(${rgba.r}, ${rgba.g}, ${rgba.b}, ${nextAlpha.toFixed(3)});`)
      }
    }
  }

  tweakEl.textContent = `:root {\n  ${lines.join('\n  ')}\n}\n`
}

export async function syncAppTheme(
  state: AppState | null,
  options: { allowCustomCSS: boolean; allowWallpaper: boolean }
): Promise<void> {
  if (!state?.theme) {
    document.documentElement.dataset.ddtMode = 'light'
    applyRuntimeTweaks(state, false)
    return
  }

  document.documentElement.dataset.ddtMode = state.theme.active_mode === 'dark' ? 'dark' : 'light'

  if (!options.allowCustomCSS) {
    const userEl = document.getElementById(USER_STYLE_ID)
    if (userEl) userEl.textContent = ''
    applyRuntimeTweaks(state, false)
    return
  }

  const key = `${state.theme.active_id}:${state.theme.revision}`
  if (key !== lastLoadedCSSKey && pendingFetchKey !== key) {
    pendingFetchKey = key
    try {
      if (state.theme.active_id === 'light') {
        cachedUserCSS = ''
        lastLoadedCSSKey = key
      } else {
        const res = await fetch(`/api/theme/css?rev=${state.theme.revision}`, { cache: 'no-store' })
        if (res.ok) {
          cachedUserCSS = await res.text()
          lastLoadedCSSKey = key
        }
      }
    } catch {
      // keep existing style on transient fetch error
    } finally {
      if (pendingFetchKey === key) {
        pendingFetchKey = ''
      }
    }
  }

  const userEl = ensureStyleTag(USER_STYLE_ID)
  if (userEl.textContent !== cachedUserCSS) {
    userEl.textContent = cachedUserCSS
  }

  applyRuntimeTweaks(state, options.allowWallpaper)
}
