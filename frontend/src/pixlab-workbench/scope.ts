import type {
  WorkbenchContext,
  WorkbenchCoverageStatus,
  WorkbenchFailedSource,
  WorkbenchSourceKind,
} from './api'
import { normalizeSourceKind, sourceKindLabel } from './citationSources'

/** Chat routes of the embedded workbench that must not mount before setup. */
export const WORKBENCH_CHAT_ROUTE_NAMES = ['pixlabProjectChat', 'pixlabProjectNewChat'] as const

export const PARTIAL_SCOPE_NOTICE = '部分来源暂不可用，仅依据可用来源作答'
export const UNCONFIGURED_SCOPE_NOTICE = '该项目知识服务尚未配置，完成配置后才能进行问答'

const FAILED_SOURCE_REASON_LABELS: Record<string, string> = {
  not_shared: '未共享给本项目',
  mapping_missing: '来源映射缺失',
  mapping_mismatch: '来源映射不匹配',
  kb_missing: '知识库不存在',
  archived: '已归档',
  binding_unavailable: '项目知识库不可用',
}

export interface ScopeSourceView {
  ref: string
  kind: WorkbenchSourceKind
  kindLabel: string
  label: string
  knowledgeBaseId: string
  writable: boolean
  documentCount: number
  status: string
}

export interface ScopeFailedSourceView {
  ref: string
  label: string
  reason: string
  reasonLabel: string
}

export interface WorkbenchScopeSummary {
  projectName: string
  /** `公共知识 N · 项目知识 M`, the workbench's range strip. */
  rangeLabel: string
  sources: ScopeSourceView[]
  projectSources: ScopeSourceView[]
  publicSources: ScopeSourceView[]
  projectCount: number
  publicCount: number
  coverageStatus: WorkbenchCoverageStatus
  failedSources: ScopeFailedSourceView[]
  failedSourceLabels: string[]
  partialNotice: string | null
  unconfiguredNotice: string | null
  scopeRevision: number
  features: string[]
  /** False for pre-knowledge-spaces servers that only send the private KB. */
  hasScopeMetadata: boolean
}

export function failedSourceReasonLabel(reason: unknown): string {
  const value = String(reason ?? '').trim()
  if (!value) return '不可用'
  return FAILED_SOURCE_REASON_LABELS[value] || value
}

/** Defensive read of the coverage status; absent/unknown means old-server ready. */
export function coverageStatusOf(
  context: WorkbenchContext | null | undefined,
): WorkbenchCoverageStatus {
  const status = String(context?.coverage?.status ?? '').trim()
  if (status === 'unconfigured') return 'unconfigured'
  if (status === 'partial') return 'partial'
  return 'ready'
}

export function isScopeUnconfigured(
  context: WorkbenchContext | null | undefined,
): boolean {
  return coverageStatusOf(context) === 'unconfigured'
}

export function isWorkbenchChatRoute(routeName: unknown): boolean {
  return typeof routeName === 'string' &&
    (WORKBENCH_CHAT_ROUTE_NAMES as readonly string[]).includes(routeName)
}

/** Unconfigured projects never mount the chat view (contract §6.1). */
export function shouldBlockChatForScope(
  context: WorkbenchContext | null | undefined,
  routeName: unknown,
): boolean {
  return isWorkbenchChatRoute(routeName) && isScopeUnconfigured(context)
}

function normalizeSource(raw: unknown, index: number): ScopeSourceView | null {
  if (!raw || typeof raw !== 'object') return null
  const source = raw as {
    ref?: unknown
    kind?: unknown
    label?: unknown
    knowledge_base_id?: unknown
    writable?: unknown
    document_count?: unknown
    status?: unknown
  }
  const kind = normalizeSourceKind(source.kind)
  if (!kind) return null
  const knowledgeBaseId = String(source.knowledge_base_id ?? '').trim()
  const ref = String(source.ref ?? '').trim() || knowledgeBaseId || `source-${index}`
  const label =
    String(source.label ?? '').trim() ||
    (kind === 'PUBLIC' ? `公共知识来源 ${index + 1}` : '项目知识库')
  return {
    ref,
    kind,
    kindLabel: sourceKindLabel(kind),
    label,
    knowledgeBaseId,
    writable: Boolean(source.writable),
    documentCount: Number.isFinite(Number(source.document_count))
      ? Number(source.document_count)
      : 0,
    status: String(source.status ?? '').trim(),
  }
}

function normalizeFailedSource(raw: unknown): ScopeFailedSourceView | null {
  if (!raw || typeof raw !== 'object') return null
  const failed = raw as Partial<WorkbenchFailedSource>
  const ref = String(failed.ref ?? '').trim()
  const label = String(failed.label ?? '').trim() || ref
  const reason = String(failed.reason ?? '').trim()
  if (!ref && !label) return null
  return { ref, label, reason, reasonLabel: failedSourceReasonLabel(reason) }
}

/**
 * The single place the workbench derives the visible knowledge range from the
 * context. Servers without `sources` (pre-knowledge-spaces) degrade to the one
 * private knowledge base, i.e. the old single-library behavior.
 */
export function summarizeWorkbenchScope(
  context: WorkbenchContext | null | undefined,
): WorkbenchScopeSummary {
  const rawSources = Array.isArray(context?.sources) ? context!.sources! : []
  const sources: ScopeSourceView[] = []
  rawSources.forEach((raw, index) => {
    const normalized = normalizeSource(raw, index)
    if (normalized) sources.push(normalized)
  })
  if (!sources.length && context?.knowledge_base?.id) {
    sources.push({
      ref: context.knowledge_base.id,
      kind: 'PROJECT',
      kindLabel: sourceKindLabel('PROJECT'),
      label: context.knowledge_base.name || '项目知识库',
      knowledgeBaseId: context.knowledge_base.id,
      writable: true,
      documentCount: 0,
      status: 'active',
    })
  }

  const projectSources = sources.filter((source) => source.kind === 'PROJECT')
  const publicSources = sources.filter((source) => source.kind === 'PUBLIC')
  const coverageStatus = coverageStatusOf(context)
  const rawFailed = context?.coverage?.failed_sources
  const failedSources = (Array.isArray(rawFailed) ? rawFailed : [])
    .map(normalizeFailedSource)
    .filter((source): source is ScopeFailedSourceView => source !== null)

  return {
    projectName: String(context?.project_name || context?.project_code || '').trim(),
    rangeLabel: `公共知识 ${publicSources.length} · 项目知识 ${projectSources.length}`,
    sources,
    projectSources,
    publicSources,
    projectCount: projectSources.length,
    publicCount: publicSources.length,
    coverageStatus,
    failedSources,
    failedSourceLabels: failedSources.map((source) => source.label),
    partialNotice: coverageStatus === 'partial' ? PARTIAL_SCOPE_NOTICE : null,
    unconfiguredNotice: coverageStatus === 'unconfigured' ? UNCONFIGURED_SCOPE_NOTICE : null,
    scopeRevision: Number.isFinite(Number(context?.scope_revision))
      ? Number(context?.scope_revision)
      : 0,
    features: Array.isArray(context?.features)
      ? context!.features!.filter((feature): feature is string => typeof feature === 'string')
      : [],
    hasScopeMetadata: Boolean(rawSources.length || context?.coverage),
  }
}
