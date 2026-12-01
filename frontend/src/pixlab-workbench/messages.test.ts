import assert from 'node:assert/strict'
import { test } from 'node:test'

import { WorkbenchApiError, type WorkbenchContext, type WorkbenchMessage } from './api'
import {
  describeWorkbenchStreamError,
  isRedactedWorkbenchMessage,
  mapStreamKnowledgeReference,
  mapWorkbenchCitation,
  mapWorkbenchMessage,
  NO_HIT_HINT,
  REDACTED_MESSAGE_PLACEHOLDER,
  REASK_LABEL,
  RETRIEVAL_UNAVAILABLE_MESSAGE,
  RETRY_LABEL,
  SCOPE_CHANGED_MESSAGE,
  SCOPE_INTERRUPTED_MESSAGE,
} from './messages'

const context: WorkbenchContext = {
  project_code: 'A',
  project_name: '星舟控制平台',
  knowledge_base: { id: 'kb-private', name: '星舟项目资料' },
  agent_id: 'builtin-quick-answer',
  capabilities: ['read', 'chat'],
  readiness: { parser: 'ready', retrieval: 'ready', chat: 'ready' },
  scope_revision: 8,
  sources: [
    {
      ref: 'kb-private',
      kind: 'PROJECT',
      label: '星舟项目资料',
      knowledge_base_id: 'kb-private',
      writable: true,
      document_count: 3,
      status: 'active',
    },
    {
      ref: 'pub_ab12cd34ef56',
      kind: 'PUBLIC',
      label: '研发交付规范',
      knowledge_base_id: 'kb-public-1',
      writable: false,
      document_count: 2,
      status: 'active',
    },
  ],
  coverage: { status: 'ready', failed_sources: [] },
  features: ['public_project_knowledge'],
}

function assistantMessage(overrides: Partial<WorkbenchMessage> = {}): WorkbenchMessage {
  return {
    id: 'assistant-1',
    role: 'assistant',
    content: '发布评审需要准备材料清单。',
    completed: true,
    citations: [],
    created_at: '2026-12-01T10:00:00Z',
    updated_at: '2026-12-01T10:00:00Z',
    ...overrides,
  }
}

test('redacted messages hide the body and every citation', () => {
  const message = assistantMessage({
    content: '泄露的正文 PUB-R3-731',
    visibility: 'redacted_scope_changed',
    citations: [
      {
        id: 'chunk-1',
        document_id: 'doc-1',
        document_title: 'PUBLIC_RELEASE_v3.md',
        document_file_name: 'PUBLIC_RELEASE_v3.md',
        content: '公共正文',
        chunk_index: 0,
        start_at: 0,
        end_at: 10,
        source_kind: 'PUBLIC',
        source_ref: 'pub_ab12cd34ef56',
        source_label: '研发交付规范',
        knowledge_base_id: 'kb-public-1',
      },
    ],
  })
  const mapped = mapWorkbenchMessage(message, { context })

  assert.equal(isRedactedWorkbenchMessage(message), true)
  assert.equal(mapped.pixlab_redacted, true)
  assert.equal(mapped.content, REDACTED_MESSAGE_PLACEHOLDER)
  assert.match(mapped.content, /按当前范围重新提问/)
  assert.equal(mapped.content.includes('泄露的正文'), false)
  assert.deepEqual(mapped.citations, [])
  assert.deepEqual(mapped.knowledge_references, [])
  assert.equal(mapped.visibility, 'redacted_scope_changed')
})

test('null content is treated as a redacted answer even without the visibility field', () => {
  const message = assistantMessage({ content: null, citations: [] })
  const mapped = mapWorkbenchMessage(message, { context })

  assert.equal(isRedactedWorkbenchMessage(message), true)
  assert.equal(mapped.content, REDACTED_MESSAGE_PLACEHOLDER)
  assert.equal(mapped.pixlab_redacted, true)
})

test('user messages are never collapsed by redaction markers', () => {
  const message = assistantMessage({ role: 'user', content: '用户问题' })
  const mapped = mapWorkbenchMessage(message, { context })

  assert.equal(isRedactedWorkbenchMessage(message), false)
  assert.equal(mapped.content, '用户问题')
  assert.equal(mapped.pixlab_redacted, undefined)
})

test('public and project citations carry source kind, ref and label', () => {
  const publicReference = mapWorkbenchCitation({
    id: 'chunk-public',
    document_id: 'doc-public',
    document_title: 'PUBLIC_RELEASE_v3.md',
    document_file_name: 'PUBLIC_RELEASE_v3.md',
    content: 'PUB-R3-731 在 2.1 节',
    chunk_index: 1,
    start_at: 0,
    end_at: 12,
    source_kind: 'PUBLIC',
    source_ref: 'pub_ab12cd34ef56',
    source_label: '研发交付规范',
    knowledge_base_id: 'kb-public-1',
  }, { context, fallbackKnowledgeBaseId: 'kb-private' })
  const projectReference = mapWorkbenchCitation({
    id: 'chunk-project',
    document_id: 'doc-project',
    document_title: 'PROJECT_A.md',
    document_file_name: 'PROJECT_A.md',
    content: 'ONLY-A-257',
    chunk_index: 0,
    start_at: 0,
    end_at: 9,
    source_kind: 'PROJECT',
    source_ref: 'kb-private',
    source_label: '星舟项目资料',
    knowledge_base_id: 'kb-private',
  }, { context, fallbackKnowledgeBaseId: 'kb-private' })

  assert.equal(publicReference.source_kind, 'PUBLIC')
  assert.equal(publicReference.source_kind_label, '公共知识')
  assert.equal(publicReference.source_ref, 'pub_ab12cd34ef56')
  assert.equal(publicReference.source_label, '研发交付规范')
  assert.equal(publicReference.knowledge_base_id, 'kb-public-1')
  assert.equal(publicReference.knowledge_id, 'doc-public')
  assert.equal(publicReference.knowledge_title, 'PUBLIC_RELEASE_v3.md')

  assert.equal(projectReference.source_kind, 'PROJECT')
  assert.equal(projectReference.source_kind_label, '项目知识')
  assert.equal(projectReference.source_label, '星舟项目资料')
  assert.equal(projectReference.knowledge_base_id, 'kb-private')
})

test('missing source labels are resolved from the active context sources', () => {
  const reference = mapWorkbenchCitation({
    id: 'chunk-public',
    document_id: 'doc-public',
    document_title: 'PUBLIC_RELEASE_v3.md',
    document_file_name: 'PUBLIC_RELEASE_v3.md',
    content: 'PUB-R3-731',
    chunk_index: 0,
    start_at: 0,
    end_at: 8,
    source_kind: 'PUBLIC',
    source_ref: 'pub_ab12cd34ef56',
    knowledge_base_id: 'kb-public-1',
  }, { context })

  assert.equal(reference.source_label, '研发交付规范')
})

test('native references without source fields keep the previous mapping', () => {
  const message = assistantMessage({
    citations: [{
      id: 'chunk-legacy',
      document_id: 'doc-legacy',
      document_title: '旧文档',
      document_file_name: 'legacy.md',
      content: '旧引用',
      chunk_index: 2,
      start_at: 0,
      end_at: 3,
    }],
  })
  const mapped = mapWorkbenchMessage(message, { fallbackKnowledgeBaseId: 'kb-private' })
  const reference = mapped.knowledge_references?.[0]

  assert.equal(mapped.content, '发布评审需要准备材料清单。')
  assert.equal(mapped.pixlab_redacted, undefined)
  assert.equal(mapped.pixlab_no_hit, undefined)
  assert.equal(mapped.isAgentMode, false)
  assert.equal(mapped.isRagMode, true)
  assert.equal(reference?.knowledge_id, 'doc-legacy')
  assert.equal(reference?.knowledge_title, '旧文档')
  assert.equal(reference?.knowledge_base_id, 'kb-private')
  assert.equal(reference?.source_kind, undefined)
  assert.equal(reference?.source_kind_label, undefined)
})

test('old servers with no scope metadata never annotate citations', () => {
  const legacyContext: WorkbenchContext = {
    project_code: 'A',
    project_name: '星舟控制平台',
    knowledge_base: { id: 'kb-private', name: '星舟项目资料' },
    agent_id: 'builtin-quick-answer',
    capabilities: ['read', 'chat'],
    readiness: { parser: 'ready', retrieval: 'ready', chat: 'ready' },
  }
  const reference = mapWorkbenchCitation({
    id: 'chunk-1',
    document_id: 'doc-1',
    document_title: '旧文档',
    document_file_name: 'legacy.md',
    content: '旧引用',
    chunk_index: 0,
    start_at: 0,
    end_at: 3,
    knowledge_base_id: 'kb-private',
  }, { context: legacyContext })

  assert.equal(reference.source_kind, undefined)
  assert.equal(reference.source_kind_label, undefined)
  assert.equal(reference.knowledge_base_id, 'kb-private')
})

test('a completed answer without citations marks the ready-scope no-hit state', () => {
  const mapped = mapWorkbenchMessage(
    assistantMessage({ content: '抱歉，我暂时无法回答这个问题。' }),
    { context },
  )

  assert.equal(mapped.pixlab_no_hit, true)
  assert.equal(mapped.content.endsWith(NO_HIT_HINT), true)
  assert.equal(NO_HIT_HINT, '没有找到依据')
})

test('the no-hit hint is not added under partial coverage or when already present', () => {
  const partial = mapWorkbenchMessage(
    assistantMessage({ content: '仅依据可用来源作答。' }),
    { context: { ...context, coverage: { status: 'partial', failed_sources: [] } } },
  )
  assert.equal(partial.pixlab_no_hit, undefined)
  assert.equal(partial.content.includes(NO_HIT_HINT), false)

  const alreadyHinted = mapWorkbenchMessage(
    assistantMessage({ content: `没有找到依据，请补充资料。` }),
    { context },
  )
  assert.equal(alreadyHinted.pixlab_no_hit, undefined)
  assert.equal(alreadyHinted.content.split(NO_HIT_HINT).length - 1, 1)
})

test('answers with citations never get the no-hit hint', () => {
  const mapped = mapWorkbenchMessage(assistantMessage({
    citations: [{
      id: 'chunk-1',
      document_id: 'doc-1',
      document_title: 'PUBLIC_RELEASE_v3.md',
      document_file_name: 'PUBLIC_RELEASE_v3.md',
      content: 'PUB-R3-731',
      chunk_index: 0,
      start_at: 0,
      end_at: 8,
      source_kind: 'PUBLIC',
      source_ref: 'pub_ab12cd34ef56',
      knowledge_base_id: 'kb-public-1',
    }],
  }), { context })

  assert.equal(mapped.pixlab_no_hit, undefined)
  assert.equal(mapped.content.includes(NO_HIT_HINT), false)
})

test('coverage and sources_used are carried onto the mapped message', () => {
  const mapped = mapWorkbenchMessage(assistantMessage({
    coverage: 'partial',
    sources_used: [{ kind: 'PUBLIC', ref: 'pub_ab12cd34ef56', label: '研发交付规范' }],
    failed_sources: [{ ref: 'pub_y', label: '交付术语表', reason: 'not_shared' }],
  }), { context })

  assert.equal(mapped.coverage, 'partial')
  assert.deepEqual(mapped.sources_used, [
    { kind: 'PUBLIC', ref: 'pub_ab12cd34ef56', label: '研发交付规范' },
  ])
  assert.deepEqual(mapped.failed_sources, [
    { ref: 'pub_y', label: '交付术语表', reason: 'not_shared' },
  ])
})

test('an all-failed answer shows the retryable retrieval-unavailable state', () => {
  const mapped = mapWorkbenchMessage(assistantMessage({
    content: '抱歉，我暂时无法回答这个问题。',
    coverage: 'all_failed',
    failed_sources: [
      { ref: 'pub_ab12cd34ef56', label: '研发交付规范', reason: 'not_shared' },
    ],
  }), { context })

  assert.equal(mapped.pixlab_all_failed, true)
  assert.equal(mapped.pixlab_no_hit, undefined)
  assert.equal(mapped.content.endsWith(RETRIEVAL_UNAVAILABLE_MESSAGE), true)
  assert.equal(mapped.content.includes(NO_HIT_HINT), false)
})

test('live stream references are annotated like stored citations', () => {
  const pub = mapStreamKnowledgeReference({
    id: 'chunk-1',
    knowledge_id: 'doc-1',
    knowledge_title: 'PUBLIC_RELEASE_v3.md',
    content: 'PUB-R3-731',
    chunk_index: 0,
    source_kind: 'PUBLIC',
    source_ref: 'pub_ab12cd34ef56',
    source_label: '研发交付规范',
    knowledge_base_id: 'kb-public-1',
  }, { context })
  const legacy = mapStreamKnowledgeReference({
    id: 'chunk-2',
    knowledge_id: 'doc-private',
    knowledge_title: 'PROJECT_A.md',
    content: 'ONLY-A-257',
    chunk_index: 1,
  }, { context, fallbackKnowledgeBaseId: 'kb-private' })

  assert.equal(pub.source_kind_label, '公共知识')
  assert.equal(pub.source_label, '研发交付规范')
  assert.equal(pub.knowledge_base_id, 'kb-public-1')

  assert.equal(legacy.source_kind_label, undefined)
  assert.equal(legacy.knowledge_base_id, 'kb-private')
})

test('stream failures map to scope-change, retrieval and generic states', () => {
  assert.deepEqual(describeWorkbenchStreamError(
    new WorkbenchApiError(503, 'SCOPE_UNAVAILABLE', 'no scope'),
  ), { kind: 'retrieval_unavailable', message: RETRIEVAL_UNAVAILABLE_MESSAGE })
  assert.equal(RETRIEVAL_UNAVAILABLE_MESSAGE, '检索暂不可用，可重试')

  assert.deepEqual(describeWorkbenchStreamError(
    new WorkbenchApiError(409, 'SESSION_SCOPE_MISMATCH', 'session'),
  ), { kind: 'scope_changed', message: SCOPE_CHANGED_MESSAGE })

  assert.deepEqual(describeWorkbenchStreamError(
    new WorkbenchApiError(502, 'STREAM_INTERRUPTED', 'closed'),
  ), { kind: 'scope_changed', message: SCOPE_INTERRUPTED_MESSAGE })

  const generic = describeWorkbenchStreamError(
    new WorkbenchApiError(500, 'INTERNAL', 'boom'),
  )
  assert.equal(generic.kind, 'generic')
  assert.equal(generic.message, 'boom')

  assert.equal(REASK_LABEL, '按当前权限重新提问')
  assert.equal(RETRY_LABEL, '重试')
})
