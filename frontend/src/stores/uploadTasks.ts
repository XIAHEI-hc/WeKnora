import { defineStore } from 'pinia'
import { batchQueryKnowledge, replaceKnowledgeFile, uploadKnowledgeFile } from '@/api/knowledge-base/index'
import { useAuthStore } from './auth'
import type { KnowledgeStatusRow } from './uploadQueue'
import { createUploadTasks } from './uploadTasksCore'

export type { UploadBatch } from './uploadQueue'
export type { EnqueueUploadsInput } from './uploadTasksCore'

/**
 * Knowledge file uploads behind the floating progress panel
 * (components/upload-tasks/UploadTasksPanel.vue). Lives in a store rather than
 * the knowledge base page so uploads keep going, and stay visible, when the
 * user navigates elsewhere in the app. Behaviour is in uploadTasksCore.ts and
 * uploadQueue.ts; this file only connects it to the API and the page.
 *
 * In-place updates ride the same queue: a payload carrying `replaceTargetId`
 * calls the replace API and keeps the existing knowledge id, so the panel's
 * phases, cancel/retry and parse polling work for updates without a second
 * progress surface.
 */
export const useUploadTasksStore = defineStore('uploadTasks', () => {
  const auth = useAuthStore()

  return createUploadTasks({
    upload: (batch, payload, onProgress, signal) => {
      const progress = (event: { loaded?: number; total?: number; progress?: number }) => {
        onProgress(event.progress ?? (event.total ? (event.loaded ?? 0) / event.total : 0))
      }
      if (payload.replaceTargetId) {
        return replaceKnowledgeFile(payload.replaceTargetId, {
          file: payload.file,
          fileName: payload.fileName,
          expectedFileHash: payload.expectedFileHash,
          onProgress: progress,
          signal,
        })
      }
      return uploadKnowledgeFile(
        batch.kbId,
        {
          file: payload.file,
          fileName: payload.fileName,
          tag_ids: batch.tagIds,
          process_config: batch.processConfig,
        },
        progress,
        { signal },
      )
    },
    queryStatus: async (kbId, knowledgeIds) => {
      const query = knowledgeIds.map(id => `ids=${encodeURIComponent(id)}`).join('&')
      try {
        const result: any = await batchQueryKnowledge(query, kbId)
        return result?.success && Array.isArray(result.data) ? (result.data as KnowledgeStatusRow[]) : null
      } catch {
        return null
      }
    },
    emitListRefresh: (kbId, settled) => {
      window.dispatchEvent(new CustomEvent('knowledgeFileUploaded', { detail: { kbId, settled } }))
    },
    owner: [() => auth.user?.id, () => auth.effectiveTenantId],
  })
})
