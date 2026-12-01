import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  buildUploadPlanRows,
  chooseUploadPlanTarget,
  collectUploadPlanSelection,
  extensionOf,
  folderOfRelativePath,
  type UploadPlanRowInput,
} from './documentUpdate.ts'
import type { UploadPlanItem } from '@/api/knowledge-base'

function planItem(overrides: Partial<UploadPlanItem>): UploadPlanItem {
  return {
    clientId: 'c1',
    relativePath: 'specs/spec.md',
    fileName: 'spec.md',
    folderPath: 'specs',
    action: 'create',
    verification: 'no_match',
    sizeMatches: true,
    candidates: [],
    ...overrides,
  }
}

function entry(plan: UploadPlanItem, name = 'spec.md'): UploadPlanRowInput {
  const file = new File(['content'], name)
  return { clientId: plan.clientId, file, size: file.size, plan }
}

test('new files start selected, unchanged files do not', () => {
  const rows = buildUploadPlanRows([
    entry(planItem({ clientId: 'a', action: 'create' })),
    entry(planItem({ clientId: 'b', action: 'replace', documentId: 'doc-1', canReplace: true }), 'spec-v2.md'),
    entry(planItem({ clientId: 'c', action: 'unchanged', documentId: 'doc-2' })),
    entry(planItem({ clientId: 'd', action: 'ambiguous', candidates: [{ id: 'doc-3', fileName: 'x.md', folderPath: '', fileSize: 1 }] })),
  ])
  assert.deepEqual(rows.map(row => row.selected), [true, true, false, false])
  assert.equal(rows[1]!.targetDocumentId, 'doc-1')
  assert.equal(rows[3]!.action, 'ambiguous')
})

test('a replacement the user may not perform degrades to a new upload', () => {
  const [row] = buildUploadPlanRows([
    entry(planItem({ action: 'replace', documentId: 'doc-9', canReplace: false })),
  ])
  assert.equal(row!.action, 'create')
  assert.equal(row!.selected, true)
  assert.equal(row!.targetDocumentId, '')
})

test('choosing an ambiguous target commits it as a replacement', () => {
  const [ambiguous] = buildUploadPlanRows([
    entry(planItem({
      action: 'ambiguous',
      candidates: [
        { id: 'doc-a', fileName: 'spec.md', folderPath: 'one', fileHash: 'hash-a', fileSize: 10 },
        { id: 'doc-b', fileName: 'spec.md', folderPath: 'two', fileHash: 'hash-b', fileSize: 20 },
      ],
    })),
  ])
  const chosen = chooseUploadPlanTarget(ambiguous!, 'doc-b')
  assert.equal(chosen.action, 'replace')
  assert.equal(chosen.selected, true)
  assert.equal(chosen.targetFileHash, 'hash-b')
  assert.equal(chosen.targetName, 'spec.md')

  const cleared = chooseUploadPlanTarget(ambiguous!, 'doc-missing')
  assert.equal(cleared.targetDocumentId, '')
  assert.equal(cleared.selected, false)
})

test('collecting a selection never silently overwrites an unresolved ambiguity', () => {
  const rows = buildUploadPlanRows([
    entry(planItem({ clientId: 'a', action: 'create' }), 'new.md'),
    entry(planItem({ clientId: 'b', action: 'replace', documentId: 'doc-1', documentFileHash: 'hash-1', canReplace: true })),
    entry(planItem({ clientId: 'c', action: 'unchanged', documentId: 'doc-2' })),
    entry(planItem({ clientId: 'd', action: 'ambiguous', candidates: [] })),
  ])
  const selection = collectUploadPlanSelection(rows)
  assert.equal(selection.creates.length, 1)
  assert.equal(selection.creates[0]!.name, 'new.md')
  assert.equal(selection.replacements.length, 1)
  assert.deepEqual(
    {
      documentId: selection.replacements[0]!.documentId,
      expectedFileHash: selection.replacements[0]!.expectedFileHash,
      folderPath: selection.replacements[0]!.folderPath,
    },
    { documentId: 'doc-1', expectedFileHash: 'hash-1', folderPath: 'specs' },
  )
  assert.equal(selection.skipped, 2, 'unchanged and unresolved ambiguous rows are skipped')
})

test('an explicitly unchecked replacement is skipped', () => {
  const rows = buildUploadPlanRows([
    entry(planItem({ action: 'replace', documentId: 'doc-1', canReplace: true })),
  ])
  rows[0]!.selected = false
  const selection = collectUploadPlanSelection(rows)
  assert.equal(selection.replacements.length, 0)
  assert.equal(selection.skipped, 1)
})

test('relative path helpers keep the knowledge base root at the root', () => {
  assert.equal(folderOfRelativePath('specs/api.md'), 'specs')
  assert.equal(folderOfRelativePath('specs/nested/api.md'), 'specs/nested')
  assert.equal(folderOfRelativePath('api.md'), '')
  assert.equal(folderOfRelativePath(''), '')
  assert.equal(extensionOf('Report.PDF'), 'pdf')
  assert.equal(extensionOf('Makefile'), '')
})
