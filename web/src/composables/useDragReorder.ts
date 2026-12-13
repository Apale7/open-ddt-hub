import { computed, onBeforeUnmount, ref, type Ref } from 'vue'

export type DragKind = 'none' | 'group' | 'account' | 'session'

export interface GroupDropTarget {
  groupId: string
  position: 'before' | 'after'
}

export interface UseDragReorderOptions {
  containerRef: Ref<HTMLElement | null>
  sessionContainerRef?: Ref<HTMLElement | null>
  getGroupIds: () => string[]
  getGroupAccountIds: (groupId: string) => string[]
  getSessionIds?: () => string[]
  isDisabled: () => boolean
  isSessionDisabled?: () => boolean
  onCommitGroups: (orderedIds: string[]) => Promise<void>
  onCommitAccounts: (groupId: string, orderedIds: string[]) => Promise<void>
  onCommitSessions?: (orderedIds: string[]) => Promise<void>
  onDropSessionOutside?: (sessionId: string) => Promise<void>
}

const DRAG_THRESHOLD_PX = 5
const EDGE_SCROLL_ZONE_PX = 36
const EDGE_SCROLL_MAX_STEP = 10

function isInteractiveTarget(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false
  return Boolean(target.closest('button, input, select, textarea, a'))
}

function pointInRect(x: number, y: number, r: DOMRect): boolean {
  return x >= r.left && x <= r.right && y >= r.top && y <= r.bottom
}

/**
 * Pointer-based drag-and-drop reordering for both Launchpad (grid + sections)
 * and Sidebar Explorer (tree headers + rows), preserving click/dblclick/middle-click behavior.
 */
export function useDragReorder(opts: UseDragReorderOptions) {
  const dragKind = ref<DragKind>('none')
  const dragGroupId = ref('')
  const dragAccountId = ref('')
  const dragSessionId = ref('')
  const groupDropTarget = ref<GroupDropTarget | null>(null)
  const accPreviewIds = ref<string[] | null>(null)
  const sessionPreviewIds = ref<string[] | null>(null)
  const sessionOutside = ref(false)
  const ghostLabel = ref('')
  const ghostPos = ref({ x: 0, y: 0 })

  const isDragging = computed(() => dragKind.value !== 'none')

  let pending: {
    kind: 'group' | 'account' | 'session'
    groupId: string
    accountId: string
    sessionId: string
    label: string
    startX: number
    startY: number
    lastX: number
    lastY: number
    activated: boolean
    pointerId: number
    capture: HTMLElement | null
  } | null = null

  let suppressClick = false
  let suppressTimer: number | undefined
  let autoScrollRaf: number | undefined
  let movePreviewRaf: number | undefined

  function markSuppressClick() {
    suppressClick = true
    window.clearTimeout(suppressTimer)
    suppressTimer = window.setTimeout(() => {
      suppressClick = false
    }, 90)
  }

  function shouldSuppressClick(): boolean {
    return suppressClick || dragKind.value !== 'none'
  }

  function stopAutoScroll() {
    if (autoScrollRaf !== undefined) {
      window.cancelAnimationFrame(autoScrollRaf)
      autoScrollRaf = undefined
    }
    if (movePreviewRaf !== undefined) {
      window.cancelAnimationFrame(movePreviewRaf)
      movePreviewRaf = undefined
    }
  }

  function activeScrollContainer(): HTMLElement | null {
    if (!pending) return null
    return pending.kind === 'session' ? (opts.sessionContainerRef?.value ?? null) : opts.containerRef.value
  }

  function tickAutoScroll() {
    autoScrollRaf = undefined
    if (!pending || !pending.activated || sessionOutside.value) return
    const container = activeScrollContainer()
    if (!container) return

    const rect = container.getBoundingClientRect()
    const y = pending.lastY
    let delta = 0
    if (y < rect.top + EDGE_SCROLL_ZONE_PX) {
      const ratio = Math.min(1, (rect.top + EDGE_SCROLL_ZONE_PX - y) / EDGE_SCROLL_ZONE_PX)
      delta = -Math.max(2, Math.round(EDGE_SCROLL_MAX_STEP * ratio))
    } else if (y > rect.bottom - EDGE_SCROLL_ZONE_PX) {
      const ratio = Math.min(1, (y - (rect.bottom - EDGE_SCROLL_ZONE_PX)) / EDGE_SCROLL_ZONE_PX)
      delta = Math.max(2, Math.round(EDGE_SCROLL_MAX_STEP * ratio))
    }

    if (delta !== 0) {
      const prev = container.scrollTop
      container.scrollTop += delta
      if (container.scrollTop !== prev) {
        if (pending.kind === 'group') {
          updateGroupDropTarget(pending.lastY)
        } else if (pending.kind === 'account') {
          updateAccountPreview(pending.lastX, pending.lastY)
        } else {
          updateSessionPreview(pending.lastX, pending.lastY)
        }
      }
      autoScrollRaf = window.requestAnimationFrame(tickAutoScroll)
    }
  }

  function ensureAutoScroll() {
    if (autoScrollRaf === undefined) {
      autoScrollRaf = window.requestAnimationFrame(tickAutoScroll)
    }
  }

  function updateGroupDropTarget(clientY: number) {
    const container = opts.containerRef.value
    if (!container || !pending) return
    const els = Array.from(container.querySelectorAll<HTMLElement>('[data-drag-group-el]'))
    if (els.length < 2) {
      groupDropTarget.value = null
      return
    }

    let insertIdx = els.length
    for (let i = 0; i < els.length; i++) {
      const rc = els[i].getBoundingClientRect()
      const mid = rc.top + rc.height / 2
      if (clientY < mid) {
        insertIdx = i
        break
      }
    }

    const originIdx = els.findIndex((el) => el.dataset.dragGroupEl === pending?.groupId)
    if (originIdx >= 0 && (insertIdx === originIdx || insertIdx === originIdx + 1)) {
      groupDropTarget.value = null
      return
    }

    if (insertIdx < els.length) {
      const targetId = els[insertIdx].dataset.dragGroupEl || ''
      groupDropTarget.value = targetId ? { groupId: targetId, position: 'before' } : null
    } else {
      const lastId = els[els.length - 1].dataset.dragGroupEl || ''
      groupDropTarget.value = lastId ? { groupId: lastId, position: 'after' } : null
    }
  }

  function updateListPreview(
    container: HTMLElement | null | undefined,
    selector: string,
    getId: (el: HTMLElement) => string,
    draggedId: string,
    previewRef: Ref<string[] | null>,
    clientX: number,
    clientY: number
  ) {
    if (!container || !previewRef.value || !draggedId) return
    const els = Array.from(container.querySelectorAll<HTMLElement>(selector))
    if (els.length < 2) return

    const draggedEl = els.find((el) => getId(el) === draggedId)
    if (draggedEl && pointInRect(clientX, clientY, draggedEl.getBoundingClientRect())) {
      return
    }

    let hoveredId = ''
    for (const el of els) {
      const id = getId(el)
      if (!id || id === draggedId) continue
      if (pointInRect(clientX, clientY, el.getBoundingClientRect())) {
        hoveredId = id
        break
      }
    }
    if (!hoveredId) return

    const list = [...previewRef.value]
    const fromIdx = list.indexOf(draggedId)
    const toIdx = list.indexOf(hoveredId)
    if (fromIdx < 0 || toIdx < 0 || fromIdx === toIdx) return

    list.splice(fromIdx, 1)
    list.splice(toIdx, 0, draggedId)
    previewRef.value = list
  }

  function updateAccountPreview(clientX: number, clientY: number) {
    if (!pending) return
    updateListPreview(
      opts.containerRef.value,
      `[data-drag-acc-group="${CSS.escape(pending.groupId)}"]`,
      (el) => el.dataset.accId || '',
      pending.accountId,
      accPreviewIds,
      clientX,
      clientY
    )
  }

  function updateSessionPreview(clientX: number, clientY: number) {
    if (!pending || sessionOutside.value) return
    updateListPreview(
      opts.sessionContainerRef?.value,
      '[data-session-id]',
      (el) => el.dataset.sessionId || '',
      pending.sessionId,
      sessionPreviewIds,
      clientX,
      clientY
    )
  }

  function outsideSessionList(x: number, y: number) {
    const el = opts.sessionContainerRef?.value
    if (!opts.onDropSessionOutside || !el) return false
    const bounds = el.getBoundingClientRect()
    return x < bounds.left || x >= bounds.right || y < bounds.top || y >= bounds.bottom
  }

  function captureSessionPointer(el: HTMLElement) {
    if (!pending || !el.setPointerCapture) return
    try {
      el.setPointerCapture(pending.pointerId)
      pending.capture = el
    } catch {
      // Some WebViews reject capture after the pointer has already been released.
      // Window listeners still handle drops inside the sidebar.
    }
  }

  function onLostCapture(ev: PointerEvent) {
    if (pending?.capture === ev.target && pending?.pointerId === ev.pointerId) onPointerCancel()
  }

  function detachListeners() {
    window.removeEventListener('pointermove', onPointerMove)
    window.removeEventListener('pointerup', onPointerUp)
    window.removeEventListener('pointercancel', onPointerCancel)
    window.removeEventListener('blur', onPointerCancel)
    window.removeEventListener('keydown', onDragKeydown, true)
    window.removeEventListener('lostpointercapture', onLostCapture, true)
  }

  function resetState() {
    stopAutoScroll()
    detachListeners()
    if (pending?.capture?.hasPointerCapture(pending.pointerId)) {
      pending.capture.releasePointerCapture(pending.pointerId)
    }
    pending = null
    dragKind.value = 'none'
    dragGroupId.value = ''
    dragAccountId.value = ''
    dragSessionId.value = ''
    groupDropTarget.value = null
    accPreviewIds.value = null
    sessionPreviewIds.value = null
    sessionOutside.value = false
    ghostLabel.value = ''
    document.body.style.cursor = ''
  }

  function onDragKeydown(ev: KeyboardEvent) {
    if (ev.key === 'Escape' && pending) {
      ev.preventDefault()
      ev.stopImmediatePropagation()
      markSuppressClick()
      resetState()
    }
  }

  function onPointerMove(ev: PointerEvent) {
    if (!pending || ev.pointerId !== pending.pointerId) return
    if (pending.kind === 'session' && !(ev.buttons & 1)) {
      onPointerCancel()
      return
    }
    pending.lastX = ev.clientX
    pending.lastY = ev.clientY

    if (!pending.activated) {
      const dist = Math.hypot(ev.clientX - pending.startX, ev.clientY - pending.startY)
      if (dist < DRAG_THRESHOLD_PX) return

      pending.activated = true
      dragKind.value = pending.kind
      dragGroupId.value = pending.groupId
      dragAccountId.value = pending.accountId
      dragSessionId.value = pending.sessionId
      ghostLabel.value = pending.label
      if (pending.kind === 'account') {
        accPreviewIds.value = opts.getGroupAccountIds(pending.groupId)
      } else if (pending.kind === 'session' && opts.getSessionIds) {
        sessionPreviewIds.value = opts.getSessionIds()
        // Capture on the stable list before Vue moves/reorders a row. Keep the
        // initial capture on the row itself so an ordinary click still activates it.
        const list = opts.sessionContainerRef?.value
        if (list) captureSessionPointer(list)
      }
      window.getSelection()?.removeAllRanges()
      document.body.style.cursor = 'grabbing'
    }

    ghostPos.value = { x: ev.clientX, y: ev.clientY }
    if (pending.kind === 'session') {
      const outside = outsideSessionList(ev.clientX, ev.clientY)
      if (outside && !sessionOutside.value) {
        sessionPreviewIds.value = opts.getSessionIds?.() ?? null
        stopAutoScroll()
      }
      sessionOutside.value = outside
      if (outside) return
    }
    ensureAutoScroll()
    if (movePreviewRaf === undefined) {
      movePreviewRaf = window.requestAnimationFrame(() => {
        movePreviewRaf = undefined
        if (!pending || !pending.activated) return
        if (pending.kind === 'group') {
          updateGroupDropTarget(pending.lastY)
        } else if (pending.kind === 'account') {
          updateAccountPreview(pending.lastX, pending.lastY)
        } else {
          updateSessionPreview(pending.lastX, pending.lastY)
        }
      })
    }
  }

  async function onPointerUp(ev: PointerEvent) {
    const cur = pending
    if (!cur || cur.pointerId !== ev.pointerId) return
    if (cur.kind === 'session' && (ev.button !== 0 || opts.isSessionDisabled?.() || !opts.sessionContainerRef?.value?.clientHeight)) {
      onPointerCancel()
      return
    }
    // The release can be delivered before the last animation frame or without
    // a final pointermove, especially across the native game / WebView boundary.
    const detach = cur.kind === 'session' && outsideSessionList(ev.clientX, ev.clientY)
    if (cur.activated && cur.kind === 'session' && !detach) {
      sessionOutside.value = false
      updateSessionPreview(ev.clientX, ev.clientY)
    }
    const dropTarget = groupDropTarget.value
    const preview = accPreviewIds.value ? [...accPreviewIds.value] : null
    const sessPreview = sessionPreviewIds.value ? [...sessionPreviewIds.value] : null
    const wasActivated = Boolean(cur?.activated)

    resetState()
    if (!wasActivated) return

    markSuppressClick()
    if (detach) {
      if (opts.getSessionIds?.().includes(cur.sessionId)) await opts.onDropSessionOutside?.(cur.sessionId)
      return
    }

    if (cur.kind === 'group' && dropTarget) {
      const current = opts.getGroupIds()
      const fromIdx = current.indexOf(cur.groupId)
      const targetIdx = current.indexOf(dropTarget.groupId)
      if (fromIdx >= 0 && targetIdx >= 0) {
        const rawInsert = dropTarget.position === 'before' ? targetIdx : targetIdx + 1
        const next = [...current]
        next.splice(fromIdx, 1)
        const adjustedInsert = fromIdx < rawInsert ? rawInsert - 1 : rawInsert
        next.splice(adjustedInsert, 0, cur.groupId)
        if (next.some((id, idx) => id !== current[idx])) {
          await opts.onCommitGroups(next)
        }
      }
      return
    }

    if (cur.kind === 'account' && preview) {
      const current = opts.getGroupAccountIds(cur.groupId)
      if (preview.length === current.length && preview.some((id, idx) => id !== current[idx])) {
        await opts.onCommitAccounts(cur.groupId, preview)
      }
      return
    }

    if (cur.kind === 'session' && sessPreview && opts.getSessionIds && opts.onCommitSessions) {
      const current = opts.getSessionIds()
      const valid = new Set(current)
      if (sessPreview.length === valid.size && sessPreview.every(id => valid.has(id)) && sessPreview.some((id, idx) => id !== current[idx])) {
        await opts.onCommitSessions(sessPreview)
      }
    }
  }

  function onPointerCancel(ev?: Event) {
    if (ev instanceof PointerEvent && pending?.pointerId !== ev.pointerId) return
    if (pending?.activated) {
      markSuppressClick()
    }
    resetState()
  }

  function startPending(
    ev: PointerEvent,
    kind: 'group' | 'account' | 'session',
    groupId: string,
    accountId: string,
    sessionId: string,
    label: string
  ) {
    if (ev.button !== 0 || !ev.isPrimary) return
    if (kind === 'session') {
      if (opts.isSessionDisabled?.()) return
      if (!opts.getSessionIds || (!opts.onDropSessionOutside && opts.getSessionIds().length < 2)) return
    } else {
      if (opts.isDisabled()) return
      if (kind === 'group' && opts.getGroupIds().length < 2) return
      if (kind === 'account' && opts.getGroupAccountIds(groupId).length < 2) return
    }
    if (isInteractiveTarget(ev.target) && !(kind === 'session' && ev.currentTarget instanceof HTMLButtonElement)) return

    resetState()
    pending = {
      kind,
      groupId,
      accountId,
      sessionId,
      label,
      startX: ev.clientX,
      startY: ev.clientY,
      lastX: ev.clientX,
      lastY: ev.clientY,
      activated: false,
      pointerId: ev.pointerId,
      capture: null,
    }
    ghostPos.value = { x: ev.clientX, y: ev.clientY }

    window.addEventListener('pointermove', onPointerMove)
    window.addEventListener('pointerup', onPointerUp)
    window.addEventListener('pointercancel', onPointerCancel)
    window.addEventListener('blur', onPointerCancel)
    window.addEventListener('keydown', onDragKeydown, true)
    if (kind === 'session' && ev.currentTarget instanceof HTMLElement) {
      window.addEventListener('lostpointercapture', onLostCapture, true)
      captureSessionPointer(ev.currentTarget)
    }
  }

  function onGroupPointerDown(ev: PointerEvent, groupId: string, label: string) {
    startPending(ev, 'group', groupId, '', '', label)
  }

  function onAccountPointerDown(ev: PointerEvent, groupId: string, accountId: string, label: string) {
    startPending(ev, 'account', groupId, accountId, '', label)
  }

  function onSessionPointerDown(ev: PointerEvent, sessionId: string, label: string) {
    startPending(ev, 'session', '', '', sessionId, label)
  }

  onBeforeUnmount(() => {
    window.clearTimeout(suppressTimer)
    resetState()
  })

  return {
    dragKind,
    dragGroupId,
    dragAccountId,
    dragSessionId,
    groupDropTarget,
    accPreviewIds,
    sessionPreviewIds,
    sessionOutside,
    ghostLabel,
    ghostPos,
    isDragging,
    shouldSuppressClick,
    onGroupPointerDown,
    onAccountPointerDown,
    onSessionPointerDown,
  }
}
