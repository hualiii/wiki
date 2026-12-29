import { get, post, put, del } from '@/utils/request'

// SynonymGroupEntity 表示一组等价词：组内所有词条指向同一实体（同一人、
// 同一零件、同一专有名词的不同叫法）。检索时命中任一词即扩展为整组。
export interface SynonymGroupEntity {
  id?: string
  tenant_id?: number
  terms: string[]
  description?: string
  enabled?: boolean
  created_by?: string
  created_at?: string
  updated_at?: string
}

// MatchPreviewResponse 是"试一试"接口的返回：命中的同义词组 + 扩展后的查询串
export interface MatchPreviewResponse {
  matched_groups: SynonymGroupEntity[]
  expanded_query: string
}

// Create a new synonym group
export function createSynonymGroup(data: Partial<SynonymGroupEntity>) {
  return post('/api/v1/synonyms', data)
}

// List all synonym groups for the current tenant
export function listSynonymGroups() {
  return get('/api/v1/synonyms')
}

// Update an existing synonym group (terms must be complete on every update)
export function updateSynonymGroup(id: string, data: Partial<SynonymGroupEntity>) {
  return put(`/api/v1/synonyms/${id}`, data)
}

// Delete a synonym group
export function deleteSynonymGroup(id: string) {
  return del(`/api/v1/synonyms/${id}`)
}

// Preview which groups a query hits and how it expands, without searching
export async function matchSynonymGroups(query: string): Promise<MatchPreviewResponse> {
  const res: any = await post('/api/v1/synonyms/match', { query })
  return (res.data ?? res) as MatchPreviewResponse
}
