import { api } from '../api'
import type { AppState } from '../types'

export interface StateStreamOptions {
  url: string
  /** Disconnect SSE while document.hidden (recommended for auxiliary windows). */
  disconnectWhenHidden?: boolean
  /** Invoked whenever a non-stale AppState arrives from SSE or GET /api/state. */
  onState: (next: AppState) => void
  /** Optional one-shot hook invoked after the initial GET /api/state succeeds in start(). */
  onInitialState?: (initial: AppState) => void
}

export interface StateStreamController {
  start: () => Promise<AppState | null>
  syncNow: (opts?: { forceReconnect?: boolean }) => Promise<AppState | null>
  reconnect: (force?: boolean) => void
  stop: () => void
}

const MAX_RECONNECT_DELAY_MS = 5000
const CONNECTING_WATCHDOG_MS = 4500
const ERROR_RESYNC_DEBOUNCE_MS = 400
const PING_RESYNC_DEBOUNCE_MS = 300
const HEARTBEAT_WATCHDOG_CHECK_MS = 15000
const HEARTBEAT_STALE_MS = 45000
const FOCUS_STALE_MS = 20000

/**
 * Manages a resilient EventSource subscription to /api/events with:
 * - Monotonic state_rev filtering to reject out-of-order stale snapshots;
 * - Server heartbeat (`event: ping`) staleness detection & missed-revision catch-up;
 * - Automatic backoff reconnect whenever EventSource enters CLOSED or stalls in CONNECTING;
 * - Single-flight GET /api/state reconciliation on errors, focus/visibility/online recovery,
 *   and explicit caller-triggered syncNow() after stale-session mismatches.
 */
export function useStateStream(opts: StateStreamOptions): StateStreamController {
  let es: EventSource | null = null
  let disposed = false
  let started = false
  let lastStateRev = 0
  let lastServerActivityAt = 0
  let pendingPingRev = 0
  let reconnectAttempts = 0
  let reconnectTimer: number | undefined
  let connectingWatchdogTimer: number | undefined
  let heartbeatWatchdogTimer: number | undefined
  let errorResyncTimer: number | undefined
  let pingResyncTimer: number | undefined
  let resyncInFlight: Promise<AppState | null> | null = null
  let resyncTrailingRequested = false

  function clearTimers() {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = undefined
    window.clearTimeout(connectingWatchdogTimer)
    connectingWatchdogTimer = undefined
    window.clearInterval(heartbeatWatchdogTimer)
    heartbeatWatchdogTimer = undefined
    window.clearTimeout(errorResyncTimer)
    errorResyncTimer = undefined
    window.clearTimeout(pingResyncTimer)
    pingResyncTimer = undefined
  }

  function deliver(next: AppState | null | undefined) {
    if (disposed || !next) return
    const rev = typeof next.state_rev === 'number' && Number.isFinite(next.state_rev) ? next.state_rev : 0
    if (rev > 0 && rev < lastStateRev) {
      return
    }
    if (rev > lastStateRev) {
      lastStateRev = rev
    }
    opts.onState(next)
  }

  function disconnect() {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = undefined
    window.clearTimeout(connectingWatchdogTimer)
    connectingWatchdogTimer = undefined
    window.clearInterval(heartbeatWatchdogTimer)
    heartbeatWatchdogTimer = undefined
    if (es) {
      es.close()
      es = null
    }
  }

  function scheduleReconnect() {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    if (reconnectTimer !== undefined) return
    const delay = Math.min(MAX_RECONNECT_DELAY_MS, 1000 * Math.pow(2, Math.min(reconnectAttempts, 3)))
    reconnectAttempts++
    reconnectTimer = window.setTimeout(() => {
      reconnectTimer = undefined
      connect()
    }, delay)
  }

  function scheduleErrorResync() {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    if (errorResyncTimer !== undefined) return
    errorResyncTimer = window.setTimeout(() => {
      errorResyncTimer = undefined
      void fetchStateNow()
    }, ERROR_RESYNC_DEBOUNCE_MS)
  }

  function schedulePingCatchup() {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    if (pingResyncTimer !== undefined) return
    pingResyncTimer = window.setTimeout(() => {
      pingResyncTimer = undefined
      const targetRev = pendingPingRev
      pendingPingRev = 0
      if (!disposed && targetRev > lastStateRev) {
        void fetchStateNow()
      }
    }, PING_RESYNC_DEBOUNCE_MS)
  }

  function fetchStateNow(): Promise<AppState | null> {
    if (disposed) return Promise.resolve(null)
    if (resyncInFlight) {
      resyncTrailingRequested = true
      return resyncInFlight
    }
    resyncInFlight = api
      .getState()
      .then((s) => {
        deliver(s)
        return s
      })
      .catch(() => null)
      .finally(() => {
        resyncInFlight = null
        if (resyncTrailingRequested && !disposed) {
          resyncTrailingRequested = false
          void fetchStateNow()
        }
      })
    return resyncInFlight
  }

  function connect() {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    disconnect()

    const nextEs = new EventSource(opts.url)
    es = nextEs
    lastServerActivityAt = Date.now()

    heartbeatWatchdogTimer = window.setInterval(() => {
      if (es !== nextEs || disposed) return
      if (opts.disconnectWhenHidden && document.hidden) return
      if (Date.now() - lastServerActivityAt > HEARTBEAT_STALE_MS) {
        void syncNow({ forceReconnect: true })
      }
    }, HEARTBEAT_WATCHDOG_CHECK_MS)

    nextEs.onopen = () => {
      if (es !== nextEs || disposed) return
      lastServerActivityAt = Date.now()
      reconnectAttempts = 0
      window.clearTimeout(reconnectTimer)
      reconnectTimer = undefined
      window.clearTimeout(connectingWatchdogTimer)
      connectingWatchdogTimer = undefined
    }

    nextEs.addEventListener('state', (ev) => {
      if (es !== nextEs || disposed) return
      lastServerActivityAt = Date.now()
      reconnectAttempts = 0
      window.clearTimeout(connectingWatchdogTimer)
      connectingWatchdogTimer = undefined
      try {
        const next = JSON.parse((ev as MessageEvent).data) as AppState
        deliver(next)
      } catch {
        // ignore malformed frame
      }
    })

    nextEs.addEventListener('ping', (ev) => {
      if (es !== nextEs || disposed) return
      lastServerActivityAt = Date.now()
      reconnectAttempts = 0
      window.clearTimeout(connectingWatchdogTimer)
      connectingWatchdogTimer = undefined
      try {
        const payload = JSON.parse((ev as MessageEvent).data) as { state_rev?: number }
        const rev =
          typeof payload?.state_rev === 'number' && Number.isFinite(payload.state_rev) ? payload.state_rev : 0
        if (rev > lastStateRev) {
          if (rev > pendingPingRev) {
            pendingPingRev = rev
          }
          schedulePingCatchup()
        }
      } catch {
        // ignore malformed ping payload
      }
    })

    nextEs.onerror = () => {
      if (es !== nextEs || disposed) return
      if (opts.disconnectWhenHidden && document.hidden) {
        disconnect()
        return
      }
      scheduleErrorResync()
      if (nextEs.readyState === EventSource.CLOSED) {
        disconnect()
        scheduleReconnect()
        return
      }
      if (connectingWatchdogTimer === undefined) {
        connectingWatchdogTimer = window.setTimeout(() => {
          connectingWatchdogTimer = undefined
          if (es === nextEs && !disposed && nextEs.readyState !== EventSource.OPEN) {
            disconnect()
            scheduleReconnect()
          }
        }, CONNECTING_WATCHDOG_MS)
      }
    }
  }

  function reconnect(force = false) {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    if (force || !es || es.readyState !== EventSource.OPEN) {
      reconnectAttempts = 0
      connect()
    }
  }

  async function syncNow(syncOpts?: { forceReconnect?: boolean }): Promise<AppState | null> {
    if (disposed) return null
    if (!(opts.disconnectWhenHidden && document.hidden)) {
      if (syncOpts?.forceReconnect || !es || es.readyState !== EventSource.OPEN) {
        reconnect(Boolean(syncOpts?.forceReconnect))
      }
    }
    return fetchStateNow()
  }

  function onVisibilityChange() {
    if (disposed) return
    if (document.hidden) {
      if (opts.disconnectWhenHidden) {
        disconnect()
      }
      return
    }
    const stale = !es || es.readyState !== EventSource.OPEN || Date.now() - lastServerActivityAt > FOCUS_STALE_MS
    if (stale) {
      void syncNow({ forceReconnect: true })
    } else {
      void fetchStateNow()
    }
  }

  function onWindowFocus() {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    if (!es || es.readyState !== EventSource.OPEN || Date.now() - lastServerActivityAt > FOCUS_STALE_MS) {
      void syncNow({ forceReconnect: true })
    }
  }

  function onWindowOnline() {
    if (disposed) return
    if (opts.disconnectWhenHidden && document.hidden) return
    void syncNow({ forceReconnect: true })
  }

  async function start(): Promise<AppState | null> {
    if (disposed) return null
    if (!started) {
      started = true
      document.addEventListener('visibilitychange', onVisibilityChange)
      window.addEventListener('focus', onWindowFocus)
      window.addEventListener('online', onWindowOnline)
    }
    const initial = await fetchStateNow()
    if (initial && !disposed) {
      opts.onInitialState?.(initial)
    }
    if (!disposed) {
      connect()
    }
    return initial
  }

  function stop() {
    disposed = true
    clearTimers()
    disconnect()
    if (started) {
      started = false
      document.removeEventListener('visibilitychange', onVisibilityChange)
      window.removeEventListener('focus', onWindowFocus)
      window.removeEventListener('online', onWindowOnline)
    }
  }

  return {
    start,
    syncNow,
    reconnect,
    stop,
  }
}
