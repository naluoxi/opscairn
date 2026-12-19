import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createSSRApp, h } from 'vue'
import { renderToString } from '@vue/server-renderer'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'

const server = await createSSRTestServer()
const previousWindow = globalThis.window
globalThis.window = new EventTarget()
try {
  const { applyAccountLocale } = await server.ssrLoadModule('/src/i18n/index.ts')
  applyAccountLocale('zh-CN')
  const { diagnosticPrompt, diagnosticEvent } = await server.ssrLoadModule('/src/ai/diagnosticPrompt.ts')
  const prompt = diagnosticPrompt('435', 'Asia/Shanghai')
  assert.equal(diagnosticEvent(prompt), '435')
  assert.equal(diagnosticEvent(prompt + ' 请进一步分析。'), undefined)
  assert.equal(diagnosticEvent('请对告警事件 435 进行只读排障。'), undefined)

  const { alertKinds, alertKindLabel, alertEventValue, alertRuleError, alertIncidentState, alertPhase, alertReason, alertRecovery, alertValue, deliveryCode, deliveryState } = await server.ssrLoadModule('/src/alertPresentation.ts')
  const rule = { kind: 'cpu', version: '1', enabled: true, threshold: 90, recovery_threshold: 80, hold_seconds: 60 }
  assert.equal(alertRuleError(rule), '')
  assert.notEqual(alertRuleError({ ...rule, threshold: 0 }), '')
  assert.notEqual(alertRuleError({ ...rule, threshold: 100.1 }), '')
  assert.notEqual(alertRuleError({ ...rule, recovery_threshold: 90 }), '')
  assert.notEqual(alertRuleError({ ...rule, recovery_threshold: -1 }), '')
  assert.notEqual(alertRuleError({ ...rule, hold_seconds: 0.5 }), '')
  assert.equal(alertRuleError({ ...rule, hold_seconds: 0.5 }, 'threshold'), '')
  assert.notEqual(alertRuleError({ ...rule, hold_seconds: 0.5 }, 'hold_seconds'), '')
  assert.notEqual(alertRuleError({ ...rule, hold_seconds: 3601 }), '')
  assert.notEqual(alertRuleError({ ...rule, threshold: Number.NaN }), '')
  assert.equal(alertRuleError({ ...rule, kind: 'agent_data_timeout', threshold: 10, recovery_threshold: 1, hold_seconds: 0 }), '')
  assert.notEqual(alertRuleError({ ...rule, kind: 'agent_data_timeout', threshold: 9, recovery_threshold: 1 }), '')
  assert.notEqual(alertRuleError({ ...rule, kind: 'agent_data_timeout', threshold: 60, recovery_threshold: 0 }), '')
  assert.equal(alertRuleError({ ...rule, kind: 'smart_life', threshold: 20, recovery_threshold: 25 }), '')
  assert.notEqual(alertRuleError({ ...rule, kind: 'smart_life', threshold: 20, recovery_threshold: 15 }), '')
  assert.equal(alertRuleError({ ...rule, kind: 'smart_media_errors', threshold: 1, recovery_threshold: 0 }), '')
  assert.notEqual(alertRuleError({ ...rule, kind: 'smart_media_errors', threshold: 1.5, recovery_threshold: 0 }), '')
  assert.equal(alertEventValue({ kind: 'smart_media_errors', exact_value: '18446744073709551616' }), '18446744073709551616 次')
  assert.equal(alertValue('cpu', null), '—')
  assert.equal(alertValue('agent_data_timeout', 60), '60 秒')
  assert.equal(alertKindLabel('future_kind'), '—')
  assert.equal(alertValue('future_kind', 80), '80')
  assert.equal(alertIncidentState('future_state'), '—')
  assert.equal(alertPhase({ phase: 'future_phase' }), '—')
  assert.equal(alertReason('future_reason'), '—')
  assert.equal(deliveryState('future_status'), '—')
  assert.equal(deliveryState('failed'), '发送失败')
  assert.equal(deliveryCode('future_reason', '—'), '—')
  assert.equal(deliveryCode('timeout', '—'), '请求超时')
  assert.equal(alertIncidentState('closed'), '已关闭')
  assert.equal(alertPhase({ phase: 'closed' }), '关闭')
  assert.equal(alertReason('policy_changed'), '规则已更改')
  assert.equal(alertReason('threshold_exceeded', 'smart_life'), '达到触发条件')
  assert.equal(alertRecovery({ kind: 'smart_media_errors', recovery_threshold: 0 }), '连续两次无增长')
  assert.notEqual(alertIncidentState('closed'), alertIncidentState('recovered'))
  assert.equal(deliveryCode('unexpected internal secret diagnostic'), '发送失败')

  const { alertsApi } = await server.ssrLoadModule('/src/apis/alerts.ts')
  const { default: Webhook } = await server.ssrLoadModule('/src/components/AlertWebhookSettings.vue')
  const originalRender = Webhook.ssrRender
  Webhook.ssrRender = () => {}
  try {
    let state
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: Webhook }] })
    const app = createSSRApp({ render: () => h(RouterView) })
    app.use(router)
    app.mixin({ created() { if (this.$options.__name === 'AlertWebhookSettings') state = this.$.setupState } })
    await router.push('/')
    await router.isReady()
    await renderToString(app)

    alertsApi.webhook = async () => ({ enabled: true, url: 'https://receiver.example/old', has_secret: true, version: '1' })
    await state.load()
    state.formRef = { validate: async () => true }
    state.form.url = 'https://receiver.example/draft'
    state.form.secret = 'unit-only-replacement'
    let saves = 0
    alertsApi.saveWebhook = async (input) => {
      saves++
      assert.equal(input.version, '1')
      assert.equal(input.secret, 'unit-only-replacement')
      throw { response: { status: 409 } }
    }
    await state.save()
    assert.equal(state.conflict, true)
    assert.equal(state.form.secret, '', 'A completed save attempt clears secret input even on conflict')
    assert.equal(state.form.url, 'https://receiver.example/draft')
    await state.save()
    assert.equal(saves, 1, 'A conflicting mutation cannot be blindly resubmitted')

    alertsApi.webhook = async () => ({ enabled: true, url: 'https://receiver.example/changed', has_secret: true, version: '2' })
    await state.load(true)
    assert.equal(state.form.url, 'https://receiver.example/draft', 'Reload retains the administrator draft')
    assert.equal(state.config.version, '2')
    alertsApi.saveWebhook = async (input) => {
      assert.equal(input.version, '2')
      assert.ok(!Object.hasOwn(input, 'secret'), 'A blank input preserves the saved token by omission')
      return { enabled: input.enabled, url: input.url, has_secret: true, version: '3' }
    }
    await state.save()
    assert.equal(state.dirty, false)
    assert.equal(state.form.secret, '')

    let tests = 0
    alertsApi.testWebhook = async (version) => {
      tests++
      assert.equal(version, '3', 'Testing uses only the saved configuration version')
      return { status: 'delivered', code: 'delivered', http_status: 204 }
    }
    await state.test()
    assert.equal(tests, 1)
    alertsApi.testWebhook = async () => { tests++; throw { code: 'ERR_NETWORK' } }
    await state.test()
    assert.match(state.error, /操作审计/)
    assert.doesNotMatch(state.error, /通知记录/)
    state.form.url = 'https://receiver.example/unsaved'
    await state.test()
    assert.equal(tests, 2, 'Unsaved configuration cannot cause a test send')
    state.form.secret = 'unit-only-not-sent'
    state.invalidate({ response: { status: 403 } })
    assert.equal(state.config, undefined)
    assert.equal(state.form.url, '')
    assert.equal(state.form.secret, '', 'Explicit loss of access clears sensitive local state')
  } finally {
    Webhook.ssrRender = originalRender
  }
  const { default: HostRules } = await server.ssrLoadModule('/src/components/AlertRulesSettings.vue')
  const rulesRender = HostRules.ssrRender
  HostRules.ssrRender = () => {}
  try {
    let state
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: HostRules, props: { hostId: '901' } }] })
    const app = createSSRApp({ render: () => h(RouterView) })
    app.use(router)
    app.mixin({ created() { if (this.$options.__name === 'AlertRulesSettings') state = this.$.setupState } })
    await router.push('/')
    await router.isReady()
    await renderToString(app)
    const kinds = alertKinds.map(item => item.value)
    let revision = '2'
    alertsApi.host = async () => ({ rules: kinds.map((kind) => ({ ...rule, kind, override_version: revision, inherited: false })) })
    await state.load()
    state.forms.set('cpu', { validate: async () => true })
    const editor = state.editors.find((item) => item.draft.kind === 'cpu')
    editor.draft.threshold = 95
    let saves = 0
    alertsApi.saveHostRule = async () => { saves++; throw new Error('connection lost') }
    await state.save(editor)
    assert.equal(editor.error, '未知')
    assert.equal(editor.conflict, true, 'An unknown mutation result requires explicit reload before another save')
    await state.save(editor)
    assert.equal(saves, 1, 'Unknown saves cannot be sent a second time')
    revision = '3'
    await state.reload(editor)
    assert.equal(editor.draft.threshold, 95, 'Reload retains the unsaved draft')
    assert.equal(editor.draft.override_version, '3', 'Reload advances only the persisted CAS revision')
    alertsApi.saveHostRule = async () => { saves++; throw { response: { status: 403 } } }
    await state.save(editor)
    assert.equal(state.editors.length, 0, 'A current permission denial removes the editable values')
  } finally {
    HostRules.ssrRender = rulesRender
  }
  console.log('Alert UI checks passed: threshold boundaries, closure semantics, version conflicts, token clearing, saved-only testing and host unknown-result/revocation guards.')
} finally {
  globalThis.window = previousWindow
  await server.close()
}
