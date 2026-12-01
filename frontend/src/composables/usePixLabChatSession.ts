import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { listChatMessages, stopChatAnswer, streamChatAnswer, getContext, WorkbenchApiError, type WorkbenchMessage } from '@/pixlab-workbench/api'
import { getActiveProjectContext, setActiveProjectContext } from '@/pixlab-workbench/context'
import {
  describeWorkbenchStreamError,
  mapStreamKnowledgeReference,
  mapWorkbenchMessage,
  REDACTED_HISTORY_MESSAGE,
  REASK_LABEL,
  type WorkbenchChatMessage,
} from '@/pixlab-workbench/messages'
import {
  clearWorkbenchScopeNotice,
  getWorkbenchScopeNotice,
  noticeActionLabel,
  registerWorkbenchScopeAction,
  showWorkbenchScopeNotice,
} from '@/pixlab-workbench/scopeState'
import { useChatStreamHandler } from '@/composables/useChatStreamHandler'
import { useStickyBottomOnResize } from '@/composables/useStickyBottomOnResize'
import { embedToast } from '@/utils/embedToast'
import {
  historyPageMayHaveOlderRows,
  oldestHistoryCursor,
  PIXLAB_CHAT_HISTORY_PAGE_SIZE,
  prependDistinctHistory,
} from './pixlabChatHistory'

function currentScopeContext() {
  return getActiveProjectContext()
}

export function usePixLabChatSession(options: {
  projectCode: string
  sessionId: Ref<string>
  knowledgeBaseId: string
  enabled?: () => boolean
  scrollContainer?: Ref<HTMLElement | null>
  onMessagesChange?: (has: boolean) => void
  onSessionTitle?: (title: string) => void
  onTurnComplete?: (message: Record<string, unknown>) => void
}) {
  const { t } = useI18n()
  const messagesList = reactive<Record<string, unknown>[]>([])
  const loading = ref(false)
  const isReplying = ref(false)
  const historyLoading = ref(true)
  const historyLoadingMore = ref(false)
  const hasMoreHistory = ref(false)
  const isFirstEnter = ref(true)
  const currentAssistantMessageId = ref('')
  const fullContent = ref('')
  const oldestCursor = ref('')
  const scrollContainer = options.scrollContainer ?? ref<HTMLElement | null>(null)
  const userHasScrolledUp = ref(false)
  const redactedMessageCount = computed(() =>
    messagesList.filter((message) => Boolean(message.pixlab_redacted)).length,
  )
  let streamController: AbortController | undefined
  let loadRevision = 0
  let lastSentQuery = ''
  let lastRedactedQuery = ''

  function mapMessage(message: WorkbenchMessage): WorkbenchChatMessage {
    return mapWorkbenchMessage(message, {
      // The active context is provided by NativeProjectApp before the chat view
      // mounts, so source labels/scope fallbacks are available here.
      context: currentScopeContext(),
      fallbackKnowledgeBaseId: options.knowledgeBaseId,
    })
  }

  /**
   * Re-read the project knowledge range after a scope change so the header strip
   * and the next answer both reflect the currently authorized sources.
   */
  async function refreshScopeContext(): Promise<void> {
    try {
      const next = await getContext(options.projectCode)
      setActiveProjectContext(next)
    } catch {
      // Keep the last known range; the next bootstrap/reload refreshes it.
    }
  }

  function precedingUserQuery(rows: Record<string, unknown>[], index: number): string {
    for (let cursor = index - 1; cursor >= 0; cursor--) {
      if (rows[cursor]?.role === 'user') return String(rows[cursor]?.content || '')
    }
    return ''
  }

  /** Re-derive the redacted-history hint after every history load. */
  function refreshRedactedHistoryNotice() {
    const rows = messagesList as unknown as Record<string, unknown>[]
    const noticeBefore = getWorkbenchScopeNotice().value
    let latestRedactedQuery = ''
    rows.forEach((message, index) => {
      if (!message.pixlab_redacted) return
      latestRedactedQuery = precedingUserQuery(rows, index) || latestRedactedQuery
    })
    if (latestRedactedQuery) lastRedactedQuery = latestRedactedQuery
    if (rows.some((message) => message.pixlab_redacted)) {
      showWorkbenchScopeNotice({
        kind: 'redacted_history',
        message: REDACTED_HISTORY_MESSAGE,
        actionLabel: noticeActionLabel('redacted_history'),
      })
      // Redaction means the readable range moved; show the current sources once
      // per history load, not on every older page.
      if (noticeBefore?.kind !== 'redacted_history') void refreshScopeContext()
    } else {
      clearWorkbenchScopeNotice('redacted_history')
    }
  }

  function lastUserQuery(): string {
    for (let cursor = messagesList.length - 1; cursor >= 0; cursor--) {
      if (messagesList[cursor]?.role === 'user') return String(messagesList[cursor]?.content || '')
    }
    return ''
  }

  /**
   * Re-ask the question behind a redacted/scope-changed answer with the current
   * authorization. Exposed for the workbench range strip's action button.
   */
  function reAskWithCurrentScope(): void {
    if (isReplying.value) return
    const query = (lastRedactedQuery || lastSentQuery || lastUserQuery()).trim()
    if (!query) return
    clearWorkbenchScopeNotice()
    lastRedactedQuery = ''
    void sendMsg(query)
  }

  let disposeScopeAction: (() => void) | undefined

  watch(() => messagesList.length, (length) => options.onMessagesChange?.(length > 0), { immediate: true })

  const isNearBottom = () => {
    if (!scrollContainer.value) return true
    const { scrollTop, scrollHeight, clientHeight } = scrollContainer.value
    return scrollHeight - scrollTop - clientHeight < 80
  }

  const scrollToBottom = (force = false) => {
    if (!force && userHasScrolledUp.value) return
    void nextTick(() => {
      if (scrollContainer.value) scrollContainer.value.scrollTop = scrollContainer.value.scrollHeight
    })
  }

  const handleScroll = () => {
    if (!scrollContainer.value) return
    userHasScrolledUp.value = !isNearBottom()
    if (scrollContainer.value.scrollTop <= 4) void loadOlderMessages()
  }

  useStickyBottomOnResize(scrollContainer, userHasScrolledUp)

  const {
    shouldRenderAssistantMessage,
    shouldShowGlobalTypingIndicator,
    handleMsgList,
    processStreamChunk,
    prepareForNewOutgoingMessage,
    markInFlightAssistantStopped,
  } = useChatStreamHandler({
    messagesList,
    loading,
    isReplying,
    currentAssistantMessageId,
    fullContent,
    isAgentStreamSession: () => false,
    scrollToBottom,
    onReplyComplete: () => undefined,
    onTurnComplete: options.onTurnComplete,
    onAfterMsgList: () => undefined,
    onError: embedToast,
    isFirstEnter,
    scrollContainer,
  })

  async function loadMessages() {
    if (options.enabled && !options.enabled()) return
    const revision = ++loadRevision
    const sessionId = options.sessionId.value
    if (!options.sessionId.value) {
      messagesList.splice(0)
      oldestCursor.value = ''
      hasMoreHistory.value = false
      historyLoading.value = false
      return
    }
    historyLoading.value = true
    historyLoadingMore.value = false
    try {
      const result = await listChatMessages(
        options.projectCode,
        sessionId,
        PIXLAB_CHAT_HISTORY_PAGE_SIZE,
      )
      if (revision !== loadRevision || sessionId !== options.sessionId.value) return
      const mapped = result.messages.map((message) => mapMessage(message))
      messagesList.splice(0, messagesList.length, ...mapped as unknown as Record<string, unknown>[])
      refreshRedactedHistoryNotice()
      oldestCursor.value = oldestHistoryCursor(result.messages)
      hasMoreHistory.value = historyPageMayHaveOlderRows(result.messages.length)
      scrollToBottom(true)
    } catch {
      if (revision === loadRevision) embedToast(t('error.streamFailed'))
    } finally {
      if (revision === loadRevision) historyLoading.value = false
    }
  }

  async function loadOlderMessages() {
    if (options.enabled && !options.enabled()) return
    if (historyLoading.value || historyLoadingMore.value || !hasMoreHistory.value) return
    const sessionId = options.sessionId.value
    const revision = loadRevision
    const cursor = oldestCursor.value
    const container = scrollContainer.value
    if (!sessionId || !cursor || !container) {
      hasMoreHistory.value = false
      return
    }
    historyLoadingMore.value = true
    const previousHeight = container.scrollHeight
    try {
      const result = await listChatMessages(
        options.projectCode,
        sessionId,
        PIXLAB_CHAT_HISTORY_PAGE_SIZE,
        cursor,
      )
      if (revision !== loadRevision || sessionId !== options.sessionId.value) return
      const nextCursor = oldestHistoryCursor(result.messages)
      const mapped = result.messages.map((message) => mapMessage(message))
      const distinct = prependDistinctHistory(
        messagesList as unknown as WorkbenchChatMessage[],
        mapped,
      )
      if (!result.messages.length || !nextCursor || nextCursor === cursor || !distinct.length) {
        hasMoreHistory.value = false
        return
      }
      messagesList.unshift(...distinct as unknown as Record<string, unknown>[])
      refreshRedactedHistoryNotice()
      oldestCursor.value = nextCursor
      hasMoreHistory.value = historyPageMayHaveOlderRows(result.messages.length)
      await nextTick()
      if (scrollContainer.value) {
        scrollContainer.value.scrollTop += scrollContainer.value.scrollHeight - previousHeight
      }
    } catch {
      if (revision === loadRevision) embedToast(t('error.streamFailed'))
    } finally {
      if (revision === loadRevision) historyLoadingMore.value = false
    }
  }

  async function sendMsg(value: string) {
    if (options.enabled && !options.enabled()) return
    const query = value.trim()
    if (!query || !options.sessionId.value || isReplying.value) return
    clearWorkbenchScopeNotice()
    lastSentQuery = query
    lastRedactedQuery = ''
    prepareForNewOutgoingMessage()
    const now = new Date().toISOString()
    messagesList.push({ role: 'user', content: query, created_at: now, id: `pixlab-user-${Date.now()}` })
    isReplying.value = true
    loading.value = true
    scrollToBottom(true)
    streamController?.abort()
    streamController = new AbortController()
    const mapOptions = {
      context: currentScopeContext(),
      fallbackKnowledgeBaseId: options.knowledgeBaseId,
    }
    try {
      await streamChatAnswer(options.projectCode, options.sessionId.value, query, (event) => {
        if (event.assistant_message_id) currentAssistantMessageId.value = event.assistant_message_id
        // Live references carry the same scope annotation as stored citations,
        // so the drawer labels them identically before the history refresh.
        const references = Array.isArray(event.knowledge_references)
          ? event.knowledge_references.map((reference) =>
            mapStreamKnowledgeReference(reference, mapOptions),
          )
          : event.knowledge_references
        // The workbench API deliberately has a smaller event envelope. Add the
        // stable message id expected by WeKnora's native stream renderer.
        processStreamChunk({
          ...event,
          ...(references ? { knowledge_references: references } : {}),
          id: event.id || event.assistant_message_id || currentAssistantMessageId.value || undefined,
          is_completed: event.response_type === 'complete' || (event.response_type === 'answer' && event.done === true),
        } as unknown as Record<string, unknown>)
        if (event.response_type === 'session_title' && event.content) options.onSessionTitle?.(event.content)
        if (event.response_type === 'error') {
          const code = typeof event.data?.code === 'string' ? event.data.code : ''
          const errorMessage = event.content || t('error.streamFailed')
          if (code) throw new WorkbenchApiError(0, code, errorMessage)
          throw new Error(errorMessage)
        }
      }, streamController.signal)
      await loadMessages()
      refreshRedactedHistoryNotice()
    } catch (error) {
      if ((error as Error).name !== 'AbortError') {
        const described = describeWorkbenchStreamError(error)
        if (described.kind === 'generic') {
          const message = error instanceof WorkbenchApiError ? error.message : t('error.streamFailed')
          const assistant = [...messagesList].reverse().find((item) => item.role === 'assistant')
          if (assistant) {
            assistant.content = message
            assistant.is_completed = true
          } else {
            messagesList.push({ role: 'assistant', content: message, is_completed: true, created_at: new Date().toISOString() })
          }
          embedToast(message)
        } else {
          // Scope change / all-sources failure: the turn is over, but the range
          // strip offers to ask again (re-ask) or retry under the current scope.
          const assistant = [...messagesList].reverse().find((item) => item.role === 'assistant')
          if (assistant) {
            assistant.content = described.message
            assistant.knowledge_references = []
            assistant.is_completed = true
          } else {
            messagesList.push({
              role: 'assistant',
              content: described.message,
              is_completed: true,
              created_at: new Date().toISOString(),
            })
          }
          showWorkbenchScopeNotice({
            kind: described.kind,
            message: described.message,
            actionLabel: noticeActionLabel(described.kind),
          })
          if (described.kind === 'scope_changed') void refreshScopeContext()
          embedToast(described.message)
        }
      }
    } finally {
      isReplying.value = false
      loading.value = false
      streamController = undefined
      scrollToBottom(true)
    }
  }

  async function handleStopGeneration() {
    if (options.enabled && !options.enabled()) return
    streamController?.abort()
    markInFlightAssistantStopped(currentAssistantMessageId.value)
    if (options.sessionId.value && currentAssistantMessageId.value) {
      await stopChatAnswer(options.projectCode, options.sessionId.value, currentAssistantMessageId.value).catch(() => undefined)
    }
    isReplying.value = false
    loading.value = false
  }

  watch(() => options.sessionId.value, () => void loadMessages(), { immediate: true })
  onMounted(() => {
    if (options.enabled && !options.enabled()) return
    loading.value = false
    isReplying.value = false
    disposeScopeAction = registerWorkbenchScopeAction(reAskWithCurrentScope)
  })
  onUnmounted(() => {
    streamController?.abort()
    disposeScopeAction?.()
    disposeScopeAction = undefined
  })

  return {
    messagesList,
    loading,
    isReplying,
    historyLoading,
    historyLoadingMore,
    hasMoreHistory,
    scrollContainer,
    userHasScrolledUp,
    currentAssistantMessageId,
    redactedMessageCount,
    shouldRenderAssistantMessage,
    shouldShowGlobalTypingIndicator,
    getUserQuery: (index: number) => String(messagesList[index - 1]?.content || ''),
    handleScroll,
    loadOlderMessages,
    scrollToBottom,
    onClickScrollToBottom: () => { userHasScrolledUp.value = false; scrollToBottom(true) },
    sendMsg,
    handleStopGeneration,
    reAskWithCurrentScope,
    setSuggestionAttribution: () => undefined,
  }
}
