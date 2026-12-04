import assert from 'node:assert/strict'
import { effectScope } from 'vue'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()
try {
  const dialogs = await server.ssrLoadModule('/src/utils/dialogs.ts')
  const { activeDialog, dialogVisible, confirmDialog, promptDialog, useAlertDialog, finishDialog, dialogClosed, disposeDialogs } = dialogs
  const first = confirmDialog('回滚未提交更改？', '回滚事务').then(() => true, () => false)
  const second = promptDialog('名称', '重命名', { inputValue: '原名称' })
  assert.equal(activeDialog.value.title, '回滚事务')
  assert.equal(dialogVisible.value, true)
  finishDialog(false)
  assert.equal(await first, false)
  assert.equal(dialogVisible.value, false)
  assert.equal(activeDialog.value.title, '回滚事务', 'Next dialog waits for the previous close transition')
  finishDialog(true)
  dialogClosed()
  assert.equal(activeDialog.value.title, '重命名')
  assert.equal(activeDialog.value.options.inputValue, '原名称')
  finishDialog(true, '新名称')
  assert.deepEqual(await second, { value: '新名称' })
  dialogClosed()
  assert.equal(activeDialog.value, undefined)

  const accepted = confirmDialog('提交？', '提交事务').then(() => true, () => false)
  finishDialog(true)
  assert.equal(await accepted, true)
  dialogClosed()

  const owner = effectScope()
  const showAlert = owner.run(useAlertDialog)
  const showing = showAlert('第一条', '文件上传')
  const queued = showAlert('第二条', '文件上传')
  const nextOwner = effectScope()
  const nextPage = nextOwner.run(useAlertDialog)('连接被拒绝', '测试连接')
  owner.stop()
  await Promise.all([showing, queued, showAlert('迟到的回复', '旧页面')])
  assert.equal(activeDialog.value.message, '连接被拒绝')
  finishDialog(false)
  await nextPage
  dialogClosed()
  nextOwner.stop()
  assert.equal(activeDialog.value, undefined)

  const pending = [confirmDialog('一', '一'), confirmDialog('二', '二')]
    .map(result => result.then(() => true, () => false))
  disposeDialogs()
  assert.deepEqual(await Promise.all(pending), [false, false])
  assert.equal(activeDialog.value, undefined)
  assert.equal(dialogVisible.value, false)
  console.log('Dialog checks passed: explicit confirmation, cancellation, ordered requests, prompt value and disposal.')
} finally {
  await server.close()
}
