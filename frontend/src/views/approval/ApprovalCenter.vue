<template>
  <div class="approval-center">
    <div class="dp-section-head">
      <div class="dp-section-head__copy">
        <h2 class="dp-section-head__title">{{ t('approvalCenter.title') }}</h2>

      </div>
    </div>


    <!-- 标签页 -->
    <t-tabs v-model="activeTab" class="approval-tabs">
      <t-tab-panel value="pending" :label="pendingTabLabel" />
      <t-tab-panel value="mine" :label="t('approvalCenter.tabs.mine')" />
      <t-tab-panel v-if="canViewRecords" value="records" :label="t('approvalCenter.tabs.records')" />
    </t-tabs>

    <!-- 工具栏 -->
    <div class="dp-toolbar">
      <t-select
        v-if="kbOptions.length > 0"
        v-model="filterKbId"
        class="dp-toolbar__field"
        clearable
        :placeholder="t('approvalCenter.filters.kb')"
      >
        <t-option v-for="kb in kbOptions" :key="kb.id" :value="kb.id" :label="kb.name" />
      </t-select>
      <t-select v-model="filterStatus" class="dp-toolbar__field" clearable :placeholder="t('approvalCenter.filters.status')">
        <t-option v-for="st in statusOptions" :key="st.value" :value="st.value" :label="st.label" />
      </t-select>
      <t-select v-model="filterOperation" class="dp-toolbar__field" clearable :placeholder="t('approvalCenter.filters.operation')">
        <t-option v-for="op in operationOptions" :key="op" :value="op" :label="t(`approvalCenter.operations.${op}`)" />
      </t-select>
      <t-input v-model="filterKeyword" class="dp-toolbar__search" clearable :placeholder="t('approvalCenter.filters.keyword')"
        @enter="load(1)" />
      <t-button variant="outline" @click="load(1)">{{ t('common.search') }}</t-button>
      <t-button
        v-if="activeTab === 'pending'"
        variant="text"
        size="small"
        @click="toggleSelectAll(true)"
      >{{ t('approvalCenter.selectAll') }}</t-button>
      <t-button
        v-if="activeTab === 'pending' && selectedCount > 0"
        variant="text"
        size="small"
        @click="clearSelection"
      >{{ t('approvalCenter.clearSelection') }}</t-button>
    </div>

    <div v-if="showBatchBar && selectedCount > 0" class="batch-bar">
      <span class="batch-bar__label">{{ t('approvalCenter.selected', { count: selectedCount }) }}</span>
      <t-button size="small" theme="primary" @click="batchDecide('approve')">{{ t('approvalCenter.actions.approve') }}</t-button>
      <t-button size="small" theme="danger" variant="outline" @click="batchDecide('reject')">{{ t('approvalCenter.actions.reject') }}</t-button>
      <t-button size="small" variant="text" @click="toggleSelectAll(true)">{{ t('approvalCenter.selectAll') }}</t-button>
      <t-button size="small" variant="text" @click="clearSelection">{{ t('approvalCenter.clearSelection') }}</t-button>
    </div>
    <div class="data-table-shell">
      <t-table
        row-key="id"
        :loading="loading"
        :data="rows"
        :columns="columns"
        :hover="true"
        :table-layout="'fixed'"
        height="calc(100vh - 300px)"
        class="approval-table"
      >
        <template #row-select="{ row }">
          <t-checkbox
            v-if="row.status === 'pending' && canReviewRow(row)"
            :checked="isSelected(row)"
            @change="(v: boolean) => toggleSelect(row, v)"
          />
        </template>
        <template #target_title_snapshot="{ row }">
          <button type="button" class="approval-link" :title="row.target_title_snapshot" @click="openDetail(row)">
            {{ row.target_title_snapshot || t(`approvalCenter.operations.${row.operation}`) }}
          </button>
          <t-tag v-if="row.batch_id" size="small" theme="default" class="approval-batch-chip">
            {{ t('approvalCenter.batch') }} · {{ shortBatchId(row.batch_id) }}
          </t-tag>
        </template>
        <template #applicant_user_id="{ row }">
          <span :title="row.applicant_user_id">{{ row.applicant_name || shortUserId(row.applicant_user_id) }}</span>
        </template>
        <template #reviewer="{ row }">
          <span v-if="row.reviewer_user_id" :title="row.reviewer_user_id">
            {{ row.reviewer_name || shortUserId(row.reviewer_user_id) }}
          </span>
          <span
            v-else-if="(row.reviewer_candidate_names || []).length"
            class="approval-reviewer-candidates"
            :title="row.reviewer_candidates.join(', ')"
          >
            {{ row.reviewer_candidate_names.join('、') }}
          </span>
          <span v-else>-</span>
        </template>
        <template #operation="{ row }">
          <t-tag size="small" variant="outline">{{ t(`approvalCenter.operations.${row.operation}`) }}</t-tag>
        </template>
        <template #status="{ row }">
          <span class="dp-status" :class="`dp-status--${statusTone(displayStatus(row.status))}`">
            {{ t(`approvalCenter.statuses.${displayStatus(row.status)}`) }}
          </span>
        </template>
        <template #created_at="{ row }">
          {{ formatTime(row.created_at) }}
        </template>
        <template #actions="{ row }">
          <div class="approval-actions">
            <template v-if="row.status === 'pending' && canReviewRow(row)">
              <t-button size="small" theme="primary" variant="outline" @click="decide(row, 'approve')">
                {{ t('approvalCenter.actions.approve') }}
              </t-button>
              <t-button size="small" theme="danger" variant="outline" @click="decide(row, 'reject')">
                {{ t('approvalCenter.actions.reject') }}
              </t-button>
            </template>
            <t-button
              v-else-if="row.status === 'pending' && isMine(row)"
              size="small" variant="outline"
              @click="cancelRequest(row)"
            >
              {{ t('approvalCenter.actions.cancel') }}
            </t-button>
            <t-button
              v-if="row.status === 'failed' && canReviewRow(row)"
              size="small" variant="outline"
              @click="retryRequest(row)"
            >
              {{ t('approvalCenter.actions.retry') }}
            </t-button>
            <t-button size="small" variant="text" @click="openDetail(row)">
              {{ t('approvalCenter.actions.detail') }}
            </t-button>
          </div>
        </template>
        <template #empty>
          <t-empty :title="t('approvalCenter.empty')" />
        </template>
      </t-table>
    </div>

    <div class="approval-pagination">
      <t-pagination
        v-model:current="page"
        v-model:pageSize="pageSize"
        :total="total"
        :show-page-size="false"
        @current-change="load()"
        @page-size-change="load(1)"
      />
    </div>

    <ApprovalRequestDrawer
      v-model:visible="detailVisible"
      :request-id="detailId"
      :can-review="detailCanReview"
      @decided="onDecided"
    />

    <!-- 批量通过/驳回对话框 -->
    <t-dialog
      v-model:visible="batchDialogVisible"
      :header="batchActionKind === 'approve' ? t('approvalCenter.batchApproveTitle') : t('approvalCenter.batchRejectTitle')"
      :confirm-btn="{ content: t(`approvalCenter.actions.${batchActionKind}`), theme: batchActionKind === 'approve' ? 'primary' : 'danger', loading: batchBusy }"
      @confirm="confirmBatch"
    >
      <p v-if="batchActionKind === 'reject'" class="approval-reject-hint">{{ t('approvalCenter.rejectHint') }}</p>
      <t-textarea v-model="batchComment" :autosize="{ minRows: 3, maxRows: 6 }"
        :placeholder="batchActionKind === 'reject' ? t('approvalCenter.rejectRequired') : ''" />
    </t-dialog>

    <!-- 驳回意见 -->
    <t-dialog
      v-model:visible="rejectDialogVisible"
      :header="t('approvalCenter.rejectTitle')"
      :confirm-btn="{ content: t('approvalCenter.actions.reject'), theme: 'danger', loading: actionBusy }"
      @confirm="confirmReject"
    >
      <p class="approval-reject-hint">{{ t('approvalCenter.rejectHint') }}</p>
      <t-textarea v-model="rejectComment" :autosize="{ minRows: 3, maxRows: 6 }" />
    </t-dialog>

    <!-- 通过意见（可选） -->
    <t-dialog
      v-model:visible="approveDialogVisible"
      :header="t('approvalCenter.approveTitle')"
      :confirm-btn="{ content: t('approvalCenter.actions.approve'), theme: 'primary', loading: actionBusy }"
      @confirm="confirmApprove"
    >
      <p class="approval-reject-hint">{{ t('approvalCenter.approveHint') }}</p>
      <t-textarea v-model="approveComment" :autosize="{ minRows: 2, maxRows: 4 }" />
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import {
  listApprovalRequests,
  batchReview as batchReviewApi,
  approveApprovalRequest,
  rejectApprovalRequest,
  cancelApprovalRequest,
  retryApprovalRequest,
  getApprovalStats,
  type ApprovalRequest,
  type ApprovalStats,
  type ApprovalBox,
} from '@/api/approval'
import { useApprovalStore } from '@/stores/approval'
import { useAuthStore } from '@/stores/auth'
import { useChatResourcesStore } from '@/stores/chatResources'
import { listKnowledgeBases } from '@/api/knowledge-base'
import ApprovalRequestDrawer from './ApprovalRequestDrawer.vue'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const approvalStore = useApprovalStore()
const authStore = useAuthStore()
const chatResources = useChatResourcesStore()

const activeTab = ref<'pending' | 'mine' | 'records'>(((route.query.tab as any) || 'pending'))
const loading = ref(false)
const rows = ref<ApprovalRequest[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)
const filterKbId = ref('')
const filterStatus = ref('')
const filterOperation = ref('')
const filterKeyword = ref('')
const kbOptions = ref<Array<{ id: string; name: string }>>([])
const stats = ref<ApprovalStats | null>(null)
const showStats = computed(() => authStore.hasRole('admin') || activeTab.value === 'records')

const detailVisible = ref(false)
const detailId = ref('')
const detailCanReview = ref(false)

const rejectDialogVisible = ref(false)
const rejectComment = ref('')
const rejectTarget = ref<ApprovalRequest | null>(null)
const approveDialogVisible = ref(false)
const approveComment = ref('')
const approveTarget = ref<ApprovalRequest | null>(null)
const actionBusy = ref(false)
const selectedIds = ref<Set<string>>(new Set())
const batchComment = ref('')
const batchDialogVisible = ref(false)
const batchActionKind = ref<'approve' | 'reject'>('approve')

// 记录页仅对有审批权的人开放（管理员或建过库的人）；后端仍会再校验。
const canViewRecords = computed(() => authStore.hasRole('admin') || authStore.hasRole('contributor'))

const selectedCount = computed(() => selectedIds.value.size)
const showBatchBar = computed(() => selectedCount.value > 0 && activeTab.value === 'pending')

const pendingTabLabel = computed(() => {
  const label = t('approvalCenter.tabs.pending')
  return approvalStore.pendingCount > 0 ? `${label} (${approvalStore.pendingCount})` : label
})

const statusOptions = computed(() =>
  ['pending', 'approved', 'applying', 'applied', 'rejected', 'cancelled', 'failed', 'conflicted'].map(v => ({
    value: v,
    label: t(`approvalCenter.statuses.${v}`),
  })),
)

const operationOptions = [
  'create_file', 'create_url', 'create_manual', 'create_passage',
  'update_info', 'update_manual', 'update_image_info', 'replace_source',
  'delete', 'move_folder', 'rename_folder', 'move_kb', 'metadata',
  'chunk_edit', 'chunk_revert',
  'faq_create', 'faq_update', 'faq_delete', 'faq_tag_batch', 'faq_import',
  'wiki_create', 'wiki_update', 'wiki_delete',
]

const boxForTab = computed(() => (activeTab.value === 'mine' ? 'submitted' : activeTab.value) as ApprovalBox)

const columns = computed(() => {
  const base = [
    { colKey: 'row-select', title: '', width: 50 },
    { colKey: 'target_title_snapshot', title: t('approvalCenter.columns.title'), minWidth: 220 },
    { colKey: 'operation', title: t('approvalCenter.columns.operation'), width: 130 },
    { colKey: 'applicant_user_id', title: t('approvalCenter.columns.applicant'), width: 150 },
    { colKey: 'reviewer', title: t('approvalCenter.columns.reviewer'), width: 150 },
    { colKey: 'status', title: t('approvalCenter.columns.status'), width: 110 },
    { colKey: 'created_at', title: t('approvalCenter.columns.submittedAt'), width: 160 },
    { colKey: 'actions', title: t('approvalCenter.columns.actions'), width: 230 },
  ]
  return base
})

// approved 的申请即刻进入执行；对用户合并为一个「执行中」状态。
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

const formatTime = (value?: string) => {
  if (!value) return '-'
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleString()
}

const percentLabel = (rate?: number) => {
  if (rate === undefined || rate === null) return '-'
  return `${Math.round(rate * 100)}%`
}

const hoursLabel = (hours?: number) => {
  if (hours === undefined || hours === null) return '-'
  return hours < 1 ? `${Math.round(hours * 60)} min` : `${hours.toFixed(1)} h`
}

const shortBatchId = (id: string) => id.slice(0, 8)

const shortUserId = (id?: string) => (id && id.length > 12 ? `${id.slice(0, 8)}…` : id || '-')

const isMine = (row: ApprovalRequest) => row.applicant_user_id !== undefined

const canReviewRow = (row: ApprovalRequest) => {
  // 后端是权威校验；管理员/知识库创建者显示审批按钮。
  // 我的提交标签：无其他候选审批人时申请人也可能被允许自审（唯一审批人），
  // 同样展示按钮，权限由后端最终裁定。
  if (row.status !== 'pending') return false
  if (activeTab.value === 'mine') {
    return (row.reviewer_candidates || []).length === 0
  }
  if (authStore.hasRole('admin')) return true
  const kb = kbOptions.value.find(k => k.id === row.knowledge_base_id)
  return !!kb && (kb as any).creator_id === authStore.currentUserId
}

const load = async (targetPage?: number) => {
  if (targetPage) page.value = targetPage
  loading.value = true
  try {
    const res = await listApprovalRequests({
      box: boxForTab.value,
      knowledge_base_id: filterKbId.value || undefined,
      status: filterStatus.value || undefined,
      operation: filterOperation.value || undefined,
      keyword: filterKeyword.value || undefined,
      page: page.value,
      page_size: pageSize.value,
    })
    rows.value = res?.data?.items || []
    total.value = res?.data?.total || 0
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.loadFailed'))
  } finally {
    loading.value = false
  }
}

const loadKbOptions = async () => {
  try {
    const res: any = await listKnowledgeBases({ creator: 'all' })
    kbOptions.value = (res?.data || []).map((kb: any) => ({ id: kb.id, name: kb.name, creator_id: kb.creator_id }))
    chatResources.invalidate()
  } catch {
    kbOptions.value = []
  }
}

const loadStats = async () => {
  try {
    const res = await getApprovalStats(30)
    stats.value = res?.data || null
  } catch {
    stats.value = null
  }
}

const toggleSelect = (row: ApprovalRequest, checked: boolean) => {
  if (checked) selectedIds.value.add(row.id)
  else selectedIds.value.delete(row.id)
  selectedIds.value = new Set(selectedIds.value)
}

const toggleSelectAll = (checked: boolean) => {
  for (const row of rows.value) {
    if (row.status === 'pending' && canReviewRow(row)) {
      if (checked) selectedIds.value.add(row.id)
      else selectedIds.value.delete(row.id)
    }
  }
  selectedIds.value = new Set(selectedIds.value)
}

const isSelected = (row: ApprovalRequest) => selectedIds.value.has(row.id)

const clearSelection = () => { selectedIds.value = new Set() }

const openDetail = (row: ApprovalRequest) => {
  detailId.value = row.id
  detailCanReview.value = canReviewRow(row) || row.status === 'failed'
  detailVisible.value = true
}

const decide = (row: ApprovalRequest, kind: 'approve' | 'reject') => {
  if (kind === 'reject') {
    rejectTarget.value = row
    rejectComment.value = ''
    rejectDialogVisible.value = true
  } else {
    approveTarget.value = row
    approveComment.value = ''
    approveDialogVisible.value = true
  }
}

const confirmApprove = async () => {
  const target = approveTarget.value
  if (!target) return
  actionBusy.value = true
  try {
    await approveApprovalRequest(target.id, approveComment.value.trim())
    MessagePlugin.success(t('approvalCenter.toasts.approved'))
    approveDialogVisible.value = false
    approvalStore.decrement()
    await load()
    void loadStats()
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  } finally {
    actionBusy.value = false
  }
}

const confirmReject = async () => {
  const target = rejectTarget.value
  if (!target) return
  if (!rejectComment.value.trim()) {
    MessagePlugin.warning(t('approvalCenter.rejectRequired'))
    return
  }
  actionBusy.value = true
  try {
    await rejectApprovalRequest(target.id, rejectComment.value.trim())
    MessagePlugin.success(t('approvalCenter.toasts.rejected'))
    rejectDialogVisible.value = false
    approvalStore.decrement()
    await load()
    void loadStats()
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  } finally {
    actionBusy.value = false
  }
}

const cancelRequest = async (row: ApprovalRequest) => {
  try {
    await cancelApprovalRequest(row.id)
    MessagePlugin.success(t('approvalCenter.toasts.cancelled'))
    await load()
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  }
}

const retryRequest = async (row: ApprovalRequest) => {
  try {
    await retryApprovalRequest(row.id)
    MessagePlugin.success(t('approvalCenter.toasts.retryStarted'))
    await load()
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  }
}

const batchBusy = ref(false)

const batchDecide = (kind: 'approve' | 'reject') => {
  if (selectedCount.value === 0) return
  batchActionKind.value = kind
  batchComment.value = ''
  batchDialogVisible.value = true
}

const confirmBatch = async () => {
  const ids = Array.from(selectedIds.value)
  const kind = batchActionKind.value
  if (kind === 'reject' && !batchComment.value.trim()) {
    MessagePlugin.warning(t('approvalCenter.rejectRequired'))
    return
  }
  batchBusy.value = true
  try {
    const res = await batchReviewApi(kind, ids, batchComment.value.trim())
    const failed = res?.data?.failed || []
    if (failed.length > 0) {
      MessagePlugin.warning(t('approvalCenter.batchPartial', { ok: res?.data?.succeeded?.length ?? 0, bad: failed.length }))
    } else {
      MessagePlugin.success(t('approvalCenter.toasts.batchDone', { count: ids.length }))
    }
    batchDialogVisible.value = false
    approvalStore.refresh()
    await load()
    void loadStats()
  } catch (e: any) {
    MessagePlugin.error(e?.message || t('approvalCenter.actionFailed'))
  } finally {
    batchBusy.value = false
    clearSelection()
  }
}

const onDecided = () => {
  approvalStore.decrement()
  void load()
  void loadStats()
}

watch(activeTab, tab => {
  router.replace({ query: { ...route.query, tab } })
  filterStatus.value = ''
  load(1)
  if (tab === 'records') void loadStats()
})

onMounted(() => {
  void loadKbOptions()
  void load(1)
  void loadStats()
})
</script>

<style scoped lang="less">
.approval-center {
  padding: 16px 24px 32px;
  max-width: 1280px;
  margin: 0 auto;
}

.stats-section {
  margin-bottom: 12px;
}

.stats-grid {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 16px;
}

.stat-card {
  background: var(--td-bg-color-secondarycontainer);
  border-radius: var(--app-radius-md);
  padding: 20px;
  text-align: center;
}

.stat-value {
  font-size: 28px;
  font-weight: 700;
  color: var(--td-brand-color);
}

.stat-label {
  margin-top: 4px;
  color: var(--td-text-color-secondary);
  font-size: 13px;
}

.approval-tabs {
  margin: 8px 0 12px;
}

.dp-toolbar {
  display: flex;
  gap: 8px;
  align-items: center;
  margin-bottom: 12px;
  flex-wrap: wrap;
}

.dp-toolbar__field {
  width: 180px;
}

.dp-toolbar__search {
  width: 220px;
}

.data-table-shell {
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-md);
  overflow-x: auto;
}

.approval-table {
  min-width: 1080px;
  // 固定表格高度：表头吸顶、数据区内部滚动，页码始终固定在下方。
  :deep(.t-table__content) {
    height: calc(100vh - 300px);
    min-height: 280px;
  }
}

.approval-link {
  background: none;
  border: none;
  padding: 0;
  color: var(--td-brand-color);
  cursor: pointer;
  text-align: left;
  display: block;
  max-width: 260px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.approval-batch-chip {
  margin-left: 6px;
}

.approval-actions {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
  white-space: nowrap;
}

.approval-pagination {
  display: flex;
  justify-content: flex-end;
  margin-top: 12px;
}

/* 批量操作栏 */
.batch-bar {
  display: flex;
  gap: 8px;
  align-items: center;
  margin-bottom: 8px;
  padding: 8px 12px;
  background: var(--td-brand-color-1, rgba(0, 100, 250, 0.06));
  border-radius: var(--app-radius-sm);
}

.batch-bar__label {
  color: var(--td-text-color-primary);
  font-weight: 500;
  font-size: 13px;
  margin-right: 4px;
}

.approval-reject-hint {
  margin: 0 0 8px;
  color: var(--td-text-color-secondary);
  font-size: 13px;
}

.dp-status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
}

.dp-status::before {
  content: '';
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
}

.dp-status--success { color: var(--td-success-color); }
.dp-status--warning { color: var(--td-warning-color); }
.dp-status--danger { color: var(--td-error-color); }
.dp-status--info { color: var(--td-brand-color); }
.dp-status--default { color: var(--td-text-color-secondary); }
</style>
