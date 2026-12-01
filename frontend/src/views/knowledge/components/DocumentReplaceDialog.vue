<template>
  <t-dialog :visible="visible" :footer="false" width="520px" dialog-class-name="document-replace-dialog"
    :close-on-overlay-click="false" destroy-on-close @close="requestClose">
    <template #header>
      <div class="replace-heading">
        <div class="replace-heading-row">
          <t-icon name="refresh" size="16px" class="replace-heading-icon" aria-hidden="true" />
          <span class="replace-title">{{ $t('knowledgeBase.documentUpdate.title') }}</span>
        </div>
        <p class="replace-subtitle">{{ subtitle }}</p>
      </div>
    </template>

    <div v-if="document" class="replace-body">
      <div class="replace-current">
        <DocFileIcon :file-name="document.file_name || ''" />
        <div class="replace-current-text">
          <span class="replace-current-name" :title="document.file_name">{{ document.file_name }}</span>
          <span class="replace-current-meta">
            {{ formatSize(document.file_size) }}
            <template v-if="document.folder_path"> · {{ document.folder_path }}</template>
            <template v-if="document.updated_at"> · {{ $t('knowledgeBase.documentUpdate.lastUpdated', { time: formatTime(document.updated_at) }) }}</template>
          </span>
        </div>
      </div>

      <div v-if="phase === 'idle' || phase === 'error'" class="replace-picker"
        :class="{ 'is-dragging': dragging, 'is-invalid': Boolean(pickError) }" role="button" tabindex="0"
        :aria-label="$t('knowledgeBase.documentUpdate.chooseFile')"
        @click="openFilePicker" @keydown.enter.prevent="openFilePicker" @keydown.space.prevent="openFilePicker"
        @dragenter.prevent="dragging = true" @dragover.prevent="dragging = true"
        @dragleave.prevent="dragging = false" @drop.prevent="onDrop">
        <t-icon :name="selectedFile ? 'file' : 'upload'" size="22px" class="replace-picker-icon" />
        <div class="replace-picker-text">
          <strong v-if="selectedFile" class="replace-picker-name">{{ selectedFile.name }}</strong>
          <strong v-else>{{ $t('knowledgeBase.documentUpdate.chooseFile') }}</strong>
          <span v-if="selectedFile" class="replace-picker-hint">{{ formatSize(selectedFile.size) }}</span>
          <span v-else class="replace-picker-hint">{{ dragging ? $t('knowledgeBase.documentUpdate.dropActive') : $t('knowledgeBase.documentUpdate.dropHint') }}</span>
        </div>
        <input ref="fileInput" class="replace-file-input" type="file" :accept="accept" @change="onFileInput" />
      </div>

      <p v-if="pickError" class="replace-alert is-error" role="alert">{{ pickError }}</p>

      <p v-else-if="selectedFile && nameHint" class="replace-hint" :class="nameHintTone">{{ nameHint }}</p>

      <div v-if="phase === 'uploading'" class="replace-progress">
        <t-progress theme="line" :percentage="Math.round(progress * 100)" :label="false" />
        <span class="replace-progress-text">{{ $t('knowledgeBase.documentUpdate.uploading') }}</span>
      </div>

      <p v-if="phase === 'submitted'" class="replace-alert is-success" role="status">
        <t-icon name="check-circle" size="16px" />
        <span>{{ $t('knowledgeBase.documentUpdate.submitted') }}</span>
      </p>
      <p v-else-if="phase === 'unchanged'" class="replace-alert is-info" role="status">
        <t-icon name="info-circle" size="16px" />
        <span>{{ $t('knowledgeBase.documentUpdate.unchanged') }}</span>
      </p>
      <p v-else-if="phase === 'error'" class="replace-alert is-error" role="alert">
        <t-icon name="error-circle" size="16px" />
        <span>{{ errorMessage }}</span>
      </p>

      <p class="replace-note">{{ $t('knowledgeBase.documentUpdate.keepNote') }}</p>

      <section class="replace-history" aria-live="polite">
        <header class="replace-history-header">
          <span>{{ $t('knowledgeBase.documentUpdate.history') }}</span>
          <t-loading v-if="historyLoading" size="14px" />
        </header>
        <p v-if="historyError" class="replace-history-empty is-error">{{ $t('knowledgeBase.documentUpdate.historyFailed') }}</p>
        <p v-else-if="!historyLoading && history.length === 0" class="replace-history-empty">
          {{ $t('knowledgeBase.documentUpdate.historyEmpty') }}
        </p>
        <ul v-else class="replace-history-list">
          <li v-for="record in history" :key="record.id" class="replace-history-item">
            <span class="replace-history-time">{{ formatTime(record.createdAt) }}</span>
            <span class="replace-history-actor" :title="record.actor">{{ displayActor(record.actor) }}</span>
            <span class="replace-history-outcome" :class="outcomeTone(record)">
              {{ outcomeLabel(record) }}
            </span>
            <span class="replace-history-size">
              {{ formatSize(record.previousFileSize) }} → {{ formatSize(record.fileSize) }}
            </span>
          </li>
        </ul>
      </section>
    </div>

    <div class="replace-footer">
      <t-button v-if="phase === 'submitted'" variant="outline" size="small" @click="viewTrace">
        {{ $t('knowledgeBase.documentUpdate.viewTrace') }}
      </t-button>
      <span class="replace-footer-spacer" />
      <t-button variant="outline" size="small" :disabled="phase === 'uploading'" @click="requestClose">
        {{ $t('common.cancel') }}
      </t-button>
      <t-button v-if="phase === 'error'" theme="primary" size="small" :disabled="!selectedFile" @click="submit">
        {{ $t('common.retry') }}
      </t-button>
      <t-button v-else theme="primary" size="small" :disabled="!canSubmit" :loading="phase === 'uploading'"
        @click="submit">
        {{ $t('knowledgeBase.documentUpdate.start') }}
      </t-button>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { useI18n } from 'vue-i18n';
import DocFileIcon from './DocumentFileIcon.vue';
import {
  listDocumentUpdateRecords,
  replaceKnowledgeFile,
  type KnowledgeUpdateRecord,
} from '@/api/knowledge-base';
import { extensionOf, type ReplaceTargetDocument } from '../documentUpdate';

const props = withDefaults(defineProps<{
  visible: boolean;
  kbId: string;
  document: ReplaceTargetDocument | null;
  /** Comma-separated accept attribute, e.g. ".md,.pdf". */
  accept?: string;
  maxSizeMb?: number;
  restrictedProject?: boolean;
}>(), {
  accept: '',
  maxSizeMb: 50,
  restrictedProject: false,
});

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void;
  (e: 'updated', payload: { id: string; changed: boolean }): void;
  (e: 'view-trace', payload: { id: string }): void;
}>();

const { t } = useI18n();
const fileInput = ref<HTMLInputElement | null>(null);
const selectedFile = ref<File | null>(null);
const dragging = ref(false);
const phase = ref<'idle' | 'uploading' | 'submitted' | 'unchanged' | 'error'>('idle');
const progress = ref(0);
const errorMessage = ref('');
const pickError = ref('');
const history = ref<KnowledgeUpdateRecord[]>([]);
const historyLoading = ref(false);
const historyError = ref(false);

const subtitle = computed(() => t('knowledgeBase.documentUpdate.subtitle', {
  name: props.document?.file_name || '',
}));
const canSubmit = computed(() =>
  Boolean(selectedFile.value) && phase.value !== 'uploading' && !pickError.value);

const expectedFileHash = computed(() => props.document?.file_hash || '');

const nameHint = computed(() => {
  const file = selectedFile.value;
  const target = props.document;
  if (!file || !target) return '';
  if (file.name === target.file_name) {
    return t('knowledgeBase.documentUpdate.sameName', { name: target.file_name });
  }
  const from = extensionOf(target.file_name || '');
  const to = extensionOf(file.name);
  if (from && to && from !== to) {
    return t('knowledgeBase.documentUpdate.typeMismatch', { from: from.toUpperCase(), to: to.toUpperCase() });
  }
  return t('knowledgeBase.documentUpdate.differentName');
});

const nameHintTone = computed(() =>
  (selectedFile.value && props.document && selectedFile.value.name === props.document.file_name)
    ? 'is-neutral'
    : 'is-warning');

watch(() => props.visible, (visible) => {
  if (visible) {
    resetForm();
    void loadHistory();
  }
});

watch(() => props.document?.id, () => {
  if (props.visible) resetForm();
});

function resetForm() {
  selectedFile.value = null;
  phase.value = 'idle';
  progress.value = 0;
  errorMessage.value = '';
  pickError.value = '';
  dragging.value = false;
  if (fileInput.value) fileInput.value.value = '';
}

function openFilePicker() {
  if (phase.value === 'uploading') return;
  fileInput.value?.click();
}

function onFileInput(event: Event) {
  const input = event.target as HTMLInputElement;
  if (input.files && input.files[0]) acceptFile(input.files[0]);
}

function onDrop(event: DragEvent) {
  dragging.value = false;
  const file = event.dataTransfer?.files?.[0];
  if (file) acceptFile(file);
}

function acceptFile(file: File) {
  pickError.value = '';
  const rejected = validateFile(file);
  if (rejected) {
    selectedFile.value = null;
    pickError.value = rejected;
    phase.value = 'idle';
    return;
  }
  selectedFile.value = file;
  phase.value = 'idle';
  errorMessage.value = '';
}

function validateFile(file: File): string {
  if (file.size === 0) return t('knowledgeBase.documentUpdate.unsupported');
  if (file.size > props.maxSizeMb * 1024 * 1024) {
    return t('common.fileSizeExceeded', { size: props.maxSizeMb });
  }
  const accepted = acceptedExtensions();
  if (accepted.length > 0) {
    const extension = extensionOf(file.name);
    if (extension && !accepted.includes(extension)) {
      return t('knowledgeBase.documentUpdate.unsupported');
    }
  }
  return '';
}

function acceptedExtensions(): string[] {
  return props.accept
    .split(',')
    .map(entry => entry.trim().toLowerCase())
    .filter(entry => entry.startsWith('.'))
    .map(entry => entry.slice(1));
}

async function submit() {
  const file = selectedFile.value;
  const target = props.document;
  if (!file || !target || phase.value === 'uploading') return;
  phase.value = 'uploading';
  progress.value = 0.02;
  errorMessage.value = '';
  try {
    const result = await replaceKnowledgeFile(target.id, {
      file,
      // Keep the document in its folder, but let the stored name follow the new
      // file: an update from .md to .pdf must also switch the parser, which the
      // server picks from the file name.
      fileName: target.folder_path ? `${target.folder_path}/${file.name}` : file.name,
      expectedFileHash: expectedFileHash.value,
      onProgress: (event: { loaded?: number; total?: number; progress?: number }) => {
        const ratio = event?.progress ?? (event?.total ? (event.loaded ?? 0) / event.total : 0);
        progress.value = Math.min(1, Math.max(0.02, Number(ratio) || 0));
      },
    });
    progress.value = 1;
    phase.value = result.changed ? 'submitted' : 'unchanged';
    emit('updated', { id: target.id, changed: result.changed });
    void loadHistory();
  } catch (error: any) {
    phase.value = 'error';
    errorMessage.value = describeError(error);
  }
}

function describeError(error: any): string {
  const code = String(error?.code || '');
  if (code === 'UPDATE_CONFLICT') return t('knowledgeBase.documentUpdate.conflict');
  if (code === 'UPDATE_IN_PROGRESS') return t('knowledgeBase.documentUpdate.inProgress');
  if (code === 'duplicate_file' || code === 'DUPLICATE_FILE') return t('knowledgeBase.documentUpdate.unchanged');
  if (code === 'FILE_TOO_LARGE') {
    return t('common.fileSizeExceeded', { size: props.maxSizeMb });
  }
  if (code === 'UNSUPPORTED_FILE' || code === 'INVALID_FILE_NAME') {
    return t('knowledgeBase.documentUpdate.unsupported');
  }
  return error?.message || t('knowledgeBase.documentUpdate.failed');
}

async function loadHistory() {
  const target = props.document;
  if (!target || !props.kbId) return;
  historyLoading.value = true;
  historyError.value = false;
  try {
    history.value = await listDocumentUpdateRecords(props.kbId, target.id, 10);
  } catch {
    history.value = [];
    historyError.value = true;
  } finally {
    historyLoading.value = false;
  }
}

function outcomeLabel(record: KnowledgeUpdateRecord): string {
  if (record.outcome === 'failed') return t('knowledgeBase.documentUpdate.outcomeFailed');
  if (!record.changed) return t('knowledgeBase.documentUpdate.outcomeUnchanged');
  return t('knowledgeBase.documentUpdate.outcomeSuccess');
}

function outcomeTone(record: KnowledgeUpdateRecord): string {
  if (record.outcome === 'failed') return 'is-error';
  if (!record.changed) return 'is-muted';
  return 'is-success';
}

function displayActor(actor?: string): string {
  if (!actor) return '—';
  const separator = actor.indexOf(':');
  return separator > 0 ? actor.slice(separator + 1) : actor;
}

function formatTime(value?: string): string {
  if (!value) return '—';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '—';
  const pad = (input: number) => String(input).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function formatSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '—';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}

function viewTrace() {
  const target = props.document;
  if (!target) return;
  emit('view-trace', { id: target.id });
  requestClose();
}

function requestClose() {
  if (phase.value === 'uploading') return;
  emit('update:visible', false);
}
</script>

<style>
.document-replace-dialog {
  overflow: hidden;
  padding: 0;
  border-radius: var(--app-radius-xs);
}

.document-replace-dialog .t-dialog__header {
  min-height: auto;
  padding: 20px 20px 0;
}

.document-replace-dialog .t-dialog__body {
  padding: 0 20px 16px;
}

.document-replace-dialog .t-dialog__close {
  top: 16px;
  right: 16px;
  width: 28px;
  height: 28px;
  border-radius: var(--app-radius-xs);
  color: var(--td-text-color-secondary);
}

.document-replace-dialog .t-dialog__close:hover {
  color: var(--td-text-color-primary);
  background: var(--td-bg-color-container-hover);
}

@media (max-width: 560px) {
  .document-replace-dialog {
    width: calc(100vw - 24px) !important;
  }
}
</style>

<style scoped lang="less">
.replace-heading {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  padding-right: 28px;
}

.replace-heading-row {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.replace-heading-icon {
  flex-shrink: 0;
  color: var(--td-text-color-secondary);
}

.replace-title {
  color: var(--td-text-color-primary);
  font-size: var(--app-text-lg);
  font-weight: 600;
  line-height: 22px;
}

.replace-subtitle {
  margin: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
  line-height: 18px;
}

.replace-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
  margin-top: 16px;
}

.replace-current {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 12px;
  background: var(--td-bg-color-secondarycontainer);
  border-radius: var(--app-radius-xs);
}

.replace-current-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
  gap: 2px;
}

.replace-current-name {
  overflow: hidden;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-base);
  font-weight: 500;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.replace-current-meta {
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
}

.replace-picker {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 16px;
  border: 1px dashed var(--td-component-stroke);
  border-radius: var(--app-radius-xs);
  cursor: pointer;
  transition: border-color var(--app-motion-fast) ease, background var(--app-motion-fast) ease;

  &:hover,
  &:focus-visible,
  &.is-dragging {
    border-color: var(--td-brand-color);
    background: var(--td-brand-color-light);
    outline: none;
  }

  &.is-invalid {
    border-color: var(--td-error-color);
  }
}

.replace-picker-icon {
  flex-shrink: 0;
  color: var(--td-brand-color);
}

.replace-picker-text {
  display: flex;
  flex-direction: column;
  min-width: 0;
  gap: 2px;
}

.replace-picker-name {
  overflow: hidden;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-base);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.replace-picker-hint {
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
}

.replace-file-input {
  display: none;
}

.replace-hint {
  margin: 0;
  font-size: var(--app-text-xs);
  line-height: 18px;

  &.is-neutral {
    color: var(--td-text-color-secondary);
  }

  &.is-warning {
    color: var(--td-warning-color);
  }
}

.replace-progress {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.replace-progress-text {
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-xs);
}

.replace-alert {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  padding: 8px 10px;
  font-size: var(--app-text-sm);
  line-height: 18px;
  border-radius: var(--app-radius-xs);

  &.is-error {
    color: var(--td-error-color-6);
    background: var(--td-error-color-1);
  }

  &.is-success {
    color: var(--td-success-color-6);
    background: var(--td-success-color-1);
  }

  &.is-info {
    color: var(--td-text-color-secondary);
    background: var(--td-bg-color-secondarycontainer);
  }
}

.replace-note {
  margin: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
  line-height: 18px;
}

.replace-history {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-top: 10px;
  border-top: 1px solid var(--td-component-stroke);
}

.replace-history-header {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  font-weight: 500;
}

.replace-history-empty {
  margin: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);

  &.is-error {
    color: var(--td-error-color-6);
  }
}

.replace-history-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin: 0;
  padding: 0;
  list-style: none;
  max-height: 148px;
  overflow-y: auto;
}

.replace-history-item {
  display: grid;
  grid-template-columns: 116px minmax(0, 1fr) 64px 112px;
  align-items: center;
  gap: 8px;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);
}

.replace-history-time {
  color: var(--td-text-color-placeholder);
  font-variant-numeric: tabular-nums;
}

.replace-history-actor {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.replace-history-outcome {
  font-weight: 500;
  text-align: right;

  &.is-success {
    color: var(--td-success-color-6);
  }

  &.is-error {
    color: var(--td-error-color-6);
  }

  &.is-muted {
    color: var(--td-text-color-placeholder);
  }
}

.replace-history-size {
  text-align: right;
  color: var(--td-text-color-placeholder);
  font-variant-numeric: tabular-nums;
}

.replace-footer {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 16px;
  padding-top: 14px;
  border-top: 1px solid var(--td-component-stroke);
}

.replace-footer-spacer {
  flex: 1;
}
</style>
