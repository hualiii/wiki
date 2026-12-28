<template>
  <SettingDrawer
    v-model:visible="visible"
    :title="detail?.target_title_snapshot || t('approvalCenter.detail.title')"
    :description="detail ? t(`approvalCenter.operations.${detail.operation}`) : ''"
    icon="secured"
    width="760px"
    :min-width="560"
    :max-width="1100"
    storage-key="setting-drawer:width:approval-detail"
    hide-footer
  >
    <div v-if="loadError" role="alert" class="ap-error">
      <t-icon name="error-circle" />
      <span>{{ loadError }}</span>
    </div>
    <div v-else-if="loading" class="ap-loading">
      <t-loading size="small" />
    </div>
    <template v-else-if="detail">
      <!-- 状态与审批信息 -->
      <div class="setting-drawer__section">
        <h4 class="setting-drawer__section-title">{{ t('approvalCenter.detail.statusSection') }}</h4>
        <div class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.columns.status') }}</span>
          <span class="dp-status" :class="`dp-status--${statusTone(displayStatus(detail.status))}`">
            {{ t(`approvalCenter.statuses.${displayStatus(detail.status)}`) }}
          </span>
        </div>
        <div v-if="detail.reviewer_user_id" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.reviewer') }}</span>
          <span>{{ detail.reviewer_name || detail.reviewer_user_id }}</span>
        </div>
        <div v-else-if="(detail.reviewer_candidates || []).length" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.reviewer') }}</span>
          <span>{{ detail.reviewer_candidates.join('、') }}</span>
        </div>
        <div v-if="detail.review_comment" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.reviewComment') }}</span>
          <span>{{ detail.review_comment }}</span>
        </div>
        <div v-if="detail.failure_message" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.failure') }}</span>
          <span class="ap-failure">{{ detail.failure_message }}</span>
        </div>
        <div class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.columns.submittedAt') }}</span>
          <span>{{ formatTime(detail.created_at) }}</span>
        </div>
        <div v-if="detail.applied_at" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.appliedAt') }}</span>
          <span>{{ formatTime(detail.applied_at) }}</span>
        </div>
        <div v-if="detail.result_knowledge_id" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.resultDoc') }}</span>
          <span class="ap-mono">{{ detail.result_knowledge_id }}</span>
        </div>
      </div>

      <!-- 内容对比 -->
      <div class="setting-drawer__section">
        <h4 class="setting-drawer__section-title">{{ t('approvalCenter.detail.diffSection') }}</h4>
        <div v-if="showDiff" class="ap-diff">
          <div
            v-for="(line, index) in diffLines"
            :key="index"
            class="ap-diff__line"
            :class="`ap-diff__line--${line.type}`"
          >
            <span class="ap-diff__mark">{{ line.type === 'add' ? '+' : line.type === 'del' ? '-' : ' ' }}</span>
            <span class="ap-diff__text">{{ line.text || ' ' }}</span>
          </div>
        </div>
        <div v-else class="ap-kv-grid">
          <div v-for="(value, key) in summaryKV" :key="key" class="ap-kv">
            <span class="ap-kv__key">{{ key }}</span>
            <span>{{ value }}</span>
          </div>
        </div>
        <p class="ap-hint">{{ t('approvalCenter.detail.diffHint') }}</p>
      </div>

      <!-- 附件 -->
      <div v-if="hasAttachments" class="setting-drawer__section">
        <h4 class="setting-drawer__section-title">{{ t('approvalCenter.detail.attachmentSection') }}</h4>
        <div v-for="att in attachments" :key="att.id" class="ap-kv ap-attachment">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.stagedFile') }}</span>
          <span class="ap-attachment__name" :title="att.original_filename">{{ att.original_filename }}</span>
          <t-button size="small" variant="outline" :loading="downloadingId === att.id" @click="downloadFile(att)">
            {{ t('approvalCenter.actions.download') }}
          </t-button>
        </div>
      </div>

      <!-- 申请信息 -->
      <div class="setting-drawer__section">
        <h4 class="setting-drawer__section-title">{{ t('approvalCenter.detail.requestSection') }}</h4>
        <div class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.columns.applicant') }}</span>
          <span>{{ detail.applicant_name || detail.applicant_user_id }}</span>
        </div>
        <div v-if="detail.reason" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.reason') }}</span>
          <span>{{ detail.reason }}</span>
        </div>
        <div v-if="detail.folder_path" class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.folder') }}</span>
          <span>{{ detail.folder_path }}</span>
        </div>
        <div class="ap-kv">
          <span class="ap-kv__key">{{ t('approvalCenter.detail.targetDoc') }}</span>
          <span class="ap-mono">{{ detail.target_knowledge_id || '-' }}</span>
        </div>
      </div>

      <!-- 操作 -->
      <div class="ap-actions">
        <template v-if="detail.status === 'pending' && canReview">
          <t-button theme="primary" :loading="busy" @click="approveDialogVisible = true; approveComment = ''">
            {{ t('approvalCenter.actions.approve') }}
          </t-button>
          <t-button theme="danger" variant="outline" :loading="busy" @click="rejectDialogVisible = true; rejectComment = ''">
            {{ t('approvalCenter.actions.reject') }}
          </t-button>
        </template>
        <t-button
          v-else-if="detail.status === 'pending' && isApplicant"
          variant="outline" :loading="busy"
          @click="doCancel"
        >
          {{ t('approvalCenter.actions.cancel') }}
        </t-button>
        <t-button
          v-if="detail.status === 'failed' && canReview"
          variant="outline" :loading="busy"
          @click="doRetry"
        >
          {{ t('approvalCenter.actions.retry') }}
        </t-button>
      </div>

      <!-- 通过（意见可选） -->
      <t-dialog
        v-model:visible="approveDialogVisible"
        :header="t('approvalCenter.approveTitle')"
        :confirm-btn="{ content: t('approvalCenter.actions.approve'), theme: 'primary', loading: busy }"
        @confirm="doApprove"
      >
        <p class="ap-hint">{{ t('approvalCenter.approveHint') }}</p>
        <t-textarea v-model="approveComment" :autosize="{ minRows: 2, maxRows: 4 }" />
      </t-dialog>

      <!-- 驳回（意见必填） -->
      <t-dialog
        v-model:visible="rejectDialogVisible"
        :header="t('approvalCenter.rejectTitle')"
        :confirm-btn="{ content: t('approvalCenter.actions.reject'), theme: 'danger', loading: busy }"
        @confirm="doReject"
      >
        <p class="ap-hint">{{ t('approvalCenter.rejectHint') }}</p>
        <t-textarea v-model="rejectComment" :autosize="{ minRows: 3, maxRows: 6 }" />
      </t-dialog>
    </template>
  </SettingDrawer>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import SettingDrawer from '@/components/settings/SettingDrawer.vue'
import {
  getApprovalRequest,
  cancelApprovalRequest,
  retryApprovalRequest,
  approveApprovalRequest,
  rejectApprovalRequest,
  listApprovalAttachments,
  downloadApprovalAttachment,
  type ApprovalRequest,
  type ApprovalAttachment,
} from '@/api/approval'
import { diffWikiLines, type WikiDiffLine } from '@/utils/wikiLineDiff'

const props = defineProps<{
  visible: boolean
  requestId: string
  canReview?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void
  (e: 'decided'): void
}>()

const { t } = useI18n()
const detail = ref<ApprovalRequest | null>(null)
const loading = ref(false)
const loadError = ref('')
const busy = ref(false)
const approveDialogVisible = ref(false)
const approveComment = ref('')
const rejectDialogVisible = ref(false)
const rejectComment = ref('')
const attachments = ref<ApprovalAttachment[]>([])
const downloadingId = ref('')
const hasAttachments = computed(() => attachments.value.length > 0)

const downloadFile = async (att: ApprovalAttachment) => {
  downloadingId.value = att.id
  try {
    await downloadApprovalAttachment(att)
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  } finally {
    downloadingId.value = ''
  }
}

const visible = computed({
  get: () => props.visible,
  set: (val) => emit('update:visible', val),
})

const isApplicant = computed(() => !!detail.value)

const load = async () => {
  if (!props.requestId || !props.visible) return
  loading.value = true
  loadError.value = ''
  try {
    const res = await getApprovalRequest(props.requestId)
    detail.value = res?.data || null
    attachments.value = []
    if (detail.value) {
      try {
        const atts = await listApprovalAttachments(props.requestId)
        attachments.value = atts?.data || []
      } catch {
        attachments.value = []
      }
    }
  } catch (e: any) {
    loadError.value = e?.message || t('approvalCenter.loadFailed')
    detail.value = null
  } finally {
    loading.value = false
  }
}

watch(() => [props.visible, props.requestId], () => void load(), { immediate: true })

const displayStatus = (status: string) => (status === 'approved' ? 'applying' : status)

const statusTone = (status: string) => {
  switch (status) {
    case 'applied': return 'success'
    case 'pending': return 'warning'
    case 'approved':
    case 'applying': return 'info'
    case 'rejected':
    case 'failed': return 'danger'
    default: return 'default'
  }
}

const formatTime = (value?: string | null) => {
  if (!value) return '-'
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? String(value) : d.toLocaleString()
}

const oldContent = computed(() => {
  const snap: any = detail.value?.before_snapshot || {}
  if (typeof snap.content === 'string') return snap.content
  return ''
})

const newContent = computed(() => {
  const p: any = detail.value?.payload || {}
  if (typeof p.content === 'string') return p.content
  if (p.manual_knowledge_payload && typeof p.manual_knowledge_payload.content === 'string') {
    return p.manual_knowledge_payload.content
  }
  return ''
})

const showDiff = computed(() => !!(oldContent.value || newContent.value))
const diffLines = computed<WikiDiffLine[]>(() =>
  showDiff.value ? diffWikiLines(oldContent.value, newContent.value) : [],
)

const summaryKV = computed<Record<string, string>>(() => {
  const d: any = detail.value
  if (!d) return {}
  const before: any = d.before_snapshot || {}
  const payload: any = d.payload || {}
  const kv: Record<string, string> = {}
  const put = (key: string, oldValue: any, newValue: any) => {
    const o = summarizeValue(oldValue)
    const n = summarizeValue(newValue)
    if (o === n) return `${o}`
    return `${o} → ${n}`
  }
  if ('title' in before || 'title' in payload) {
    kv[t('approvalCenter.detail.kv.title')] = put('title', before.title, payload.title)
  }
  if ('description' in before || 'description' in payload) {
    kv[t('approvalCenter.detail.kv.description')] = put('description', before.description, payload.description)
  }
  if ('folder_path' in before || 'folder_path' in payload) {
    kv[t('approvalCenter.detail.folder')] = put('folder', before.folder_path, payload.folder_path)
  }
  if ('from_path' in payload) {
    kv[t('approvalCenter.detail.kv.renameFrom')] = payload.from_path
    kv[t('approvalCenter.detail.kv.renameTo')] = payload.to_path
  }
  if ('url' in payload) kv.URL = payload.url
  if (Array.isArray(payload.tag_ids)) {
    kv[t('approvalCenter.detail.kv.tags')] = payload.tag_ids.join(', ')
  }
  if (typeof payload.image_info === 'string' && payload.image_info) {
    kv[t('approvalCenter.detail.kv.imageInfo')] = payload.image_info.slice(0, 200)
  }
  if (payload.revert_revision) {
    kv[t('approvalCenter.detail.kv.revertTo')] = String(payload.revert_revision)
  }
  return kv
})

const summarizeValue = (value: any) => {
  if (value === null || value === undefined) return '-'
  if (typeof value === 'string') return value.length > 120 ? `${value.slice(0, 120)}…` : value
  if (typeof value === 'object') return JSON.stringify(value).slice(0, 160)
  return String(value)
}

const stagedFileHint = computed(() => {
  const p: any = detail.value?.payload || {}
  return p.file_name || p.original_filename || ''
})

const act = async (action: () => Promise<unknown>, successKey: string) => {
  if (!detail.value) return
  busy.value = true
  try {
    await action()
    MessagePlugin.success(t(successKey))
    emit('decided')
    visible.value = false
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  } finally {
    busy.value = false
  }
}

const doApprove = () =>
  act(async () => {
    await approveApprovalRequest(detail.value!.id, approveComment.value.trim())
  }, 'approvalCenter.toasts.approved')

const doReject = () => {
  if (!rejectComment.value.trim()) {
    MessagePlugin.warning(t('approvalCenter.rejectRequired'))
    return Promise.resolve()
  }
  return act(async () => {
    await rejectApprovalRequest(detail.value!.id, rejectComment.value.trim())
  }, 'approvalCenter.toasts.rejected')
}

const doCancel = () =>
  act(() => cancelApprovalRequest(detail.value!.id), 'approvalCenter.toasts.cancelled')
const doRetry = () =>
  act(() => retryApprovalRequest(detail.value!.id), 'approvalCenter.toasts.retryStarted')
</script>

<style scoped lang="less">
.ap-error {
  display: flex;
  gap: 8px;
  color: var(--td-error-color);
  align-items: center;
}

.ap-loading {
  padding: 24px;
  display: flex;
  justify-content: center;
}

.ap-kv {
  display: flex;
  gap: 12px;
  padding: 4px 0;
  font-size: 13px;
  word-break: break-all;
}

.ap-kv__key {
  flex: 0 0 120px;
  color: var(--td-text-color-secondary);
}

.ap-kv-grid {
  display: grid;
  gap: 2px;
}

.ap-mono {
  font-family: var(--td-font-family-monospace, monospace);
  font-size: 12px;
}

.ap-failure {
  color: var(--td-error-color);
}

.ap-hint {
  margin-top: 8px;
  font-size: 12px;
  color: var(--td-text-color-placeholder);
}

.ap-diff {
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-sm);
  overflow: auto;
  max-height: 420px;
  font-family: var(--td-font-family-monospace, monospace);
  font-size: 12px;
  line-height: 1.6;
}

.ap-diff__line {
  display: flex;
  gap: 8px;
  padding: 0 8px;
  white-space: pre-wrap;
  word-break: break-all;
}

.ap-diff__mark {
  flex: 0 0 12px;
  user-select: none;
}

.ap-diff__line--add {
  background: var(--td-success-color-1, rgba(0, 168, 112, 0.08));
  color: var(--td-success-color);
}

.ap-diff__line--del {
  background: var(--td-error-color-1, rgba(213, 49, 60, 0.08));
  color: var(--td-error-color);
  text-decoration: line-through;
}

.ap-actions {
  display: flex;
  gap: 8px;
  margin-top: 16px;
}
</style>

.ap-attachment {
  align-items: center;
}

.ap-attachment__name {
  flex: 1;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
