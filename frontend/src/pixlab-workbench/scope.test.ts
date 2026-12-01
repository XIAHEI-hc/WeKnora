import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { WorkbenchContext, WorkbenchSource } from './api'
import {
  coverageStatusOf,
  isScopeUnconfigured,
  isWorkbenchChatRoute,
  PARTIAL_SCOPE_NOTICE,
  shouldBlockChatForScope,
  summarizeWorkbenchScope,
  UNCONFIGURED_SCOPE_NOTICE,
} from './scope'

const privateSource: WorkbenchSource = {
  ref: 'kb-private',
  kind: 'PROJECT',
  label: '星舟项目资料',
  knowledge_base_id: 'kb-private',
  writable: true,
  document_count: 3,
  status: 'active',
}

const publicSource: WorkbenchSource = {
  ref: 'pub_ab12cd34ef56',
  kind: 'PUBLIC',
  label: '研发交付规范',
  knowledge_base_id: 'kb-public-1',
  writable: false,
  document_count: 2,
  status: 'active',
}

function readyContext(overrides: Partial<WorkbenchContext> = {}): WorkbenchContext {
  return {
    project_code: 'A',
    project_name: '星舟控制平台',
    knowledge_base: { id: 'kb-private', name: '星舟项目资料' },
    agent_id: 'builtin-quick-answer',
    capabilities: ['read', 'chat'],
    readiness: { parser: 'ready', retrieval: 'ready', chat: 'ready' },
    scope_revision: 8,
    sources: [privateSource, publicSource],
    coverage: { status: 'ready', failed_sources: [] },
    features: ['public_project_knowledge'],
    ...overrides,
  }
}

test('scope summary renders public/project counts and both source labels', () => {
  const summary = summarizeWorkbenchScope(readyContext())

  assert.equal(summary.rangeLabel, '公共知识 1 · 项目知识 1')
  assert.equal(summary.publicCount, 1)
  assert.equal(summary.projectCount, 1)
  assert.deepEqual(summary.publicSources.map((source) => source.label), ['研发交付规范'])
  assert.deepEqual(summary.projectSources.map((source) => source.label), ['星舟项目资料'])
  assert.deepEqual(summary.publicSources.map((source) => source.kindLabel), ['公共知识'])
  assert.deepEqual(summary.projectSources.map((source) => source.kindLabel), ['项目知识'])
  assert.equal(summary.publicSources[0]?.writable, false)
  assert.equal(summary.projectSources[0]?.writable, true)
  assert.equal(summary.coverageStatus, 'ready')
  assert.equal(summary.partialNotice, null)
  assert.equal(summary.scopeRevision, 8)
  assert.deepEqual(summary.features, ['public_project_knowledge'])
})

test('scope summary counts every authorized public source', () => {
  const secondPublic: WorkbenchSource = {
    ...publicSource,
    ref: 'pub_ffffffffffff',
    label: '交付术语表',
    knowledge_base_id: 'kb-public-2',
    document_count: 4,
  }
  const summary = summarizeWorkbenchScope(readyContext({
    sources: [privateSource, publicSource, secondPublic],
  }))

  assert.equal(summary.rangeLabel, '公共知识 2 · 项目知识 1')
  assert.deepEqual(summary.publicSources.map((source) => source.label), ['研发交付规范', '交付术语表'])
  assert.equal(summary.publicSources[1]?.documentCount, 4)
})

test('partial coverage exposes the banner and the failed source labels', () => {
  const summary = summarizeWorkbenchScope(readyContext({
    coverage: {
      status: 'partial',
      failed_sources: [
        { ref: 'pub_y', label: '交付术语表', reason: 'not_shared' },
        { ref: 'pub_z', label: '发布评审模板', reason: 'kb_missing' },
      ],
    },
  }))

  assert.equal(summary.coverageStatus, 'partial')
  assert.equal(summary.partialNotice, PARTIAL_SCOPE_NOTICE)
  assert.equal(PARTIAL_SCOPE_NOTICE, '部分来源暂不可用，仅依据可用来源作答')
  assert.deepEqual(summary.failedSourceLabels, ['交付术语表', '发布评审模板'])
  assert.deepEqual(summary.failedSources.map((source) => source.reasonLabel), [
    '未共享给本项目',
    '知识库不存在',
  ])
  assert.equal(summary.unconfiguredNotice, null)
})

test('unconfigured coverage replaces the chat range and carries the notice', () => {
  const context = readyContext({ coverage: { status: 'unconfigured', failed_sources: [] } })
  const summary = summarizeWorkbenchScope(context)

  assert.equal(summary.coverageStatus, 'unconfigured')
  assert.equal(summary.unconfiguredNotice, UNCONFIGURED_SCOPE_NOTICE)
  assert.equal(isScopeUnconfigured(context), true)
  assert.equal(shouldBlockChatForScope(context, 'pixlabProjectChat'), true)
  assert.equal(shouldBlockChatForScope(context, 'pixlabProjectNewChat'), true)
  assert.equal(shouldBlockChatForScope(context, 'pixlabProjectKnowledge'), false)
  assert.equal(shouldBlockChatForScope(readyContext(), 'pixlabProjectChat'), false)
})

test('chat routes are recognized by name only', () => {
  assert.equal(isWorkbenchChatRoute('pixlabProjectChat'), true)
  assert.equal(isWorkbenchChatRoute('pixlabProjectNewChat'), true)
  assert.equal(isWorkbenchChatRoute('pixlabProjectKnowledge'), false)
  assert.equal(isWorkbenchChatRoute(undefined), false)
})

test('servers without sources or coverage keep the old single-library behavior', () => {
  const legacyContext: WorkbenchContext = {
    project_code: 'A',
    project_name: '星舟控制平台',
    knowledge_base: { id: 'kb-private', name: '星舟项目资料' },
    agent_id: 'builtin-quick-answer',
    capabilities: ['read', 'chat'],
    readiness: { parser: 'ready', retrieval: 'ready', chat: 'ready' },
  }
  const summary = summarizeWorkbenchScope(legacyContext)

  assert.equal(summary.rangeLabel, '公共知识 0 · 项目知识 1')
  assert.equal(summary.hasScopeMetadata, false)
  assert.equal(summary.coverageStatus, 'ready')
  assert.equal(summary.partialNotice, null)
  assert.equal(summary.unconfiguredNotice, null)
  assert.equal(summary.scopeRevision, 0)
  assert.deepEqual(summary.features, [])
  assert.deepEqual(summary.projectSources.map((source) => source.label), ['星舟项目资料'])
  assert.equal(coverageStatusOf(null), 'ready')
  assert.equal(shouldBlockChatForScope(null, 'pixlabProjectChat'), false)
})

test('malformed source entries are skipped instead of breaking the strip', () => {
  const summary = summarizeWorkbenchScope(readyContext({
    sources: [
      { ref: 'public-without-kind', label: '坏数据' },
      publicSource,
      privateSource,
    ] as unknown as WorkbenchSource[],
  }))

  assert.equal(summary.sources.length, 2)
  assert.equal(summary.publicCount, 1)
  assert.equal(summary.projectCount, 1)
})
