import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'

const server = await createSSRTestServer()

try {
  const {
    capabilitiesFor,
    capabilityIssue,
    budgetSetting,
    emptyCapabilities,
    numericSetting,
    settingIssue,
    settingLabel,
    switchSetting,
  } = await server.ssrLoadModule('/src/ai/reasoning.ts')

  const base = {
    id: 'model-a',
    protocol: 'responses',
    effort_format: 'named',
    max_output_tokens: 16384,
    reasoning_capabilities: emptyCapabilities(),
  }
  const setting = (reasoning = '', thinking_budget = 0) => ({ reasoning, thinking_budget })
  // Element Plus emits null when a numeric input is cleared in the browser.
  for (const cleared of [null, undefined]) {
    assert.deepEqual(numericSetting(cleared), setting())
    assert.deepEqual(budgetSetting(cleared), setting())
  }
  assert.deepEqual(numericSetting(37), setting('37'))
  assert.deepEqual(budgetSetting(8192), setting('', 8192))
  const declared = (capabilities, overrides = {}) => ({
    ...base,
    ...overrides,
    reasoning_capabilities: { ...emptyCapabilities(), ...capabilities },
  })

  assert.equal(settingIssue(base, setting()), '')
  assert.equal(settingIssue({ ...base, reasoning_capabilities: {} }, setting()), '')
  assert.notEqual(settingIssue({ ...base, reasoning_capabilities: { named_efforts: null } }, setting('high')), '')
  assert.notEqual(settingIssue(base, setting('none')), '')
  assert.notEqual(settingIssue(base, setting('high')), '')
  assert.notEqual(settingLabel(setting()), settingLabel(setting('none')))
  assert.notEqual(settingLabel(setting('max')), settingLabel(setting('ultra')))
  assert.equal(settingLabel(setting('42')), '数值强度 42')
  assert.match(settingLabel(setting('', 8192)), /^预算 .* tokens$/)

  const named = declared({ named_efforts: ['low', 'high', 'max'], supports_none: true })
  assert.equal(settingIssue(named, setting('high')), '')
  assert.equal(settingIssue(named, setting('none')), '')
  assert.notEqual(settingIssue(named, setting('ultra')), '')
  assert.notEqual(settingIssue(named, setting('42')), '')
  assert.notEqual(settingIssue(named, setting('', 8192)), '')

  const numeric = declared({ numeric_range: { min: 20, max: 80 } }, { effort_format: 'numeric' })
  for (const value of ['20', '42', '80']) assert.equal(settingIssue(numeric, setting(value)), '')
  for (const value of ['19', '81', '42.5', 'NaN', 'high']) {
    assert.notEqual(settingIssue(numeric, setting(value)), '')
  }
  const historicalNumeric = numericSetting(85)
  const narrowed = declared({ numeric_range: { min: 25, max: 75 } }, { effort_format: 'numeric' })
  assert.notEqual(settingIssue(narrowed, historicalNumeric), '')
  assert.equal(settingLabel(historicalNumeric), '数值强度 85')
  assert.notEqual(settingIssue(numeric, numericSetting(37.5)), '')

  const anthropic = declared({
    named_efforts: ['low', 'max'],
    budget_range: { min: 1024, max: 8192 },
  }, { protocol: 'anthropic' })
  assert.equal(settingIssue(anthropic, setting('max')), '')
  assert.notEqual(settingIssue(anthropic, setting('adaptive')), '')
  assert.equal(settingIssue({ ...anthropic, reasoning_capabilities: {
    ...anthropic.reasoning_capabilities, supports_adaptive: true,
  } }, setting('adaptive')), '')
  assert.equal(settingIssue(anthropic, setting('', 8192)), '')
  for (const invalid of [setting('', 1023), setting('', 8193), setting('low', 2048), setting('none', 2048)]) {
    assert.notEqual(settingIssue(anthropic, invalid), '')
  }

  const legacy = { ...base, reasoning_capabilities: null }
  assert.equal(settingIssue(legacy, setting('ultra')), '')
  assert.equal(capabilitiesFor(legacy).supports_none, true)
  assert.equal(legacy.reasoning_capabilities, null)
  assert.equal(capabilitiesFor({ ...base, reasoning_capabilities: undefined }).named_efforts.includes('high'), true)

  const original = setting('high')
  assert.deepEqual(switchSetting(named, { ...named, id: 'model-b' }, original), {
    setting: original, reset: false,
  })
  assert.deepEqual(switchSetting(named, base, original), { setting: setting(), reset: true })
  assert.deepEqual(switchSetting(named, { ...named, protocol: 'chat-completions' }, original), {
    setting: setting(), reset: true,
  })
  assert.deepEqual(switchSetting(numeric, { ...numeric, effort_format: 'named' }, setting('42')), {
    setting: setting(), reset: true,
  })
  assert.equal(switchSetting(named, anthropic, setting()).reset, false)
  assert.deepEqual(original, setting('high'))

  // Reading invalid historical settings must report them without mutating history.
  const historical = setting('ultra')
  assert.notEqual(settingIssue(named, historical), '')
  assert.deepEqual(historical, setting('ultra'))

  assert.equal(capabilityIssue(legacy), '')
  assert.equal(capabilityIssue(named), '')
  assert.equal(capabilityIssue(numeric), '')
  assert.equal(capabilityIssue(anthropic), '')
  assert.notEqual(capabilityIssue({ ...numeric, effort_format: 'named' }), '')
  assert.notEqual(capabilityIssue(declared({ named_efforts: ['high', 'high'] })), '')
  assert.notEqual(capabilityIssue(declared({ supports_adaptive: true })), '')
  assert.notEqual(capabilityIssue({ ...anthropic, max_output_tokens: 8192 }), '')
  assert.notEqual(capabilityIssue(declared({ numeric_range: { min: 10, max: 5 } }, { effort_format: 'numeric' })), '')
  assert.notEqual(capabilityIssue(declared({ named_efforts: ['ultra'] }, { protocol: 'anthropic' })), '')

  console.log('AI reasoning declarations, defaults, ranges, protocol switches and historical values passed')
} finally {
  await server.close()
}
