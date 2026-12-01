<template>
  <section class="pixlab-scope-bar" aria-label="项目知识范围">
    <div class="pixlab-scope-bar__heading">
      <strong class="pixlab-scope-bar__project">{{ summary.projectName || '项目知识' }}</strong>
      <span class="pixlab-scope-bar__range">{{ summary.rangeLabel }}</span>
    </div>

    <ul v-if="summary.sources.length" class="pixlab-scope-bar__sources" aria-label="知识来源">
      <li
        v-for="source in summary.sources"
        :key="source.ref || source.knowledgeBaseId"
        class="pixlab-scope-source"
      >
        <span
          class="pixlab-scope-source__badge"
          :class="source.kind === 'PUBLIC' ? 'is-public' : 'is-project'"
        >{{ source.kindLabel }}</span>
        <span class="pixlab-scope-source__label">{{ source.label }}</span>
        <span v-if="source.documentCount > 0" class="pixlab-scope-source__meta">
          {{ source.documentCount }} 篇
        </span>
        <span v-if="!source.writable" class="pixlab-scope-source__meta">只读</span>
      </li>
    </ul>

    <p v-if="summary.partialNotice" class="pixlab-scope-bar__partial" role="status">
      <span>{{ summary.partialNotice }}</span>
      <span v-if="failedText" class="pixlab-scope-bar__failed">：{{ failedText }}</span>
    </p>

    <p v-if="summary.unconfiguredNotice" class="pixlab-scope-bar__unconfigured" role="alert">
      {{ summary.unconfiguredNotice }}
    </p>

    <div v-if="notice" class="pixlab-scope-bar__notice" role="status">
      <span class="pixlab-scope-bar__notice-text">{{ notice.message }}</span>
      <button type="button" class="pixlab-scope-bar__action" @click="onAction">
        {{ notice.actionLabel }}
      </button>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'

import type { WorkbenchContext } from './api'
import { summarizeWorkbenchScope } from './scope'
import { getWorkbenchScopeNotice, triggerWorkbenchScopeAction } from './scopeState'

const props = defineProps<{ context: WorkbenchContext }>()

const summary = computed(() => summarizeWorkbenchScope(props.context))
const notice = getWorkbenchScopeNotice()
const failedText = computed(() =>
  summary.value.failedSources
    .map((source) => `${source.label}（${source.reasonLabel}）`)
    .join('、'),
)

function onAction() {
  triggerWorkbenchScopeAction()
}
</script>

<style scoped>
.pixlab-scope-bar {
  flex: 0 0 auto;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 14px;
  padding: 8px 16px;
  border-bottom: 1px solid var(--td-component-stroke, #e5e7eb);
  background: var(--td-bg-color-container, #fff);
  color: var(--td-text-color-primary, #1f2937);
  font-size: 12px;
  line-height: 1.5;
}

.pixlab-scope-bar__heading {
  display: flex;
  align-items: baseline;
  gap: 10px;
  min-width: 0;
}

.pixlab-scope-bar__project {
  font-size: 13px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 240px;
}

.pixlab-scope-bar__range {
  color: var(--td-text-color-secondary, #6b7280);
  white-space: nowrap;
}

.pixlab-scope-bar__sources {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
  margin: 0;
  padding: 0;
  list-style: none;
  min-width: 0;
}

.pixlab-scope-source {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
}

.pixlab-scope-source__badge {
  flex: 0 0 auto;
  padding: 0 6px;
  border-radius: 10px;
  font-size: 11px;
  font-weight: 600;
  line-height: 18px;
  border: 1px solid transparent;
}

/* Color and text both encode the kind; the badge always carries a label. */
.pixlab-scope-source__badge.is-public {
  color: #1d4ed8;
  background: #eff6ff;
  border-color: #bfdbfe;
}

.pixlab-scope-source__badge.is-project {
  color: #047857;
  background: #ecfdf5;
  border-color: #a7f3d0;
}

.pixlab-scope-source__label {
  max-width: 220px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.pixlab-scope-source__meta {
  color: var(--td-text-color-placeholder, #9ca3af);
  white-space: nowrap;
}

.pixlab-scope-bar__partial,
.pixlab-scope-bar__unconfigured {
  flex: 0 0 100%;
  margin: 0;
  padding: 4px 8px;
  border-radius: 6px;
}

.pixlab-scope-bar__partial {
  color: #92400e;
  background: #fffbeb;
  border: 1px solid #fde68a;
}

.pixlab-scope-bar__failed {
  color: #78350f;
}

.pixlab-scope-bar__unconfigured {
  color: #991b1b;
  background: #fef2f2;
  border: 1px solid #fecaca;
}

.pixlab-scope-bar__notice {
  flex: 0 0 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 4px 8px;
  border-radius: 6px;
  color: #92400e;
  background: #fffbeb;
  border: 1px solid #fde68a;
}

.pixlab-scope-bar__notice-text {
  min-width: 0;
}

.pixlab-scope-bar__action {
  flex: 0 0 auto;
  padding: 2px 10px;
  border: 1px solid #d97706;
  border-radius: 6px;
  background: #fff;
  color: #92400e;
  cursor: pointer;
  font-size: 12px;
}

.pixlab-scope-bar__action:hover {
  background: #fffbeb;
}

.pixlab-scope-bar__action:focus-visible {
  outline: 2px solid #d97706;
  outline-offset: 1px;
}
</style>
