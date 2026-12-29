<template>
  <div class="synonym-library">
    <div class="section-header">
      <h2>
        <img class="title-icon" :src="synonymIconSrc" alt="" />
        {{ t('synonymLibrary.title') }}
      </h2>
      <p class="section-description">{{ t('synonymLibrary.description') }}</p>
    </div>

    <!-- 试一试：输入一个问句，预览命中的同义词组与扩展后的关键词 -->
    <div v-if="authStore.hasRole('admin') || groups.length > 0" class="try-box">
      <t-input
        v-model="tryQuery"
        class="try-input"
        :placeholder="t('synonymLibrary.tryPlaceholder')"
        clearable
        @enter="runMatchPreview"
      >
        <template #prefix-icon><t-icon name="search" size="16px" /></template>
      </t-input>
      <t-button variant="outline" :loading="matching" :disabled="!tryQuery.trim()" @click="runMatchPreview">
        {{ t('synonymLibrary.tryButton') }}
      </t-button>
      <div v-if="tryResult" class="try-result">
        <template v-if="(tryResult.matched_groups || []).length > 0">
          <div class="try-result__row">
            <span class="try-result__label">{{ t('synonymLibrary.tryMatched') }}</span>
            <t-tag v-for="group in tryResult.matched_groups" :key="group.id" size="small" variant="light">
              {{ group.terms.join(' / ') }}
            </t-tag>
          </div>
          <div class="try-result__row">
            <span class="try-result__label">{{ t('synonymLibrary.tryExpanded') }}</span>
            <span class="try-result__query">{{ tryResult.expanded_query }}</span>
          </div>
        </template>
        <span v-else class="try-result__empty">{{ t('synonymLibrary.tryNoMatch') }}</span>
      </div>
    </div>

    <h3 class="list-section-title">{{ t('synonymLibrary.groupsTitle') }}</h3>

    <div v-if="loading" class="group-grid">
      <t-skeleton v-for="n in 3" :key="n" animation="gradient" :row-col="[{ width: '60%', height: '20px' }, { width: '100%' }]" class="group-card-skeleton" />
    </div>

    <template v-else>
      <!-- 空态只对非管理员展示；管理员直接看到带"添加"卡片的网格 -->
      <div v-if="groups.length === 0 && !authStore.hasRole('admin')" class="empty-state">
        <t-empty :title="t('synonymLibrary.emptyTitle')" :description="t('synonymLibrary.emptyDescription')" />
      </div>

      <div v-else class="group-grid">
      <div v-for="group in groups" :key="group.id" class="group-card" :class="{ 'group-card--disabled': !group.enabled }">
        <div class="group-card__header">
          <div class="group-card__terms">
            <t-tag v-for="term in group.terms" :key="term" size="medium" variant="light" class="group-card__term">
              {{ term }}
            </t-tag>
          </div>
          <div v-if="authStore.hasRole('admin')" class="group-card__actions">
            <t-switch
              :value="group.enabled"
              size="small"
              :label="[t('synonymLibrary.enabled'), t('synonymLibrary.disabled')]"
              @change="(value: any) => toggleGroup(group, value)"
            />
            <t-dropdown
              :options="groupActions"
              placement="bottom-right"
              attach="body"
              trigger="click"
              @click="(data: any) => handleGroupAction(data.value, group)"
            >
              <t-button variant="text" shape="square" size="small">
                <t-icon name="ellipsis" />
              </t-button>
            </t-dropdown>
          </div>
        </div>
        <div v-if="group.description" class="group-card__description" :title="group.description">
          {{ group.description }}
        </div>
        <div class="group-card__hint">{{ t('synonymLibrary.autoEffectiveHint') }}</div>
      </div>

      <button v-if="authStore.hasRole('admin')" type="button" class="group-card group-card--add" @click="openAddDialog">
        <span class="group-card--add__icon" aria-hidden="true"><add-icon /></span>
        <span class="group-card--add__label">{{ t('synonymLibrary.addGroup') }}</span>
      </button>
      </div>
    </template>

    <!-- 新增/编辑抽屉 — 与 WebSearchSettings 同款 SettingDrawer -->
    <SettingDrawer
      v-model:visible="showDialog"
      :title="editingGroup ? t('synonymLibrary.editGroup') : t('synonymLibrary.addGroup')"
      :confirm-loading="saving"
      @confirm="saveGroup"
    >
      <t-form ref="formRef" label-align="top" :data="groupForm" :rules="formRules">
        <t-form-item :label="t('synonymLibrary.termsLabel')" name="terms">
          <div class="term-chips">
            <t-tag
              v-for="(term, index) in groupForm.terms"
              :key="`${term}-${index}`"
              theme="primary"
              variant="light"
              closable
              @close="removeTerm(index)"
            >
              {{ term }}
            </t-tag>
            <button
              v-if="!addingTerm"
              type="button"
              class="term-chips__add"
              :aria-label="t('synonymLibrary.addTerm')"
              :title="t('synonymLibrary.addTerm')"
              @click="startAddTerm"
            >
              <t-icon name="add" size="16px" />
            </button>
            <t-input
              v-else
              ref="termInputRef"
              v-model="newTerm"
              size="small"
              class="term-chips__input"
              :placeholder="t('synonymLibrary.termInputPlaceholder')"
              @enter="confirmAddTerm"
              @blur="confirmAddTerm"
              @keydown="(_v: string, ctx?: { e?: KeyboardEvent }) => { if (ctx?.e?.key === 'Escape') cancelAddTerm() }"
            />
          </div>
          <p class="form-tip">{{ t('synonymLibrary.termsTip') }}</p>
        </t-form-item>
        <t-form-item :label="t('synonymLibrary.descriptionLabel')" name="description">
          <t-textarea
            v-model="groupForm.description"
            :placeholder="t('synonymLibrary.descriptionPlaceholder')"
            :autosize="{ minRows: 2, maxRows: 4 }"
            :maxlength="200"
          />
        </t-form-item>
        <t-form-item :label="t('synonymLibrary.enabledLabel')" name="enabled">
          <t-switch v-model="groupForm.enabled" :label="[t('synonymLibrary.enabled'), t('synonymLibrary.disabled')]" />
        </t-form-item>
      </t-form>
    </SettingDrawer>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, onMounted, nextTick } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { AddIcon } from 'tdesign-icons-vue-next'
import {
  listSynonymGroups,
  createSynonymGroup,
  updateSynonymGroup,
  deleteSynonymGroup as deleteSynonymGroupAPI,
  matchSynonymGroups,
  type SynonymGroupEntity,
  type MatchPreviewResponse,
} from '@/api/synonymLibrary'
import SettingDrawer from '@/components/settings/SettingDrawer.vue'
import { useConfirmDelete } from '@/components/settings/useConfirmDelete'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const authStore = useAuthStore()
const route = useRoute()
const confirmDelete = useConfirmDelete()

// ===== State =====
const groups = ref<SynonymGroupEntity[]>([])
const loading = ref(false)
const showDialog = ref(false)
const editingGroup = ref<SynonymGroupEntity | null>(null)
const saving = ref(false)
const formRef = ref<any>()

const tryQuery = ref('')
const matching = ref(false)
const tryResult = ref<MatchPreviewResponse | null>(null)

const groupForm = ref<{ terms: string[]; description: string; enabled: boolean }>({
  terms: [],
  description: '',
  enabled: true,
})

// ===== 词条标签片编辑（标签片 + × 删除 + 虚线加号新增）=====
const addingTerm = ref(false)
const newTerm = ref('')
const termInputRef = ref<any>()

const startAddTerm = () => {
  addingTerm.value = true
  newTerm.value = ''
  nextTick(() => termInputRef.value?.focus())
}

const confirmAddTerm = () => {
  const term = newTerm.value.trim()
  if (term && !groupForm.value.terms.some(existing => existing.toLowerCase() === term.toLowerCase())) {
    groupForm.value.terms.push(term)
  }
  newTerm.value = ''
  addingTerm.value = false
}

const cancelAddTerm = () => {
  newTerm.value = ''
  addingTerm.value = false
}

const removeTerm = (index: number) => {
  groupForm.value.terms.splice(index, 1)
}

// 词条至少两个：交给后端校验兜底，前端先给出即时提示
const formRules = {
  terms: [
    {
      validator: (value: string[]) => (Array.isArray(value) && value.filter(v => v.trim()).length >= 2),
      message: t('synonymLibrary.termsMinTwo'),
    },
  ],
}

const groupActions = computed(() => [
  { content: t('common.edit'), value: 'edit' },
  { content: t('common.delete'), value: 'delete', theme: 'danger' },
])

const synonymIconSrc = computed(() => {
  const active = route.name === 'synonymLibrary'
  return new URL(`/src/assets/img/${active ? 'synonym-green.svg' : 'synonym.svg'}`, import.meta.url).href
})

// ===== Data loading =====
const loadGroups = async () => {
  loading.value = true
  try {
    const res: any = await listSynonymGroups()
    groups.value = (res.data ?? res) || []
  } catch (error: any) {
    console.error('Failed to load synonym groups:', error)
    MessagePlugin.error(error?.message || t('synonymLibrary.toasts.loadFailed'))
  } finally {
    loading.value = false
  }
}

// ===== Match preview =====
const runMatchPreview = async () => {
  const query = tryQuery.value.trim()
  if (!query) return
  matching.value = true
  try {
    tryResult.value = await matchSynonymGroups(query)
  } catch (error: any) {
    MessagePlugin.error(error?.message || t('synonymLibrary.toasts.matchFailed'))
    tryResult.value = null
  } finally {
    matching.value = false
  }
}

// ===== CRUD interactions =====
const openAddDialog = () => {
  editingGroup.value = null
  groupForm.value = { terms: [], description: '', enabled: true }
  tryResult.value = null
  showDialog.value = true
}

const editGroup = (group: SynonymGroupEntity) => {
  editingGroup.value = group
  groupForm.value = {
    terms: [...(group.terms || [])],
    description: group.description || '',
    enabled: group.enabled !== false,
  }
  showDialog.value = true
}

const saveGroup = async () => {
  const validateResult = await formRef.value?.validate()
  if (validateResult !== true && validateResult !== undefined) {
    const firstError = typeof validateResult === 'object' ? Object.values(validateResult)[0] : ''
    MessagePlugin.warning(typeof firstError === 'string' ? firstError : t('synonymLibrary.formInvalid'))
    return
  }

  saving.value = true
  try {
    const data = {
      terms: groupForm.value.terms.map(term => term.trim()).filter(Boolean),
      description: groupForm.value.description.trim(),
      enabled: groupForm.value.enabled,
    }
    if (editingGroup.value) {
      await updateSynonymGroup(editingGroup.value.id!, data)
      MessagePlugin.success(t('synonymLibrary.toasts.groupUpdated'))
    } else {
      await createSynonymGroup(data)
      MessagePlugin.success(t('synonymLibrary.toasts.groupCreated'))
    }
    showDialog.value = false
    await loadGroups()
  } catch (error: any) {
    MessagePlugin.error(error?.message || t('synonymLibrary.toasts.saveFailed'))
  } finally {
    saving.value = false
  }
}

const toggleGroup = async (group: SynonymGroupEntity, value: boolean) => {
  try {
    await updateSynonymGroup(group.id!, { terms: group.terms, description: group.description, enabled: value })
    group.enabled = value
    MessagePlugin.success(value ? t('synonymLibrary.toasts.groupEnabled') : t('synonymLibrary.toasts.groupDisabled'))
  } catch (error: any) {
    MessagePlugin.error(error?.message || t('synonymLibrary.toasts.saveFailed'))
  }
}

const deleteGroup = (group: SynonymGroupEntity) => {
  confirmDelete({
    body: t('synonymLibrary.deleteConfirm', { terms: group.terms.join(' / ') }),
    onConfirm: async () => {
      try {
        await deleteSynonymGroupAPI(group.id!)
        MessagePlugin.success(t('synonymLibrary.toasts.groupDeleted'))
        await loadGroups()
      } catch (error: any) {
        MessagePlugin.error(error?.message || t('synonymLibrary.toasts.deleteFailed'))
      }
    },
  })
}

const handleGroupAction = (action: string, group: SynonymGroupEntity) => {
  if (action === 'edit') editGroup(group)
  else if (action === 'delete') deleteGroup(group)
}

onMounted(loadGroups)
</script>

<style lang="less" scoped>
@import (reference) '@/components/css/resource-card.less';

.synonym-library {
  .resource-list-content();
}

.section-header {
  display: flex;
  flex-direction: column;
  gap: 4px;

  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }

  .title-icon {
    width: 20px;
    height: 20px;
  }
}

.section-description {
  margin: 0;
  color: var(--td-text-color-secondary);
  font-size: 13px;
}

.try-box {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-top: 16px;
  padding: 12px;
  border: 1px solid var(--td-component-border);
  border-radius: 10px;
  background: var(--td-bg-color-container);

  .try-input {
    flex: 1;
    min-width: 240px;
  }
}

.try-result {
  flex-basis: 100%;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-top: 10px;
  border-top: 1px dashed var(--td-component-border);

  .try-result__row {
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: 6px;
  }

  .try-result__label {
    flex-shrink: 0;
    color: var(--td-text-color-secondary);
    font-size: 12px;
  }

  .try-result__query {
    font-size: 13px;
    word-break: break-all;
  }

  .try-result__empty {
    color: var(--td-text-color-placeholder);
    font-size: 12px;
  }
}

.list-section-title {
  margin: 20px 0 12px;
  font-size: 15px;
}

.group-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(300px, 1fr));
  gap: 12px;
}

.group-card {
  position: relative;
  padding: 14px;
  border: 1px solid var(--td-component-border);
  border-radius: 10px;
  background: var(--td-bg-color-container);
  transition: box-shadow 0.2s ease;

  &:hover {
    box-shadow: var(--td-shadow-1);
  }

  &--disabled {
    opacity: 0.55;
  }

  &--add {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 8px;
    min-height: 88px;
    cursor: pointer;
    color: var(--td-text-color-secondary);
    background: transparent;
    border-style: dashed;

    &__icon {
      color: var(--td-brand-color);
    }

    &__label {
      font-size: 13px;
    }

    &:hover {
      color: var(--td-brand-color);
      border-color: var(--td-brand-color);
    }
  }

  &__header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 8px;
  }

  &__terms {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  &__actions {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  &__description {
    margin-top: 8px;
    font-size: 13px;
    color: var(--td-text-color-secondary);
    overflow: hidden;
    text-overflow: ellipsis;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
  }

  &__hint {
    margin-top: 10px;
    font-size: 12px;
    color: var(--td-text-color-placeholder);
  }
}

.form-tip {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--td-text-color-placeholder);
}

.term-chips {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  width: 100%;

  .term-chips__add {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 28px;
    height: 28px;
    border: 1px dashed var(--td-component-border);
    border-radius: 3px;
    background: transparent;
    color: var(--td-text-color-secondary);
    cursor: pointer;
    transition: color 0.15s ease, border-color 0.15s ease;

    &:hover {
      color: var(--td-brand-color);
      border-color: var(--td-brand-color);
    }
  }

  .term-chips__input {
    width: 180px;
  }
}

.empty-state {
  padding: 40px 0;
}

.group-card-skeleton {
  padding: 14px;
  border: 1px solid var(--td-component-border);
  border-radius: 10px;
}
</style>
