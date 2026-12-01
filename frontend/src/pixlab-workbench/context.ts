import { ref, type InjectionKey, type Ref } from 'vue'

import type { WorkbenchContext } from './api'

export const PIXLAB_PROJECT_CONTEXT: InjectionKey<Ref<WorkbenchContext | null>> = Symbol(
  'pixlabProjectContext',
)

// One reactive context for the active project. It is provided by the workbench
// shell and also read by API helpers that need the project knowledge range, so a
// scope-change refresh updates the header strip and every consumer at once.
const activeContext = ref<WorkbenchContext | null>(null)

export function setActiveProjectContext(context: WorkbenchContext | null) {
  activeContext.value = context
}

export function getActiveProjectContext(): WorkbenchContext | null {
  return activeContext.value
}

/** Reactive handle for components that provide/observe the project context. */
export function useWorkbenchProjectContext(): Ref<WorkbenchContext | null> {
  return activeContext
}

export function isActiveProjectKnowledgeBase(knowledgeBaseId: string) {
  return Boolean(activeContext.value && activeContext.value.knowledge_base.id === knowledgeBaseId)
}
