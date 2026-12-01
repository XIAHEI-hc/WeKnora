import {
  WorkbenchApiError,
  type WorkbenchCitation,
  type WorkbenchContext,
  type WorkbenchMessage,
  type WorkbenchMessageCoverage,
  type WorkbenchSourceKind,
  type WorkbenchSourceUsed,
  type WorkbenchFailedSource,
} from './api'
import { normalizeSourceKind, sourceKindLabel } from './citationSources'

/** Shown instead of the body of an answer collapsed by a scope change. */
export const REDACTED_MESSAGE_PLACEHOLDER =
  '该回答依赖的资料已不可用，可按当前范围重新提问'
/** A live answer was cancelled because the authorized range changed. */
export const SCOPE_CHANGED_MESSAGE =
  '知识范围已变更，作答已停止，可按当前权限重新提问'
/** Stream closed mid-answer; most often the authorization poll revoked it. */
export const SCOPE_INTERRUPTED_MESSAGE =
  '作答已中断，可能因知识范围变更，可按当前权限重新提问'
/** Every source failed: retrieval itself is unavailable, retry is allowed. */
export const RETRIEVAL_UNAVAILABLE_MESSAGE = '检索暂不可用，可重试'
/** Context is ready but this answer cited nothing. */
export const NO_HIT_HINT = '没有找到依据'
/** Call to action for a redacted or scope-changed answer. */
export const REASK_LABEL = '按当前权限重新提问'
/** Call to action when retrieval was unavailable. */
export const RETRY_LABEL = '重试'
/** History contains answers that are no longer readable. */
export const REDACTED_HISTORY_MESSAGE = '部分历史回答已因权限变更收起'

/** One citation as the native chat components consume it. */
export interface WorkbenchKnowledgeReference {
  id?: string
  knowledge_id?: string
  knowledge_title?: string
  knowledge_filename?: string
  knowledge_base_id?: string
  content?: string
  chunk_index?: number
  start_at?: number
  end_at?: number
  source_locators?: unknown[]
  /** Scope annotation; absent for native/old-server references. */
  source_kind?: WorkbenchSourceKind
  source_kind_label?: string
  source_ref?: string
  source_label?: string
  version?: string | number
}

/** A history row ready for the native chat renderer and references drawer. */
export type WorkbenchChatMessage = Omit<WorkbenchMessage, 'content' | 'citations'> & {
  content: string
  citations?: WorkbenchCitation[]
  knowledge_references?: WorkbenchKnowledgeReference[]
  is_completed?: boolean
  request_id?: string
  isAgentMode?: boolean
  isRagMode?: boolean
  /** True when the body was replaced by a redaction placeholder. */
  pixlab_redacted?: boolean
  /** True when the answer cited nothing although the scope was ready. */
  pixlab_no_hit?: boolean
  /** True when every source failed for this turn (retrieval unavailable). */
  pixlab_all_failed?: boolean
}

export interface MapMessageOptions {
  context?: WorkbenchContext | null
  /** Old single-library fallback used before `knowledge_base_id` was sent. */
  fallbackKnowledgeBaseId?: string
}

interface SourceAnnotation {
  kind: WorkbenchSourceKind
  kindLabel: string
  ref: string
  label: string
  knowledgeBaseId: string
}

function findContextSource(
  context: WorkbenchContext | null | undefined,
  candidates: { knowledge_base_id?: string; source_ref?: string },
) {
  const sources = Array.isArray(context?.sources) ? context!.sources! : []
  const knowledgeBaseId = String(candidates.knowledge_base_id ?? '').trim()
  if (knowledgeBaseId) {
    const byBase = sources.find(
      (source) => String(source?.knowledge_base_id ?? '').trim() === knowledgeBaseId,
    )
    if (byBase) return byBase
  }
  const sourceRef = String(candidates.source_ref ?? '').trim()
  if (sourceRef) {
    const byRef = sources.find((source) => String(source?.ref ?? '').trim() === sourceRef)
    if (byRef) return byRef
  }
  return undefined
}

function contextHasScopeMetadata(context: WorkbenchContext | null | undefined): boolean {
  return Boolean(
    (Array.isArray(context?.sources) && context!.sources!.length) ||
      context?.coverage ||
      (Array.isArray(context?.features) && context!.features!.length),
  )
}

/**
 * Resolve the scope annotation of a citation. Old servers (and native
 * references) provide no source fields, so the annotation stays absent and the
 * mapping remains the pre-knowledge-spaces one.
 */
function resolveSourceAnnotation(
  raw: {
    source_kind?: string
    source_ref?: string
    source_label?: string
    knowledge_base_id?: string
  },
  options: MapMessageOptions,
): SourceAnnotation | null {
  const explicitKind = normalizeSourceKind(raw.source_kind)
  const contextSource = findContextSource(options.context, raw)
  let kind = explicitKind || (contextSource ? normalizeSourceKind(contextSource.kind) : '')
  if (!kind && contextHasScopeMetadata(options.context)) {
    // A new-server citation lost its kind field: match the physical KB against
    // the known sources, otherwise treat the private knowledge base as PROJECT.
    const privateId = String(options.context?.knowledge_base?.id ?? '').trim()
    if (raw.knowledge_base_id && privateId && raw.knowledge_base_id === privateId) kind = 'PROJECT'
    else if (raw.knowledge_base_id && contextSource) kind = normalizeSourceKind(contextSource.kind)
  }
  if (!kind) return null
  const label = String(raw.source_label ?? '').trim() || String(contextSource?.label ?? '').trim()
  const ref = String(raw.source_ref ?? contextSource?.ref ?? '').trim()
  const knowledgeBaseId =
    String(raw.knowledge_base_id ?? '').trim() ||
    String(contextSource?.knowledge_base_id ?? '').trim() ||
    (kind === 'PROJECT' ? String(options.context?.knowledge_base?.id ?? options.fallbackKnowledgeBaseId ?? '') : '')
  return {
    kind,
    kindLabel: sourceKindLabel(kind),
    ref,
    label,
    knowledgeBaseId,
  }
}

function withAnnotation(
  reference: WorkbenchKnowledgeReference,
  annotation: SourceAnnotation | null,
  version?: string | number,
): WorkbenchKnowledgeReference {
  if (!annotation) return reference
  const knowledgeBaseId =
    String(reference.knowledge_base_id ?? '').trim() ||
    annotation.knowledgeBaseId ||
    undefined
  return {
    ...reference,
    source_kind: annotation.kind,
    source_kind_label: annotation.kindLabel,
    source_ref: annotation.ref || undefined,
    source_label: annotation.label || undefined,
    knowledge_base_id: knowledgeBaseId,
    ...(version === undefined || version === null || version === '' ? {} : { version }),
  }
}

/**
 * Without a source annotation the old single-library behavior is kept: every
 * reference belongs to the project's private knowledge base.
 */
function legacyKnowledgeBaseId(
  rawKnowledgeBaseId: string | undefined,
  options: MapMessageOptions,
): string | undefined {
  const explicit = String(rawKnowledgeBaseId ?? '').trim()
  if (explicit) return explicit
  return options.fallbackKnowledgeBaseId || undefined
}

/** Map one stored citation into the native knowledge-reference shape. */
export function mapWorkbenchCitation(
  citation: WorkbenchCitation,
  options: MapMessageOptions = {},
): WorkbenchKnowledgeReference {
  const annotation = resolveSourceAnnotation(
    {
      source_kind: citation.source_kind,
      source_ref: citation.source_ref,
      source_label: citation.source_label,
      knowledge_base_id: citation.knowledge_base_id,
    },
    options,
  )
  const reference: WorkbenchKnowledgeReference = {
    id: citation.id,
    knowledge_id: citation.document_id,
    knowledge_title: citation.document_title,
    knowledge_filename: citation.document_file_name,
    knowledge_base_id: annotation
      ? String(citation.knowledge_base_id ?? '').trim() || annotation.knowledgeBaseId || undefined
      : legacyKnowledgeBaseId(citation.knowledge_base_id, options),
    content: citation.content,
    chunk_index: citation.chunk_index,
    start_at: citation.start_at,
    end_at: citation.end_at,
    source_locators: citation.source_locators,
  }
  return withAnnotation(reference, annotation, citation.version)
}

/** Map a live-stream knowledge reference; same annotations as stored citations. */
export function mapStreamKnowledgeReference(
  reference: {
    id?: string
    knowledge_id?: string
    knowledge_title?: string
    knowledge_filename?: string
    knowledge_base_id?: string
    content?: string
    chunk_index?: number
    source_locators?: unknown[]
    source_kind?: string
    source_ref?: string
    source_label?: string
  },
  options: MapMessageOptions = {},
): WorkbenchKnowledgeReference {
  const annotation = resolveSourceAnnotation(reference, options)
  const mapped: WorkbenchKnowledgeReference = {
    id: reference.id,
    knowledge_id: reference.knowledge_id,
    knowledge_title: reference.knowledge_title,
    knowledge_filename: reference.knowledge_filename,
    knowledge_base_id: annotation
      ? String(reference.knowledge_base_id ?? '').trim() || annotation.knowledgeBaseId || undefined
      : legacyKnowledgeBaseId(reference.knowledge_base_id, options),
    content: reference.content,
    chunk_index: reference.chunk_index,
    source_locators: reference.source_locators,
  }
  return withAnnotation(mapped, annotation)
}

/** A stored answer the server collapsed because the readable scope changed. */
export function isRedactedWorkbenchMessage(message: {
  role?: string
  content?: string | null
  visibility?: string
} | null | undefined): boolean {
  if (!message || message.role !== 'assistant') return false
  const visibility = String(message.visibility ?? '').trim()
  if (visibility === 'redacted_scope_changed') return true
  // Tolerate future/redacted_<reason> markers and the null-body contract.
  return visibility.startsWith('redacted') || message.content === null || message.content === undefined
}

function contentAlreadySignalsNoHit(content: string): boolean {
  // The backend fallback text varies; only skip the hint when it already says
  // the exact phrase, so a fallback answer still gets the explicit marker.
  return content.includes(NO_HIT_HINT)
}

/**
 * The context is fully ready yet this completed answer cited nothing: the
 * backend fallback text is shown as-is and the hint marks it as a no-hit answer.
 */
export function shouldShowNoHitHint(
  message: WorkbenchMessage,
  references: WorkbenchKnowledgeReference[],
  context: WorkbenchContext | null | undefined,
): boolean {
  if (message.role !== 'assistant' || !message.completed) return false
  if (references.length > 0) return false
  const content = String(message.content ?? '').trim()
  if (!content) return false
  if (contentAlreadySignalsNoHit(content)) return false
  const answerCoverage = String(message.coverage ?? 'complete')
  if (answerCoverage === 'partial' || answerCoverage === 'all_failed') return false
  const contextStatus = String(context?.coverage?.status ?? 'ready')
  return contextStatus === 'ready'
}

/**
 * Convert a workbench history row into the native chat message. Redacted rows
 * lose their body and citations; scope metadata is carried through untouched.
 */
export function mapWorkbenchMessage(
  message: WorkbenchMessage,
  options: MapMessageOptions = {},
): WorkbenchChatMessage {
  const redacted = isRedactedWorkbenchMessage(message)
  const citations = redacted ? [] : Array.isArray(message.citations) ? message.citations : []
  const knowledgeReferences = citations.map((citation) =>
    mapWorkbenchCitation(citation, options),
  )
  let content = redacted
    ? REDACTED_MESSAGE_PLACEHOLDER
    : String(message.content ?? '')
  const allFailed =
    !redacted && String(message.coverage ?? '') === 'all_failed'
  if (allFailed && !content.includes(RETRIEVAL_UNAVAILABLE_MESSAGE)) {
    content = content.trim() ? `${content.trimEnd()}\n\n${RETRIEVAL_UNAVAILABLE_MESSAGE}` : RETRIEVAL_UNAVAILABLE_MESSAGE
  }
  const noHit = !redacted && !allFailed &&
    shouldShowNoHitHint(message, knowledgeReferences, options.context)
  if (noHit) content = `${content.trimEnd()}\n\n${NO_HIT_HINT}`
  return {
    ...message,
    content,
    citations,
    visibility:
      String(message.visibility ?? '').trim() ||
      (redacted ? 'redacted_scope_changed' : 'visible'),
    sources_used: Array.isArray(message.sources_used) ? message.sources_used : undefined,
    coverage: message.coverage,
    failed_sources: Array.isArray(message.failed_sources)
      ? message.failed_sources
      : undefined,
    knowledge_references: knowledgeReferences,
    is_completed: message.completed,
    request_id: message.id,
    isAgentMode: false,
    isRagMode: true,
    ...(redacted ? { pixlab_redacted: true } : {}),
    ...(noHit ? { pixlab_no_hit: true } : {}),
    ...(allFailed ? { pixlab_all_failed: true } : {}),
  } as WorkbenchChatMessage
}

export type WorkbenchStreamErrorKind =
  | 'scope_changed'
  | 'retrieval_unavailable'
  | 'generic'

export interface WorkbenchStreamErrorDescription {
  kind: WorkbenchStreamErrorKind
  message: string
}

/**
 * Classify an answers-stream failure into a user-facing state. A revoked
 * authorization closes the SSE stream without a terminal event, which surfaces
 * as STREAM_INTERRUPTED — that is the scope-change path in practice.
 */
export function describeWorkbenchStreamError(
  error: unknown,
): WorkbenchStreamErrorDescription {
  const code = error instanceof WorkbenchApiError ? String(error.code || '') : ''
  if (code === 'SCOPE_UNAVAILABLE' || code === 'RETRIEVAL_UNAVAILABLE') {
    return { kind: 'retrieval_unavailable', message: RETRIEVAL_UNAVAILABLE_MESSAGE }
  }
  if (
    code === 'SESSION_SCOPE_MISMATCH' ||
    code === 'SCOPE_REVISION_CONFLICT' ||
    code === 'BINDING_CHANGED' ||
    code === 'BINDING_NOT_READY'
  ) {
    return { kind: 'scope_changed', message: SCOPE_CHANGED_MESSAGE }
  }
  if (code === 'STREAM_INTERRUPTED' || code === 'STREAM_UNAVAILABLE') {
    return { kind: 'scope_changed', message: SCOPE_INTERRUPTED_MESSAGE }
  }
  return {
    kind: 'generic',
    message:
      error instanceof WorkbenchApiError
        ? error.message
        : error instanceof Error
          ? error.message
          : '问答服务暂时不可用',
  }
}

/** Types re-exported for consumers that map messages and references together. */
export type { WorkbenchFailedSource, WorkbenchSourceUsed }
