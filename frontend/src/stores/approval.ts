import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { getApprovalPendingCount } from '@/api/approval'

// Badge store for the approval-center menu entry. The count mirrors the
// organization join-request badge: fetched on mount and on a light interval,
// decremented locally after each decision so the pill reacts immediately.
export const useApprovalStore = defineStore('approval', () => {
  const pendingCount = ref(0)
  const loaded = ref(false)
  let polling: ReturnType<typeof setInterval> | null = null
  let requestSeq = 0

  const hasPending = computed(() => pendingCount.value > 0)

  async function refresh() {
    const seq = ++requestSeq
    try {
      const res = await getApprovalPendingCount()
      // Drop stale responses: a slow reply after a local decrement must not
      // resurrect an outdated number.
      if (seq !== requestSeq) return
      pendingCount.value = res?.data?.count ?? 0
      loaded.value = true
    } catch {
      // Backend without the approvals module or transient errors: keep the
      // last known count, never break the menu.
    }
  }

  // Local patch after acting on a request (approve/reject/cancel/retry).
  function decrement(n = 1) {
    pendingCount.value = Math.max(0, pendingCount.value - n)
    void refresh()
  }

  function startPolling(intervalMs = 60_000) {
    if (polling) return
    void refresh()
    polling = setInterval(() => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return
      void refresh()
    }, intervalMs)
  }

  function stopPolling() {
    if (polling) {
      clearInterval(polling)
      polling = null
    }
  }

  return {
    pendingCount,
    loaded,
    hasPending,
    refresh,
    decrement,
    startPolling,
    stopPolling
  }
})
