import assert from 'node:assert/strict'
import { beforeEach, test } from 'node:test'

import { REASK_LABEL, RETRY_LABEL } from './messages'
import {
  clearWorkbenchScopeNotice,
  getWorkbenchScopeNotice,
  noticeActionLabel,
  registerWorkbenchScopeAction,
  resetWorkbenchScopeNoticeState,
  showWorkbenchScopeNotice,
  triggerWorkbenchScopeAction,
} from './scopeState'

beforeEach(() => {
  resetWorkbenchScopeNoticeState()
})

test('a live scope-change notice replaces the redaction history hint', () => {
  showWorkbenchScopeNotice({
    kind: 'redacted_history',
    message: '部分历史回答已因权限变更收起',
    actionLabel: REASK_LABEL,
  })
  assert.equal(getWorkbenchScopeNotice().value?.kind, 'redacted_history')

  showWorkbenchScopeNotice({
    kind: 'scope_changed',
    message: '知识范围已变更，作答已停止，可按当前权限重新提问',
    actionLabel: REASK_LABEL,
  })
  assert.equal(getWorkbenchScopeNotice().value?.kind, 'scope_changed')
})

test('a historical redaction hint never overwrites a live turn notice', () => {
  showWorkbenchScopeNotice({
    kind: 'retrieval_unavailable',
    message: '检索暂不可用，可重试',
    actionLabel: RETRY_LABEL,
  })
  showWorkbenchScopeNotice({
    kind: 'redacted_history',
    message: '部分历史回答已因权限变更收起',
    actionLabel: REASK_LABEL,
  })

  assert.equal(getWorkbenchScopeNotice().value?.kind, 'retrieval_unavailable')
})

test('clearing is scoped to one notice kind', () => {
  showWorkbenchScopeNotice({
    kind: 'scope_changed',
    message: 'range changed',
    actionLabel: REASK_LABEL,
  })
  clearWorkbenchScopeNotice('redacted_history')
  assert.notEqual(getWorkbenchScopeNotice().value, null)

  clearWorkbenchScopeNotice('scope_changed')
  assert.equal(getWorkbenchScopeNotice().value, null)
})

test('the range strip action re-asks through the registered handler', () => {
  let calls = 0
  const dispose = registerWorkbenchScopeAction(() => { calls += 1 })

  assert.equal(triggerWorkbenchScopeAction(), false, 'no notice, no action')

  showWorkbenchScopeNotice({
    kind: 'scope_changed',
    message: 'range changed',
    actionLabel: REASK_LABEL,
  })
  assert.equal(triggerWorkbenchScopeAction(), true)
  assert.equal(calls, 1)

  dispose()
  assert.equal(triggerWorkbenchScopeAction(), false, 'handler removed with the chat view')
})

test('action labels distinguish re-ask from retry', () => {
  assert.equal(noticeActionLabel('redacted_history'), '按当前权限重新提问')
  assert.equal(noticeActionLabel('scope_changed'), '按当前权限重新提问')
  assert.equal(noticeActionLabel('retrieval_unavailable'), '重试')
  assert.equal(RETRY_LABEL, '重试')
})
