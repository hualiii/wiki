import { get, post, getDown } from '@/utils/request'

// Content-approval center API. Backend contract:
// GET  /api/v1/approvals[?box=pending|submitted|records&...]
// GET  /api/v1/approvals/pending | /submitted | /records | /pending-count | /stats
// GET  /api/v1/approvals/:id
// GET  /api/v1/approvals/:id/attachments/:attachment_id
// POST /api/v1/approvals/:id/approve | /reject | /cancel | /retry

export type ApprovalBox = 'pending' | 'submitted' | 'records'

export type ApprovalStatus =
  | 'pending'
  | 'approved'
  | 'applying'
  | 'applied'
  | 'rejected'
  | 'cancelled'
  | 'failed'
  | 'conflicted'

export interface ApprovalRequest {
  id: string
  tenant_id: number
  knowledge_base_id: string
  batch_id: string
  operation: string
  status: ApprovalStatus
  source: string
  applicant_user_id: string
  applicant_name?: string
  reviewer_name?: string
  reviewer_candidate_names?: string[]
  applicant_tenant_id: number
  target_knowledge_id: string
  target_title_snapshot: string
  folder_path: string
  reason: string
  payload: Record<string, any>
  before_snapshot: Record<string, any> | null
  base_updated_at: string | null
  base_content_hash: string
  base_chunk_revision: number | null
  reviewer_user_id: string
  reviewer_candidates: string[]
  review_comment: string
  reviewed_at: string | null
  applied_at: string | null
  failed_at: string | null
  result_knowledge_id: string
  failure_code: string
  failure_message: string
  due_at: string | null
  reminded_at: string | null
  created_at: string
  updated_at: string
}

export interface ApprovalListResult {
  items: ApprovalRequest[]
  total: number
  page: number
  page_size: number
}

export interface ApprovalStats {
  pending_for_me: number
  submitted_by_me: number
  my_open: number
  by_status: Record<string, number>
  approval_rate: number
  avg_review_hours: number
  window_days: number
}

export interface ApprovalListParams {
  box: ApprovalBox
  knowledge_base_id?: string
  status?: string
  operation?: string
  batch_id?: string
  keyword?: string
  start_time?: string
  end_time?: string
  page?: number
  page_size?: number
}

export interface ApprovalAttachment {
  id: string
  request_id: string
  original_filename: string
  storage_key: string
  mime_type: string
  size_bytes: number
  sha256: string
  created_at: string
}

const endpoint = '/api/v1/approvals'

function boxPath(box?: ApprovalBox) {
  if (box === 'pending' || box === 'submitted' || box === 'records') {
    return `${endpoint}/${box}`
  }
  return endpoint
}

export function listApprovalRequests(params: Partial<ApprovalListParams>): Promise<{ data: ApprovalListResult }> {
  const query: Record<string, any> = { ...params }
  return get(boxPath(params.box), { params: query }) as Promise<{ data: ApprovalListResult }>
}

export function getApprovalRequest(id: string): Promise<{ data: ApprovalRequest }> {
  return get(`${endpoint}/${encodeURIComponent(id)}`) as Promise<{ data: ApprovalRequest }>
}

export function listApprovalAttachments(requestId: string): Promise<{ data: ApprovalAttachment[] }> {
  return get(`${endpoint}/${encodeURIComponent(requestId)}/attachments`) as Promise<{ data: ApprovalAttachment[] }>
}

/** Trigger a browser download for one staged attachment. */
export async function downloadApprovalAttachment(attachment: ApprovalAttachment): Promise<void> {
  const blob = await fetchApprovalAttachment(attachment.request_id, attachment.id)
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = attachment.original_filename || 'attachment'
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(url)
}

export function getApprovalPendingCount(): Promise<{ data: { count: number } }> {
  return get(`${endpoint}/pending-count`) as Promise<{ data: { count: number } }>
}

export function getApprovalStats(windowDays = 30): Promise<{ data: ApprovalStats }> {
  return get(`${endpoint}/stats`, { params: { window_days: windowDays } }) as Promise<{ data: ApprovalStats }>
}

export function approveApprovalRequest(id: string, comment = ''): Promise<{ data: ApprovalRequest }> {
  return post(`${endpoint}/${encodeURIComponent(id)}/approve`, { comment }) as Promise<{ data: ApprovalRequest }>
}

export function rejectApprovalRequest(id: string, comment: string): Promise<{ data: ApprovalRequest }> {
  return post(`${endpoint}/${encodeURIComponent(id)}/reject`, { comment }) as Promise<{ data: ApprovalRequest }>
}

export interface BatchReviewResult {
  succeeded: string[]
  failed: Array<{ id: string; error: string }>
}

export function batchReview(action: 'approve' | 'reject', ids: string[], comment = ''): Promise<{ data: BatchReviewResult }> {
  return post(`${endpoint}/batch-review`, { ids, action, comment }) as Promise<{ data: BatchReviewResult }>
}

export function cancelApprovalRequest(id: string): Promise<{ data: ApprovalRequest }> {
  return post(`${endpoint}/${encodeURIComponent(id)}/cancel`, {}) as Promise<{ data: ApprovalRequest }>
}

export function retryApprovalRequest(id: string): Promise<{ data: ApprovalRequest }> {
  return post(`${endpoint}/${encodeURIComponent(id)}/retry`, {}) as Promise<{ data: ApprovalRequest }>
}

export function approvalAttachmentDownloadURL(requestId: string, attachmentId: string): string {
  return `${endpoint}/${encodeURIComponent(requestId)}/attachments/${encodeURIComponent(attachmentId)}`
}

export async function fetchApprovalAttachment(requestId: string, attachmentId: string): Promise<Blob> {
  return getDown(approvalAttachmentDownloadURL(requestId, attachmentId))
}

// ---- mutation response helpers -------------------------------------------------
//
// When a knowledge base has content approval enabled, mutation endpoints
// return { success: true, data: { approval_required: true, ... } } instead of
// executing. Callers branch on this BEFORE treating the response as success.

export interface ApprovalRequiredPayload {
  approval_required: boolean
  approval_request_id: string
  approval_batch_id?: string
  status: string
  message: string
}

export function isApprovalRequired(result: any): result is { data: ApprovalRequiredPayload } {
  return !!result && result.success === true && !!result.data?.approval_required
}
