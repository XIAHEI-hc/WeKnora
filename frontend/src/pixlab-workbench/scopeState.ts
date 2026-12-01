import { ref, type Ref } from 'vue'

import { REASK_LABEL, RETRY_LABEL } from './messages'

/**
 * Scope-related notices raised by the chat session and rendered in the
 * workbench range strip. Keeping them in a module-level ref lets the strip live
 * outside the chat view (NativeProjectApp) without threading props through the
 * native platform shell.
 */
export type WorkbenchScopeNoticeKind =
  | 'scope_changed'
  | 'retrieval_unavailable'
  | 'redacted_history'

export interface WorkbenchScopeNotice {
  kind: WorkbenchScopeNoticeKind
  message: string
  /** Button text: re-ask after a scope change, or retry a failed retrieval. */
  actionLabel: string
}

const NOTICE_PRIORITY: Record<WorkbenchScopeNoticeKind, number> = {
  scope_changed: 3,
  retrieval_unavailable: 3,
  redacted_history: 1,
}

const notice = ref<WorkbenchScopeNotice | null>(null)
let actionHandler: (() => void) | null = null

export function getWorkbenchScopeNotice(): Ref<WorkbenchScopeNotice | null> {
  return notice
}

/** A stronger live-turn notice is not overwritten by the redaction history hint. */
export function showWorkbenchScopeNotice(next: WorkbenchScopeNotice): void {
  const current = notice.value
  if (current && NOTICE_PRIORITY[current.kind] > NOTICE_PRIORITY[next.kind]) return
  notice.value = { ...next }
}

/** Clear a specific notice kind, or every notice when omitted. */
export function clearWorkbenchScopeNotice(kind?: WorkbenchScopeNoticeKind): void {
  if (!kind || notice.value?.kind === kind) notice.value = null
}

export function registerWorkbenchScopeAction(handler: () => void): () => void {
  actionHandler = handler
  return () => {
    if (actionHandler === handler) actionHandler = null
  }
}

/** The strip's single button: re-ask/retry the last question in the current scope. */
export function triggerWorkbenchScopeAction(): boolean {
  if (!notice.value || !actionHandler) return false
  actionHandler()
  return true
}

export function noticeActionLabel(kind: WorkbenchScopeNoticeKind): string {
  return kind === 'retrieval_unavailable' ? RETRY_LABEL : REASK_LABEL
}

/** Test/route-teardown hook: no state may leak between workbench projects. */
export function resetWorkbenchScopeNoticeState(): void {
  notice.value = null
  actionHandler = null
}
