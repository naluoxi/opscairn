import { tr } from '@/i18n'

import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { formError, isAgentUpdating } from '@/utils/forms'
import { useAlertDialog, confirmDialog } from '@/utils/dialogs'
import { databaseApi, type DatabaseTransaction } from '@/apis/databases'

export function useDatabaseTransaction(connectionId: string, ownerId?: string, manualOnly = false, excludesReturning = false) {
  const alertDialog = useAlertDialog()
  const key = `opscairn:database-transaction:${ownerId}:${connectionId}`
  const modeKey = `${key}:manual`
  const sqlAutoKey = `${key}:sql-auto`
  const manual = ref(manualOnly || sessionStorage.getItem(modeKey) === 'true')
  const transaction = ref<DatabaseTransaction>()
  const changing = ref(false)
  const connected = ref(false)
  const superseded = ref(false)
  let socket: WebSocket | undefined
  let retry: ReturnType<typeof setTimeout> | undefined
  let disposed = false
  const live = computed(() =>
    ['active', 'failed', 'committing', 'rolling_back'].includes(transaction.value?.state ?? ''),
  )
  const label = computed(() => {
    if (!manual.value) return ''
    if (superseded.value && live.value) return tr('database.databaseTransaction.shiWuYiZaiQiTaYeMianConnection')
    if (live.value && !connected.value) return tr('database.databaseTransaction.shiWuReconnectZhong')
    const sequence = transaction.value?.sql_sequence
    if (sequence !== undefined && transaction.value?.state === 'active') {
      return transaction.value.native_state === undefined ? tr('database.databaseTransaction.shiWuWeiSubmit', { sequence }) : sequence
    }
    const labels: Record<string, string> = {
      active: transaction.value?.native_state === 'idle' ? tr('database.databaseTransaction.shouDongMoShiWuHuoDongShiWu') : tr('database.databaseTransaction.shiWuWeiSubmit2'),
      failed: tr('database.databaseTransaction.shiWuYiZhongZhi'),
      committing: tr('database.databaseTransaction.ongoingSubmit'),
      rolling_back: tr('database.databaseTransaction.ongoingHuiGun'),
      committed: transaction.value?.outcome === 'commit_acknowledged' ? tr('database.databaseTransaction.yiXiangYingSubmit') : tr('database.databaseTransaction.yiSubmit'),
      rolled_back: transaction.value?.outcome === 'rollback_acknowledged' ? tr('database.databaseTransaction.yiXiangYingHuiGun') : tr('database.databaseTransaction.yiHuiGun'),
      expired: transaction.value?.outcome === 'rolled_back' ? tr('database.databaseTransaction.shiWuYiShiXiaoYiHuiGun')
        : transaction.value?.outcome === 'rollback_acknowledged' ? tr('database.databaseTransaction.shiWuYiShiXiaoYiYingHuiGun') : tr('database.databaseTransaction.shiWuYiShiXiao'),
      unknown: tr('common.status.unknown'),
    }
    return labels[transaction.value?.state ?? ''] ?? ''
  })

  function stopSocket() {
    if (retry) clearTimeout(retry)
    const previous = socket
    socket = undefined
    connected.value = false
    previous?.close()
  }

  async function refresh() {
    if (!transaction.value) return
    try {
      transaction.value = await databaseApi.transactionStatus(transaction.value.id)
      if (!live.value) {
        sessionStorage.removeItem(key)
        stopSocket()
      }
    } catch {
      transaction.value = { ...transaction.value, state: 'unknown', affected_known: false }
      stopSocket()
    }
  }

  async function attach(): Promise<boolean> {
    if (!transaction.value || disposed || !live.value) return false
    return new Promise((resolve) => {
      const channel = databaseApi.transactionSocket(transaction.value!.id)
      socket = channel
      const opening = setTimeout(() => resolve(false), 10000)
      channel.onopen = () => {
        clearTimeout(opening)
        if (disposed || socket !== channel) return resolve(false)
        connected.value = true
        superseded.value = false
        resolve(true)
        void refresh()
      }
      channel.onclose = async (event) => {
        clearTimeout(opening)
        resolve(false)
        if (disposed || socket !== channel) return
        connected.value = false
        await refresh()
        if (!disposed && socket === channel && live.value) {
          if (event.code === 1008) superseded.value = true
          else retry = setTimeout(() => { void attach() }, 1000)
        }
      }
    })
  }

  async function reconnect() {
    stopSocket()
    await refresh()
    if (live.value) await attach()
  }

  async function begin() {
    if (changing.value) return
    changing.value = true
    try {
      stopSocket()
      transaction.value = await databaseApi.beginTransaction(connectionId)
      sessionStorage.setItem(key, transaction.value.id)
      await attach()
    } finally {
      changing.value = false
    }
  }

  function setManual(value: boolean) {
    if (manualOnly && !value) return
    sessionStorage.removeItem(sqlAutoKey)
    if (changing.value || value === manual.value) return
    if (!value && live.value) return
    manual.value = value
    sessionStorage.setItem(modeKey, String(value))
    if (!value) {
      stopSocket()
      sessionStorage.removeItem(key)
      transaction.value = undefined
    }
  }

  async function beginSQL() {
    if (live.value) return ['active', 'failed'].includes(transaction.value?.state ?? '') && connected.value
    if (!manual.value) sessionStorage.setItem(sqlAutoKey, 'true')
    manual.value = true
    sessionStorage.setItem(modeKey, 'true')
    await begin()
    return connected.value
  }

  async function confirmEmptyEnd(commit: boolean) {
    try {
      await confirmDialog(
        commit ? tr('database.databaseTransaction.currentMeiYouWeiSubmitShiSubmitZhiLing') : tr('database.databaseTransaction.currentMeiYouWeiSubmitShiGunZhiLing'),
        commit ? tr('database.databaseTransaction.submitShiWu') : tr('database.databaseTransaction.huiGunShiWu'),
        { confirmButtonText: commit ? tr('database.databaseTransaction.submit') : tr('database.databaseTransaction.huiGun'), cancelButtonText: tr('database.databaseTransaction.cancel'), type: 'warning', tone: commit ? 'primary' : 'danger' },
      )
      return true
    } catch {
      return false
    }
  }

  async function executionTransaction() {
    if (!manual.value) return undefined
    if (!transaction.value || ['committed', 'rolled_back'].includes(transaction.value.state)) {
      try {
        await begin()
      } catch (cause) {
        void alertDialog(formError(cause), tr('database.databaseTransaction.shiWuConnectionFailed'))
        return null
      }
    }
    if (!connected.value || !['active', 'failed'].includes(transaction.value?.state ?? '')) {
      void alertDialog(String(label.value || tr('database.databaseTransaction.shiWuConnectionNotYetJiuXu')), tr('database.databaseTransaction.cannotExecuteSql'))
      return null
    }
    return transaction.value?.id ?? null
  }

  function commitPrompt(snapshot: DatabaseTransaction) {
    if (!snapshot.affected_known) return tr('database.databaseTransaction.confirmCommitWithoutCount')
    const countLabel = excludesReturning ? tr('database.databaseTransaction.yiTongJiYingXiangXingBuHanReturning') : tr('database.databaseTransaction.leiJiDmlYingXiangXingShu')
    return tr('database.databaseTransaction.confirmSubmitCurrentShiWu', { countLabel, impact: snapshot.updated_rows })
  }

  async function end(commit: boolean, failedCommit = false) {
    if (changing.value || !transaction.value || !connected.value) return false
    changing.value = true
    try {
      await refresh()
      const snapshot = transaction.value
      if (!live.value || (commit && snapshot.state !== 'active')) return false
      try {
        await confirmDialog(
          commit ? commitPrompt(snapshot) : failedCommit
            ? tr('database.databaseTransaction.ciShiWuYiZhongZhiYiHuiGun')
            : snapshot.native_state ? tr('database.databaseTransaction.confirmExecuteHuiGun')
              : tr('database.databaseTransaction.confirmHuiGunCurrentShiWuSubmitGengGai'),
          failedCommit ? tr('database.databaseTransaction.huiGunYiZhongZhiDeShiWu') : commit ? tr('database.databaseTransaction.submitShiWu') : tr('database.databaseTransaction.huiGunShiWu'),
          { confirmButtonText: commit ? tr('database.databaseTransaction.submit') : tr('database.databaseTransaction.huiGun'), cancelButtonText: tr('database.databaseTransaction.cancel'), type: 'warning', tone: commit ? 'primary' : 'danger' },
        )
      } catch {
        return false
      }
      if (!connected.value || superseded.value || disposed) return false
      try {
        transaction.value = await databaseApi.endTransaction(snapshot.id, commit, snapshot.revision)
        if (!live.value) {
          sessionStorage.removeItem(key)
          stopSocket()
          if (!manualOnly && sessionStorage.getItem(sqlAutoKey) === 'true') {
            manual.value = false
            sessionStorage.setItem(modeKey, 'false')
            sessionStorage.removeItem(sqlAutoKey)
          }
        }
        return transaction.value.state === (commit ? 'committed' : 'rolled_back')
      } catch (cause) {
        await refresh()
        if (!['committed', 'rolled_back'].includes(transaction.value.state)) {
          const title = isAgentUpdating(cause) && transaction.value.state === 'active'
            ? tr('database.databaseSession.notYetPaiFa')
            : tr('database.databaseTransaction.qingHeShiShiWuStatus')
          void alertDialog(formError(cause, tr('database.databaseTransaction.shiWuJieShuRequestWeiShiCurrentStatus')), title)
        }
        return false
      }
    } finally {
      changing.value = false
    }
  }

  onMounted(async () => {
    const previous = sessionStorage.getItem(key)
    if (!previous) return
    try {
      transaction.value = await databaseApi.transactionStatus(previous)
      manual.value = true
      if (live.value) await attach()
      else {
        sessionStorage.removeItem(key)
        if (!manualOnly && ['committed', 'rolled_back'].includes(transaction.value.state) && sessionStorage.getItem(sqlAutoKey) === 'true') {
          manual.value = false
          sessionStorage.setItem(modeKey, 'false')
          sessionStorage.removeItem(sqlAutoKey)
        }
      }
    } catch {
      // A missing process-local transaction is not proof of commit or rollback.
      transaction.value = {
        id: previous,
        connection_id: connectionId,
        revision: '0',
        state: 'unknown',
        updated_rows: '0',
        affected_known: false,
        lease_until: '',
      }
    }
  })
  onBeforeUnmount(() => {
    disposed = true
    stopSocket()
  })
  return {
    manual, transaction, changing, connected, superseded, live, label,
    reconnect, setManual, executionTransaction, refresh, end, beginSQL, confirmEmptyEnd,
  }
}
