import assert from 'node:assert/strict'
import { test } from 'node:test'

import {
  buildCitationSourceIndex,
  citationSourceTag,
  citationVersionLabel,
  documentReferenceKey,
  formatCitationLocator,
  normalizeSourceKind,
  sourceKindLabel,
  type TaggedKnowledgeReference,
} from './citationSources'

const publicReference: TaggedKnowledgeReference = {
  id: 'chunk-public',
  knowledge_id: 'doc-public',
  knowledge_title: 'PUBLIC_RELEASE_v3.md',
  knowledge_filename: 'PUBLIC_RELEASE_v3.md',
  knowledge_base_id: 'kb-public-1',
  chunk_index: 1,
  source_kind: 'PUBLIC',
  source_kind_label: '公共知识',
  source_ref: 'pub_ab12cd34ef56',
  source_label: '研发交付规范',
  source_locators: [{ type: 'pdf', page: 3 }],
  version: 3,
}

const projectReference: TaggedKnowledgeReference = {
  id: 'chunk-project',
  knowledge_id: 'doc-project',
  knowledge_title: 'PROJECT_A.md',
  knowledge_base_id: 'kb-private',
  chunk_index: 4,
  source_kind: 'PROJECT',
  source_kind_label: '项目知识',
  source_ref: 'kb-private',
  source_label: '星舟项目资料',
  source_locators: [{ type: 'docx', section: 2 }],
}

test('source kinds normalize case-insensitively and label in Chinese', () => {
  assert.equal(normalizeSourceKind('public'), 'PUBLIC')
  assert.equal(normalizeSourceKind('PROJECT'), 'PROJECT')
  assert.equal(normalizeSourceKind('unknown'), '')
  assert.equal(normalizeSourceKind(undefined), '')
  assert.equal(sourceKindLabel('PUBLIC'), '公共知识')
  assert.equal(sourceKindLabel('project'), '项目知识')
  assert.equal(sourceKindLabel(''), '')
})

test('citation source tag keeps public refs and labels', () => {
  const tag = citationSourceTag(publicReference)
  assert.deepEqual(tag, {
    kind: 'PUBLIC',
    kindLabel: '公共知识',
    ref: 'pub_ab12cd34ef56',
    label: '研发交付规范',
  })
  assert.equal(citationSourceTag(projectReference)?.kindLabel, '项目知识')
})

test('native citations without source fields have no tag at all', () => {
  assert.equal(citationSourceTag({ knowledge_id: 'doc-native' }), null)
  assert.equal(buildCitationSourceIndex([{ knowledge_id: 'doc-native' }]).size, 0)
})

test('the drawer index keys documents exactly like its grouping', () => {
  assert.equal(documentReferenceKey(publicReference), 'doc:doc-public')
  assert.equal(
    documentReferenceKey({ knowledge_base_id: 'kb-1', knowledge_title: '手册' }),
    'doc:kb-1:手册',
  )
  assert.equal(documentReferenceKey({}), '')

  const index = buildCitationSourceIndex([publicReference, projectReference])
  assert.deepEqual([...index.keys()].sort(), ['doc:doc-project', 'doc:doc-public'])
  assert.equal(index.get('doc:doc-public')?.kindLabel, '公共知识')
  assert.equal(index.get('doc:doc-public')?.label, '研发交付规范')
  assert.equal(index.get('doc:doc-public')?.locator, '第 3 页')
  assert.equal(index.get('doc:doc-public')?.version, 'v3')
  assert.equal(index.get('doc:doc-project')?.locator, '第 2 节')
  assert.equal(index.get('doc:doc-project')?.version, '')
})

test('locator labels prefer page/section and fall back to the chunk ordinal', () => {
  assert.equal(formatCitationLocator([{ type: 'pdf', page: 7 }]), '第 7 页')
  assert.equal(formatCitationLocator([{ type: 'docx', section: 1 }]), '第 1 节')
  assert.equal(formatCitationLocator([{ type: 'docx', block: 4 }]), '第 4 段')
  assert.equal(formatCitationLocator([{ type: 'slide', slide: 2 }]), '第 2 张幻灯片')
  assert.equal(
    formatCitationLocator([{ type: 'sheet', sheet: 'A', row_start: 4, row_end: 9 }]),
    '工作表 A，第 4-9 行',
  )
  assert.equal(formatCitationLocator([{ type: 'section', title: '发布基线' }]), '发布基线')
  assert.equal(formatCitationLocator([], 0), '片段 #1')
  assert.equal(formatCitationLocator(undefined, 2), '片段 #3')
  assert.equal(formatCitationLocator([], undefined), '')
})

test('citation version labels stay readable and tolerate a leading v', () => {
  assert.equal(citationVersionLabel({ version: 3 }), 'v3')
  assert.equal(citationVersionLabel({ version: 'v4' }), 'v4')
  assert.equal(citationVersionLabel({ source_version: 'R4' }), 'vR4')
  // Historical citations keep the file name from generation time, so the
  // original version stays visible after an in-place replace (AC10).
  assert.equal(citationVersionLabel({ knowledge_filename: 'PUBLIC_RELEASE_v3.md' }), 'v3')
  assert.equal(citationVersionLabel({ knowledge_filename: 'PUBLIC_RELEASE_v4.md' }), 'v4')
  assert.equal(citationVersionLabel({ knowledge_filename: 'PROJECT_A.md' }), '')
  assert.equal(citationVersionLabel({}), '')
})
