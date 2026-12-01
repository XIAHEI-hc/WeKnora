import type { SourceLocator } from '@/utils/sourceLocator'

import type { WorkbenchSourceKind } from './api'

/** Human labels for the two source scopes. Text and color are both rendered. */
export const PUBLIC_SOURCE_LABEL = '公共知识'
export const PROJECT_SOURCE_LABEL = '项目知识'

/**
 * A knowledge reference shape tolerant of both native citations and the
 * knowledge-spaces additions. The drawer groups documents through these fields,
 * so the module must not require the new ones.
 */
export interface TaggedKnowledgeReference {
  id?: string
  chunk_ids?: string[]
  knowledge_id?: string
  knowledge_title?: string
  knowledge_filename?: string
  knowledge_base_id?: string
  chunk_index?: number
  chunk_type?: string
  content?: string
  knowledge_source?: string
  source_locators?: unknown[]
  /** Added by usePixLabChatSession for citations from the workbench API. */
  source_kind?: string
  source_kind_label?: string
  source_ref?: string
  source_label?: string
  version?: string | number
  source_version?: string | number
}

export interface CitationSourceTag {
  kind: WorkbenchSourceKind
  kindLabel: string
  /** Logical public source id, or the private KB id for PROJECT sources. */
  ref: string
  label: string
}

/** Extra annotation shown next to a cited document in the references drawer. */
export interface CitationSourceMeta extends CitationSourceTag {
  locator: string
  version: string
}

export function normalizeSourceKind(raw: unknown): WorkbenchSourceKind | '' {
  const value = String(raw ?? '').trim().toUpperCase()
  if (value === 'PUBLIC') return 'PUBLIC'
  if (value === 'PROJECT') return 'PROJECT'
  return ''
}

export function sourceKindLabel(kind: unknown): string {
  const normalized = normalizeSourceKind(kind)
  if (normalized === 'PUBLIC') return PUBLIC_SOURCE_LABEL
  if (normalized === 'PROJECT') return PROJECT_SOURCE_LABEL
  return ''
}

/**
 * Version label for a citation that recorded the document revision it read.
 * Stored citations keep the file name from generation time, so a version token
 * in it (e.g. `PUBLIC_RELEASE_v3.md`) still identifies the original revision
 * after the file was replaced in place.
 */
export function citationVersionLabel(reference: TaggedKnowledgeReference): string {
  const raw = reference.version ?? reference.source_version
  if (raw !== undefined && raw !== null && raw !== '') {
    const value = String(raw).trim()
    if (value) return value.toLowerCase().startsWith('v') ? value : `v${value}`
  }
  const fromFileName = /(?:^|[_\-.])v(\d+)(?=[_.\-]|$)/i.exec(
    String(reference.knowledge_filename || reference.knowledge_title || ''),
  )
  return fromFileName ? `v${fromFileName[1]}` : ''
}

function locatorRowLabel(locator: SourceLocator): string {
  if (!locator.row_start) return ''
  const end = locator.row_end && locator.row_end !== locator.row_start ? `-${locator.row_end}` : ''
  return `第 ${locator.row_start}${end} 行`
}

/**
 * Human locator ("第 3 页", "第 2 节", "工作表 A，第 4-9 行", "片段 #2").
 * Page numbers are used first; documents without pagination fall back to
 * section/block or the chunk ordinal, matching contract §10.
 */
export function formatCitationLocator(
  locators: unknown,
  chunkIndex?: number,
): string {
  const list = Array.isArray(locators) ? locators : []
  for (const raw of list) {
    if (!raw || typeof raw !== 'object') continue
    const locator = raw as SourceLocator
    switch (locator.type) {
      case 'pdf':
        if (locator.page) return `第 ${locator.page} 页`
        break
      case 'docx':
        if (locator.section) return `第 ${locator.section} 节`
        if (locator.block) return `第 ${locator.block} 段`
        break
      case 'slide':
        if (locator.slide) return `第 ${locator.slide} 张幻灯片`
        break
      case 'sheet': {
        if (!locator.sheet) break
        const rows = locatorRowLabel(locator)
        return rows ? `工作表 ${locator.sheet}，${rows}` : `工作表 ${locator.sheet}`
      }
      case 'section':
        if (locator.title) return String(locator.title)
        if (locator.section) return `第 ${locator.section} 节`
        break
      default:
        break
    }
  }
  const index = Number(chunkIndex)
  if (Number.isInteger(index) && index >= 0) return `片段 #${index + 1}`
  return ''
}

/** Grouping key the references drawer builds for one cited document. */
export function documentReferenceKey(reference: TaggedKnowledgeReference): string {
  const chunkId = reference.id !== reference.knowledge_id ? reference.id : reference.chunk_ids?.[0]
  const documentKey =
    reference.knowledge_id ||
    [reference.knowledge_base_id, reference.knowledge_title || reference.knowledge_filename]
      .filter(Boolean)
      .join(':') ||
    chunkId ||
    ''
  return documentKey ? `doc:${documentKey}` : ''
}

/** Source annotation for one reference, or null for native references. */
export function citationSourceTag(
  reference: TaggedKnowledgeReference,
): CitationSourceTag | null {
  const kind = normalizeSourceKind(reference.source_kind)
  if (!kind) return null
  return {
    kind,
    kindLabel: String(reference.source_kind_label || '').trim() || sourceKindLabel(kind),
    ref: String(reference.source_ref || '').trim(),
    label: String(reference.source_label || '').trim(),
  }
}

/**
 * Index the source annotation by the drawer's document key. References without
 * `source_kind` (native WeKnora citations, older servers) contribute nothing, so
 * the drawer keeps its existing behavior there.
 */
export function buildCitationSourceIndex(
  references: TaggedKnowledgeReference[] | null | undefined,
): Map<string, CitationSourceMeta> {
  const index = new Map<string, CitationSourceMeta>()
  for (const reference of Array.isArray(references) ? references : []) {
    if (!reference) continue
    const tag = citationSourceTag(reference)
    if (!tag) continue
    const key = documentReferenceKey(reference)
    if (!key) continue
    const meta: CitationSourceMeta = {
      ...tag,
      locator: formatCitationLocator(reference.source_locators, reference.chunk_index),
      version: citationVersionLabel(reference),
    }
    const existing = index.get(key)
    if (!existing) {
      index.set(key, meta)
      continue
    }
    index.set(key, {
      ...existing,
      ref: existing.ref || meta.ref,
      label: existing.label || meta.label,
      locator: existing.locator || meta.locator,
      version: existing.version || meta.version,
    })
  }
  return index
}
