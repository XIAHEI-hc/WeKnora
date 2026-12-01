<template>
  <t-dialog :visible="visible" :footer="false" width="620px" dialog-class-name="upload-plan-dialog"
    :close-on-overlay-click="false" destroy-on-close @close="requestClose">
    <template #header>
      <div class="plan-heading">
        <div class="plan-heading-row">
          <t-icon name="file-search" size="16px" class="plan-heading-icon" aria-hidden="true" />
          <span class="plan-title">{{ $t('knowledgeBase.uploadPlan.title') }}</span>
        </div>
        <p class="plan-subtitle">{{ $t('knowledgeBase.uploadPlan.subtitle', { count: rows.length }) }}</p>
      </div>
    </template>

    <div class="plan-body">
      <div class="plan-summary">
        <span class="plan-chip is-create">{{ $t('knowledgeBase.uploadPlan.create') }} {{ counts.create }}</span>
        <span class="plan-chip is-replace">{{ $t('knowledgeBase.uploadPlan.replace') }} {{ counts.replace }}</span>
        <span class="plan-chip is-unchanged">{{ $t('knowledgeBase.uploadPlan.unchanged') }} {{ counts.unchanged }}</span>
        <span v-if="counts.ambiguous > 0" class="plan-chip is-ambiguous">
          {{ $t('knowledgeBase.uploadPlan.ambiguous') }} {{ counts.ambiguous }}
        </span>
      </div>

      <p v-if="rows.length === 0" class="plan-empty">{{ $t('knowledgeBase.uploadPlan.none') }}</p>

      <ul v-else class="plan-list">
        <li v-for="row in rows" :key="row.clientId" class="plan-row" :class="`is-${row.action}`">
          <label class="plan-row-check">
            <input type="checkbox" :checked="row.selected" :disabled="row.action === 'unchanged'"
              @change="toggle(row)" />
          </label>
          <div class="plan-row-main">
            <div class="plan-row-name" :title="row.plan.relativePath">{{ row.plan.relativePath }}</div>
            <div class="plan-row-detail">
              <span class="plan-row-action">{{ actionLabel(row.action) }}</span>
              <template v-if="row.action === 'replace'">
                <span class="plan-row-target">
                  {{ $t('knowledgeBase.uploadPlan.target', { name: row.targetName || row.plan.fileName }) }}
                </span>
              </template>
              <template v-else-if="row.action === 'unchanged'">
                <span class="plan-row-note">{{ $t('knowledgeBase.uploadPlan.skipUnchanged') }}</span>
              </template>
              <template v-else-if="row.action === 'ambiguous'">
                <t-select
                  v-if="row.plan.candidates.length > 0"
                  class="plan-row-select"
                  size="small"
                  :value="row.targetDocumentId"
                  :options="candidateOptions(row)"
                  :placeholder="$t('knowledgeBase.uploadPlan.chooseTarget')"
                  @change="(value: string) => chooseTarget(row, value)"
                />
                <span v-else class="plan-row-note is-warning">{{ $t('knowledgeBase.uploadPlan.noPermission') }}</span>
              </template>
              <span v-if="row.plan.verification === 'hash_missing'" class="plan-row-note">
                {{ $t('knowledgeBase.uploadPlan.hashMissing') }}
              </span>
              <span v-else-if="row.plan.verification === 'hash_size_conflict'" class="plan-row-note is-warning">
                {{ $t('knowledgeBase.uploadPlan.sizeConflict') }}
              </span>
            </div>
          </div>
          <span class="plan-row-size">{{ formatSize(row.size) }}</span>
        </li>
      </ul>

      <p v-if="counts.ambiguous > 0" class="plan-warning" role="status">
        <t-icon name="info-circle" size="14px" />
        <span>{{ $t('knowledgeBase.uploadPlan.ambiguousHint') }}</span>
      </p>
      <p class="plan-note">{{ $t('knowledgeBase.uploadPlan.note') }}</p>
    </div>

    <div class="plan-footer">
      <span class="plan-footer-count">{{ selectedSummary }}</span>
      <span class="plan-footer-spacer" />
      <t-button variant="outline" size="small" @click="requestClose">{{ $t('common.cancel') }}</t-button>
      <t-button theme="primary" size="small" :disabled="selectedTotal === 0" @click="confirm">
        {{ $t('knowledgeBase.uploadPlan.confirm') }}
      </t-button>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, reactive, watch } from 'vue';
import { useI18n } from 'vue-i18n';
import type { UploadPlanAction } from '@/api/knowledge-base';
import {
  buildUploadPlanRows,
  chooseUploadPlanTarget,
  collectUploadPlanSelection,
  type UploadPlanRow,
  type UploadPlanRowInput,
} from '../documentUpdate';

const props = defineProps<{
  visible: boolean;
  entries: UploadPlanRowInput[];
}>();

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void;
  (e: 'confirm', payload: ReturnType<typeof collectUploadPlanSelection>): void;
}>();

const { t } = useI18n();
const rows = reactive<UploadPlanRow[]>([]);

watch(() => props.visible, (visible) => {
  if (visible) buildRows();
});

watch(() => props.entries, () => {
  if (props.visible) buildRows();
});

function buildRows() {
  rows.splice(0, rows.length, ...buildUploadPlanRows(props.entries));
}

const counts = computed(() => {
  const result = { create: 0, replace: 0, unchanged: 0, ambiguous: 0 };
  for (const row of rows) result[row.action] += 1;
  return result;
});

const selectedTotal = computed(() => rows.filter(row => row.selected && row.action !== 'unchanged').length);
const selectedSummary = computed(() => {
  const creates = rows.filter(row => row.selected && row.action === 'create').length;
  const replaces = rows.filter(row => row.selected && row.action === 'replace').length;
  return `${t('knowledgeBase.uploadPlan.create')} ${creates} · ${t('knowledgeBase.uploadPlan.replace')} ${replaces}`;
});

function actionLabel(action: UploadPlanAction) {
  switch (action) {
    case 'create': return t('knowledgeBase.uploadPlan.create');
    case 'replace': return t('knowledgeBase.uploadPlan.replace');
    case 'unchanged': return t('knowledgeBase.uploadPlan.unchanged');
    default: return t('knowledgeBase.uploadPlan.ambiguous');
  }
}

function candidateOptions(row: UploadPlanRow) {
  return row.plan.candidates.map(candidate => ({
    label: candidate.folderPath ? `${candidate.fileName} · ${candidate.folderPath}` : candidate.fileName,
    value: candidate.id,
  }));
}

function toggle(row: UploadPlanRow) {
  if (row.action === 'unchanged') return;
  row.selected = !row.selected;
}

function chooseTarget(row: UploadPlanRow, documentId: string) {
  Object.assign(row, chooseUploadPlanTarget(row, documentId));
}

function confirm() {
  emit('confirm', collectUploadPlanSelection(rows));
  emit('update:visible', false);
}

function requestClose() {
  emit('update:visible', false);
}

function formatSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '—';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}
</script>

<style>
.upload-plan-dialog {
  overflow: hidden;
  padding: 0;
  border-radius: var(--app-radius-xs);
}

.upload-plan-dialog .t-dialog__header {
  min-height: auto;
  padding: 20px 20px 0;
}

.upload-plan-dialog .t-dialog__body {
  padding: 0 20px 16px;
}

.upload-plan-dialog .t-dialog__close {
  top: 16px;
  right: 16px;
  width: 28px;
  height: 28px;
  border-radius: var(--app-radius-xs);
  color: var(--td-text-color-secondary);
}

.upload-plan-dialog .t-dialog__close:hover {
  color: var(--td-text-color-primary);
  background: var(--td-bg-color-container-hover);
}

@media (max-width: 660px) {
  .upload-plan-dialog {
    width: calc(100vw - 24px) !important;
  }
}
</style>

<style scoped lang="less">
.plan-heading {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  padding-right: 28px;
}

.plan-heading-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.plan-heading-icon {
  color: var(--td-text-color-secondary);
}

.plan-title {
  color: var(--td-text-color-primary);
  font-size: var(--app-text-lg);
  font-weight: 600;
  line-height: 22px;
}

.plan-subtitle {
  margin: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
  line-height: 18px;
}

.plan-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-top: 14px;
}

.plan-summary {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.plan-chip {
  padding: 2px 8px;
  font-size: var(--app-text-xs);
  border-radius: 10px;
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);

  &.is-create { color: var(--td-brand-color); background: var(--td-brand-color-light); }
  &.is-replace { color: var(--td-warning-color); background: var(--td-warning-color-light); }
  &.is-unchanged { color: var(--td-text-color-placeholder); }
  &.is-ambiguous { color: var(--td-error-color-6); background: var(--td-error-color-1); }
}

.plan-list {
  display: flex;
  flex-direction: column;
  margin: 0;
  padding: 0;
  list-style: none;
  max-height: 320px;
  overflow-y: auto;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-xs);
}

.plan-row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--td-component-stroke);

  &:last-child { border-bottom: none; }

  &.is-unchanged {
    background: var(--td-bg-color-secondarycontainer);
  }
}

.plan-row-check {
  display: flex;
  align-items: center;
  padding-top: 2px;
}

.plan-row-main {
  display: flex;
  flex-direction: column;
  gap: 2px;
  flex: 1;
  min-width: 0;
}

.plan-row-name {
  overflow: hidden;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-sm);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.plan-row-detail {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);
}

.plan-row-action {
  flex-shrink: 0;
  font-weight: 500;
}

.plan-row-target,
.plan-row-note {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--td-text-color-placeholder);

  &.is-warning { color: var(--td-warning-color); }
}

.plan-row-select {
  width: 220px;
}

.plan-row-size {
  flex-shrink: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
  font-variant-numeric: tabular-nums;
}

.plan-empty {
  margin: 0;
  padding: 18px;
  text-align: center;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
}

.plan-warning {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  padding: 6px 8px;
  color: var(--td-warning-color);
  background: var(--td-warning-color-light);
  border-radius: var(--app-radius-xs);
  font-size: var(--app-text-xs);
}

.plan-note {
  margin: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
}

.plan-footer {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 14px;
  padding-top: 12px;
  border-top: 1px solid var(--td-component-stroke);
}

.plan-footer-count {
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
}

.plan-footer-spacer {
  flex: 1;
}
</style>
