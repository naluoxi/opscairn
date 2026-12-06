import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createSSRApp } from 'vue'
import { renderToString } from '@vue/server-renderer'

const server = await createSSRTestServer()
const previousWindow = globalThis.window
globalThis.window = new EventTarget()

async function setup(Component, props = {}) {
  const originalRender = Component.ssrRender
  Component.ssrRender = () => {}
  let state
  try {
    const app = createSSRApp(Component, props)
    app.mixin({ created() { if (this.$options === Component || this.$options.__name === Component.__name) state = this.$.setupState } })
    await renderToString(app)
    return state
  } finally {
    Component.ssrRender = originalRender
  }
}

try {
  const { passwordSizeError } = await server.ssrLoadModule('/src/password.ts')
  assert.equal(passwordSizeError('a'.repeat(12)), '')
  assert.equal(passwordSizeError('a'.repeat(72)), '')
  assert.notEqual(passwordSizeError('a'.repeat(11)), '')
  assert.notEqual(passwordSizeError('a'.repeat(73)), '')
  assert.equal(passwordSizeError('汉'.repeat(4)), '')
  assert.equal(passwordSizeError('汉'.repeat(24)), '')
  assert.notEqual(passwordSizeError('汉'.repeat(25)), '')
  assert.equal(passwordSizeError('🙂'.repeat(3)), '')
  assert.notEqual(passwordSizeError('🙂'.repeat(19)), '')

  const { useAuth } = await server.ssrLoadModule('/src/stores/auth.ts')
  const { authApi } = await server.ssrLoadModule('/src/apis/auth.ts')
  const auth = useAuth()
  await auth.adoptUser({ id: '1', username: 'ordinary', role: 'user', enabled: true, locale: 'zh-CN' })
  const { default: Password } = await server.ssrLoadModule('/src/components/PasswordChange.vue')
  const password = await setup(Password, { modelValue: true })
  password.verification = { run: action => action({}) }
  password.formRef = { validate: async () => true }
  Object.assign(password.form, { current: 'unit-current-password', password: 'unit-new-password', confirmation: 'unit-new-password' })
  authApi.changePassword = async () => { throw { response: { status: 400, data: { code: 'current_password_invalid' } } } }
  await password.save()
  assert.equal(auth.user.value.id, '1', 'Wrong current password retains the authenticated session')
  assert.equal(password.form.password, 'unit-new-password', 'A confirmed validation failure retains the form')
  assert.equal(password.unknown, false)
  let submissions = 0
  authApi.changePassword = async () => { submissions++; throw new Error('connection lost') }
  await password.save()
  assert.equal(password.unknown, true)
  assert.equal(password.form.password, '')
  await password.save()
  assert.equal(submissions, 1, 'An unknown change outcome cannot be blindly submitted again')
  password.unknown = false
  Object.assign(password.form, { current: 'unit-current-password', password: 'unit-new-password', confirmation: 'unit-new-password' })
  let logoutCalls = 0
  authApi.logout = async () => { logoutCalls++ }
  authApi.changePassword = async () => ({ ok: true })
  await password.save()
  assert.equal(auth.user.value, null, 'Successful change clears local authentication immediately')
  assert.deepEqual(auth.takeLoginNotice(), { message: '密码已修改，请重新登录', confirmed: true })
  assert.equal(auth.takeLoginNotice(), undefined, 'A re-login reason is consumed by the destination once')
  assert.equal(password.form.current, '')
  assert.equal(password.form.password, '')
  assert.equal(logoutCalls, 0, 'Changing the password does not issue a second logout mutation')

  const { default: request } = await server.ssrLoadModule('/src/utils/request.ts')
  let invalidations = 0
  window.addEventListener('opscairn:unauthorized', () => invalidations++)
  const reject = (url, status) => request({ url, adapter: async (config) => {
    throw { config, response: { status, data: {} } }
  } }).catch(() => {})
  await reject('/api/auth/login', 401)
  await reject('/api/auth/password', 400)
  assert.equal(invalidations, 0)
  await reject('/api/auth/password', 401)
  assert.equal(invalidations, 1, 'Expired password requests invalidate authentication despite the auth prefix')

  auth.user.value = { id: '2', username: 'administrator', role: 'admin', enabled: true }
  const { agentEnrollmentApi } = await server.ssrLoadModule('/src/apis/agentEnrollment.ts')
  const { default: Enrollment } = await server.ssrLoadModule('/src/components/AgentEnrollment.vue')
  const dialogs = await server.ssrLoadModule('/src/utils/dialogs.ts')
  const enrollment = await setup(Enrollment, { hostId: 'host-one', hostName: 'Test Host' })
  const active = { bound: true, pending: false, configured: true, platforms: ['amd64'], version: 'test', agent_id: 'old-agent', retired_agent_id: '' }
  agentEnrollmentApi.status = async () => ({ ...active })
  await enrollment.load()
  assert.equal(enrollment.ready, false, 'A bound Agent remains bound even if it is offline')
  const target = 'v0.1.1-rc.2'
  const offer = { version: target, command_available: true }
  let updateRequest
  agentEnrollmentApi.updateCommand = async (...args) => {
    updateRequest = args
    return { command: 'version-bound command' }
  }
  for (const [version, action] of [['v0.1.1-rc.1', 'upgrade'], [target, 'reinstall'], ['v0.1.1', 'downgrade']]) {
    const available = action === 'upgrade' ? { update: offer } : { force_update: { ...offer, action } }
    agentEnrollmentApi.status = async () => ({ ...active, agent_version: version, ...available })
    await enrollment.load()
    assert.equal(enrollment.updateCommand, undefined, 'A version change clears the old command')
    await enrollment.showUpdateCommand()
    assert.deepEqual(updateRequest, ['host-one', active.agent_id, version, target, action !== 'upgrade'])
    assert.equal(enrollment.updateCommand.command, 'version-bound command')
    assert.equal(enrollment.forceFeedback, action === 'upgrade' ? undefined : 'success')
    await enrollment.load()
    assert.ok(enrollment.updateCommand, 'Refreshing the same offer preserves the command')
  }
  agentEnrollmentApi.updateCommand = async () => { throw new Error('test command unavailable') }
  await enrollment.showUpdateCommand()
  assert.equal(enrollment.updateCommand, undefined, 'A failed retry discards the previous command')
  assert.equal(enrollment.forceFeedback, 'failure')
  await enrollment.load()
  assert.ok(enrollment.error, 'The error remains available for the current offer')
  agentEnrollmentApi.status = async () => ({ ...active })
  await enrollment.load()
  assert.equal(enrollment.updateCommand, undefined)
  assert.equal(enrollment.forceFeedback, undefined)
  let retirementCalls = 0
  agentEnrollmentApi.retire = async (host, agent) => {
    retirementCalls++
    assert.equal(host, 'host-one')
    assert.equal(agent, 'old-agent')
    return { host_id: host, agent_id: agent, retired_at: new Date().toISOString() }
  }
  const staleRetirement = enrollment.retire()
  enrollment.status = { ...active, agent_id: 'new-agent' }
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await staleRetirement
  assert.equal(retirementCalls, 0, 'A changed identity is not silently substituted after confirmation')
  assert.equal(enrollment.needsRefresh, true)

  const retired = { ...active, bound: false, agent_id: '', retired_agent_id: 'old-agent' }
  agentEnrollmentApi.status = async () => ({ ...retired })
  await enrollment.load()
  clearTimeout(enrollment.timer)
  enrollment.installation = { command: 'unit-old-identity-command', expires_at: new Date().toISOString() }
  agentEnrollmentApi.status = async () => ({ ...retired, retired_agent_id: 'another-retired-agent' })
  await enrollment.load()
  assert.equal(enrollment.installation, undefined, 'A changed retired identity discards the previous replacement command')
  clearTimeout(enrollment.timer)
  agentEnrollmentApi.status = async () => ({ ...retired })
  await enrollment.load()
  clearTimeout(enrollment.timer)
  let issueCalls = 0
  agentEnrollmentApi.issue = async (host, replace, oldAgent) => {
    issueCalls++
    assert.equal(host, 'host-one')
    assert.equal(replace, false)
    assert.equal(oldAgent, 'old-agent', 'Replacement explicitly binds the retired identity')
    throw { response: { status: 409 } }
  }
  await enrollment.issue()
  await enrollment.issue()
  assert.equal(issueCalls, 1, 'A conflicting enrollment request waits for explicit status refresh')
  assert.equal(enrollment.needsRefresh, true)
  assert.equal(enrollment.installation, undefined)
  auth.user.value = { id: '0', username: 'dev', role: 'admin', enabled: true }
  await enrollment.load()
  await enrollment.issue()
  await enrollment.retire()
  assert.equal(issueCalls, 1)
  assert.equal(retirementCalls, 0)
  clearTimeout(enrollment.timer)

  auth.user.value = { id: '2', username: 'administrator', role: 'admin', enabled: true }
  const command = 'unit-generated-command --token unit-fixture'
  const preview = await setup(Enrollment, { hostId: 'host-two' })
  agentEnrollmentApi.status = async () => ({ ...active, bound: false, agent_id: '' })
  await preview.load()
  clearTimeout(preview.timer)
  let requests = 0
  agentEnrollmentApi.issue = async () => {
    requests++
    return { command, expires_at: new Date(Date.now() + 60_000).toISOString() }
  }
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  const captured = []
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true, value: { clipboard: { writeText: async (text) => { captured.push(text) } } },
  })
  try {
    await preview.issue()
    assert.equal(preview.installation.command, command)
    await preview.copyCommand()
    assert.deepEqual(captured, [command], 'Copy uses the generated command verbatim')
    assert.equal(requests, 1, 'Copy never issues a token')
    preview.installation.expires_at = new Date(Date.now() - 1).toISOString()
    await preview.copyCommand()
    assert.deepEqual(captured, [command], 'Copy rechecks expiry even if the timer has been throttled')
    assert.equal(preview.installation, undefined)
    assert.equal(preview.installationExpired, true)
  } finally {
    if (descriptor) Object.defineProperty(globalThis, 'navigator', descriptor)
    else delete globalThis.navigator
    preview.clearInstallation()
  }
  dialogs.disposeDialogs()
  console.log('Account and Agent UI checks passed: UTF-8 limits, authentication invalidation, unknown outcomes, exact identity binding and expiry-safe copying.')
} finally {
  globalThis.window = previousWindow
  await server.close()
}
