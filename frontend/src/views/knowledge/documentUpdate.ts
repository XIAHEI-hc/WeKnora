/**
 * Shared types for the in-place document update flow.
 *
 * They live outside the dialogs because a Vue `<script setup>` block cannot
 * export values: both the page and the two dialogs need the same shapes, and the
 * page is what maps a card/list row onto a replace target.
 */
import type { UploadPlanAction, UploadPlanItem } from '@/api/knowledge-base'

export interface ReplaceTargetDocument {
  id: string
  file_name: string
  folder_path?: string
  file_type?: string
  file_size?: number
  file_hash?: string
  updated_at?: string
  title?: string
}

export interface UploadPlanRowInput {
  clientId: string
  file: File
  size: number
  plan: UploadPlanItem
}

/** One selectable row of the upload plan dialog. */
export interface UploadPlanRow {
  clientId: string
  file: File
  size: number
  plan: UploadPlanItem
  action: UploadPlanAction
  selected: boolean
  /** Target of a replace row, or the document chosen for an ambiguous row. */
  targetDocumentId: string
  targetFileHash?: string
  targetName?: string
}

/** The work the dialog hands back to the page. */
export interface UploadPlanSelection {
  creates: File[]
  replacements: Array<{
    file: File
    documentId: string
    expectedFileHash?: string
    relativePath: string
    /** Folder of the existing document, kept by the replacement. */
    folderPath: string
  }>
  skipped: number
}

/**
 * Turn the server plan into dialog rows.
 *
 * Two product rules live here so they are testable away from the DOM:
 *   - unchanged files start unselected (they will not be re-uploaded);
 *   - a replacement the principal is not allowed to perform degrades to a new
 *     upload instead of quietly touching somebody else's document.
 */
export function buildUploadPlanRows(entries: UploadPlanRowInput[]): UploadPlanRow[] {
  return entries.map((entry) => {
    const { plan } = entry
    const row: UploadPlanRow = {
      clientId: entry.clientId,
      file: entry.file,
      size: entry.size,
      plan,
      action: plan.action,
      selected: plan.action === 'create' || plan.action === 'replace',
      targetDocumentId: plan.action === 'replace' || plan.action === 'unchanged'
        ? (plan.documentId || '')
        : '',
      targetFileHash: plan.documentFileHash,
      targetName: plan.fileName,
    }
    if (row.action === 'replace' && plan.canReplace === false) {
      row.action = 'create'
      row.selected = true
      row.targetDocumentId = ''
      row.targetFileHash = undefined
    }
    return row
  })
}

/**
 * Pick the document an ambiguous row should update. Choosing a candidate commits
 * the row as a replacement; an unknown id clears the selection so the row falls
 * back to "skip".
 */
export function chooseUploadPlanTarget(row: UploadPlanRow, documentId: string): UploadPlanRow {
  const candidate = row.plan.candidates.find((item) => item.id === documentId)
  if (!candidate) {
    return { ...row, targetDocumentId: '', selected: false }
  }
  return {
    ...row,
    action: 'replace',
    selected: true,
    targetDocumentId: candidate.id,
    targetFileHash: candidate.fileHash,
    targetName: candidate.fileName,
  }
}

/**
 * Split the dialog selection into the two upload paths. Anything unchecked, still
 * ambiguous, or unchanged is counted as skipped — never silently overwritten.
 */
export function collectUploadPlanSelection(
  rows: readonly UploadPlanRow[],
  folderOf: (relativePath: string) => string = folderOfRelativePath,
): UploadPlanSelection {
  const selection: UploadPlanSelection = { creates: [], replacements: [], skipped: 0 }
  for (const row of rows) {
    if (!row.selected || row.action === 'unchanged') {
      selection.skipped += 1
      continue
    }
    if (row.action === 'replace' && row.targetDocumentId) {
      selection.replacements.push({
        file: row.file,
        documentId: row.targetDocumentId,
        expectedFileHash: row.targetFileHash,
        relativePath: row.plan.relativePath,
        folderPath: folderOf(row.plan.relativePath),
      })
      continue
    }
    if (row.action === 'create') {
      selection.creates.push(row.file)
      continue
    }
    selection.skipped += 1
  }
  return selection
}

/** Folder part of a folder-qualified relative path; '' for the knowledge base root. */
export function folderOfRelativePath(relativePath: string): string {
  const normalized = (relativePath || '').replace(/\\/g, '/')
  const index = normalized.lastIndexOf('/')
  return index > 0 ? normalized.slice(0, index) : ''
}

/** Lower-case extension without the dot, or '' when the name has none. */
export function extensionOf(name: string): string {
  const index = (name || '').lastIndexOf('.')
  return index > 0 ? name.slice(index + 1).toLowerCase() : ''
}
