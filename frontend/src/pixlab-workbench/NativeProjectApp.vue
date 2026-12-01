<template>
  <div v-if="phase !== 'ready'" class="pixlab-project-state" role="status">
    <span v-if="phase !== 'error'" class="pixlab-project-spinner" aria-hidden="true" />
    <strong>{{ phase === 'error' ? '无法打开项目知识服务' : '正在连接项目知识服务' }}</strong>
    <p v-if="error">{{ error }}</p>
  </div>
  <div v-else class="pixlab-workbench-shell">
    <KnowledgeScopeBar v-if="context" :context="context" />
    <div v-if="chatBlocked" class="pixlab-workbench-blocked" role="status">
      <strong>知识服务待配置</strong>
      <p>该项目尚未完成知识空间配置，暂时不能进行问答。请返回 PixLab 完成项目知识开通后再进入问答。</p>
    </div>
    <div v-else class="pixlab-workbench-route">
      <RouterView />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, provide, ref } from 'vue'
import { useRoute } from 'vue-router'

import {
  clearWorkbenchSession,
  createWorkbenchSession,
  getContext,
  resumeWorkbenchSession,
  WorkbenchApiError,
} from './api'
import { createBootstrapBridge, notifyParent, type PixLabBootstrapMessage } from './bridge'
import {
  PIXLAB_PROJECT_CONTEXT,
  setActiveProjectContext,
  useWorkbenchProjectContext,
} from './context'
import KnowledgeScopeBar from './KnowledgeScopeBar.vue'
import { shouldBlockChatForScope } from './scope'
import { resetWorkbenchScopeNoticeState } from './scopeState'
import {
  forgetWorkbenchSession,
  hasWorkbenchSessionHint,
  rememberWorkbenchSession,
} from './sessionResumeHint'

const route = useRoute()
const projectCode = String(route.params.projectCode || '')
const phase = ref<'waiting' | 'loading' | 'ready' | 'error'>('waiting')
const error = ref('')
// The shared reactive context lets a scope-change refresh update both this
// shell (range strip, chat gating) and the chat session mapping helpers.
const context = useWorkbenchProjectContext()
// A scope that is not configured must never mount the chat view: rendering it
// would call the answers API outside a valid knowledge range (contract §6.1).
const chatBlocked = computed(() => shouldBlockChatForScope(context.value, route.name))
let bridge: ReturnType<typeof createBootstrapBridge> | undefined
let readyTimer: ReturnType<typeof setInterval> | undefined

provide(PIXLAB_PROJECT_CONTEXT, context)

function friendlyError(cause: unknown) {
  if (cause instanceof WorkbenchApiError) {
    if (cause.code === 'UNAUTHENTICATED') return '登录状态已失效，请返回宿主平台重新进入。'
    if (cause.code === 'PROJECT_FORBIDDEN') return '你已没有该项目的访问权限。'
    if (cause.code === 'BINDING_NOT_READY' || cause.code === 'BINDING_CHANGED') return '项目知识库尚未准备完成。'
    return cause.message
  }
  return cause instanceof Error ? cause.message : '项目知识服务暂时不可用。'
}

async function bootstrap(message: PixLabBootstrapMessage) {
  if (!projectCode || phase.value === 'loading' || phase.value === 'ready') return
  phase.value = 'loading'
  error.value = ''
  try {
    await createWorkbenchSession(message.ticket, projectCode)
    rememberWorkbenchSession(projectCode)
    context.value = await getContext(projectCode)
    setActiveProjectContext(context.value)
    phase.value = 'ready'
    if (readyTimer) {
      clearInterval(readyTimer)
      readyTimer = undefined
    }
    notifyParent('wk-pixlab.authenticated', message.nonce)
  } catch (cause) {
    phase.value = 'error'
    error.value = friendlyError(cause)
    notifyParent(
      'wk-pixlab.error',
      message.nonce,
      cause instanceof WorkbenchApiError ? cause.code : 'WORKBENCH_FAILED',
    )
  }
}

async function start() {
  if (!bridge) return
  if (!hasWorkbenchSessionHint(projectCode)) {
    phase.value = 'waiting'
    bridge.announceReady()
    readyTimer = setInterval(() => bridge?.announceReady(), 1000)
    return
  }
  phase.value = 'loading'
  try {
    const resumed = await resumeWorkbenchSession(projectCode)
    if (!resumed.resumed || resumed.project_code !== projectCode || !resumed.csrf_token) {
      forgetWorkbenchSession(projectCode)
      phase.value = 'waiting'
      bridge.announceReady()
      readyTimer = setInterval(() => bridge?.announceReady(), 1000)
      return
    }
    context.value = await getContext(projectCode)
    setActiveProjectContext(context.value)
    phase.value = 'ready'
    notifyParent('wk-pixlab.authenticated', bridge.nonce)
  } catch {
    clearWorkbenchSession()
    forgetWorkbenchSession(projectCode)
    phase.value = 'waiting'
    bridge.announceReady()
  }
}

onMounted(() => {
  if (!projectCode) {
    phase.value = 'error'
    error.value = '项目地址无效。'
    return
  }
  bridge = createBootstrapBridge(projectCode, (message) => void bootstrap(message))
  void start()
})

onBeforeUnmount(() => {
  bridge?.dispose()
  if (readyTimer) clearInterval(readyTimer)
  setActiveProjectContext(null)
  resetWorkbenchScopeNoticeState()
  clearWorkbenchSession()
})
</script>

<style scoped>
.pixlab-project-state {
  display: grid;
  place-items: center;
  align-content: center;
  gap: 10px;
  width: 100%;
  height: 100%;
  color: var(--td-text-color-secondary, #6b7280);
  background: var(--td-bg-color-container, #fff);
}

.pixlab-project-state p {
  max-width: 520px;
  margin: 0;
  font-size: 13px;
  text-align: center;
}

.pixlab-project-spinner {
  width: 18px;
  height: 18px;
  border: 2px solid var(--td-component-stroke, #d1d5db);
  border-top-color: var(--td-brand-color, #0052d9);
  border-radius: 50%;
  animation: pixlab-project-spin 0.8s linear infinite;
}

.pixlab-workbench-shell {
  display: flex;
  flex-direction: column;
  width: 100%;
  height: 100%;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
}

/* The native platform layout assumes it owns the full viewport; give it the
   remaining height below the range strip instead. */
.pixlab-workbench-route {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-width: 0;
  min-height: 0;
}

.pixlab-workbench-route :deep(.main) {
  flex: 1 1 auto;
  height: auto;
  min-height: 0;
}

.pixlab-workbench-blocked {
  display: grid;
  place-content: center;
  justify-items: center;
  gap: 10px;
  flex: 1 1 auto;
  min-height: 0;
  padding: 24px;
  color: var(--td-text-color-secondary, #6b7280);
  background: var(--td-bg-color-container, #fff);
}

.pixlab-workbench-blocked strong {
  font-size: 15px;
  color: var(--td-text-color-primary, #1f2937);
}

.pixlab-workbench-blocked p {
  max-width: 460px;
  margin: 0;
  font-size: 13px;
  line-height: 1.6;
  text-align: center;
}

@keyframes pixlab-project-spin {
  to { transform: rotate(360deg); }
}
</style>
