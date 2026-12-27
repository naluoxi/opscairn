import assert from 'node:assert/strict'
import { createSSRTestServer } from './ssr-test-server.mjs'
import { createSSRApp, effectScope, h, nextTick } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import { renderToString } from '@vue/server-renderer'

const server = await createSSRTestServer()
const previousWindow = globalThis.window
globalThis.window = new EventTarget()

async function setup(Component, props = {}, router, root = Component) {
  const originalRender = Component.ssrRender
  Component.ssrRender = () => {}
  let state
  try {
    const app = createSSRApp(root, props)
    if (router) app.use(router)
    app.mixin({ created() { if (this.$options === Component || this.$options.__name === Component.__name) state = this.$.setupState } })
    await renderToString(app)
    return state
  } finally {
    Component.ssrRender = originalRender
  }
}

try {
  const { loginPublicKey } = await server.ssrLoadModule('/src/utils/sshGateway.ts')
  assert.equal(loginPublicKey(' ssh-ed25519 AAAA public comment\n'), 'ssh-ed25519 AAAA')
  for (const text of ['-----BEGIN PRIVATE KEY-----', 'ssh-dss AAAA', 'ssh-ed25519 AAAA\nssh-rsa AAAA',
    'command="whoami" ssh-ed25519 AAAA', 'ssh-ed25519-cert-v01@openssh.com AAAA']) {
    assert.equal(loginPublicKey(text), '')
  }

  const { serverConfig, serverConfigError, sshConnection, sshForwardCommand, forwardAddress } = await server.ssrLoadModule('/src/utils/sshServer.ts')
  const sshSettings = {
    enabled: true, listen_ip: '127.0.0.1', listen_port: 2222, public_host: 'ops.example.com', public_port: 443,
    public_key_auth: true, keyboard_interactive: false,
    allow_external_listen: false, idle_minutes: 30, max_connections_per_user: 20, version: '9007199254740993',
  }
  assert.deepEqual(serverConfig({ ...sshSettings, state: 'listening', fingerprint: 'fingerprint', host_key: 'public' }), sshSettings)
  assert.equal(serverConfigError(sshSettings), undefined)
  assert.equal(serverConfigError({ ...sshSettings, public_key_auth: false, keyboard_interactive: true }), undefined)
  assert.equal(serverConfigError({ ...sshSettings, enabled: false, public_host: '' }), undefined)
  assert.equal(serverConfigError({ ...sshSettings, listen_ip: '::', public_host: 'ops.example.com.' }), undefined)
  assert.equal(serverConfigError({ ...sshSettings, listen_ip: '0.0.0.0' }), undefined)
  assert.equal(serverConfigError({ ...sshSettings, public_host: '::ffff:0:1:2' }), undefined)
  for (const address of ['::ffff:127.0.0.1', '224.0.0.1', '169.254.1.2', 'fe80::1', 'ff02::1']) {
    assert.ok(serverConfigError({ ...sshSettings, listen_ip: address }))
    assert.ok(serverConfigError({ ...sshSettings, public_host: address }))
  }
  for (const change of [{ listen_ip: 'host' }, { listen_port: 0 }, { public_host: '' }, { public_port: 65536 },
    { public_key_auth: false }, { idle_minutes: 1441 }, { max_connections_per_user: 101 }]) {
    assert.ok(serverConfigError({ ...sshSettings, ...change }))
  }

  const { certificateConfig, certificateConfigError } = await server.ssrLoadModule('/src/utils/sshServer.ts')
  const issuer = { enabled: true, default_minutes: 30, max_minutes: 1440, version: '9007199254740993' }
  assert.deepEqual(certificateConfig({ ...issuer, fingerprint: 'fp', public_key: 'public' }), issuer)
  assert.equal(certificateConfigError(issuer), undefined)
  assert.equal(certificateConfigError({ ...issuer, default_minutes: 1, max_minutes: 1 }), undefined)
  for (const change of [{ default_minutes: 0 }, { max_minutes: 1441 }, { max_minutes: 29 }, { default_minutes: 1.5 }]) {
    assert.ok(certificateConfigError({ ...issuer, ...change }))
  }

  const { protectionConfig, protectionError, validManualBan } = await server.ssrLoadModule('/src/utils/sshServer.ts')
  const policy = {
    mode: 'observe', version: sshSettings.version, proxy_enabled: true,
    trusted_proxies: ['192.0.2.1', '2001:db8::/48'], exemptions: ['10.0.0.0/8', '::1'],
    window_minutes: 10, max_failures: 5, max_pending: 8, ban_minutes: 15, max_ban_minutes: 1440, repeat_days: 7,
  }
  assert.deepEqual(protectionConfig({
    ...policy, trusted_proxies: [' 192.0.2.1 , 2001:db8::/48  '], exemptions: ['10.0.0.0/8\n::1', ''], state: 'active',
  }), policy)
  assert.equal(protectionError(policy), undefined)
  assert.equal(protectionError({ ...policy, proxy_enabled: false, trusted_proxies: [], exemptions: ['0.0.0.0/0', '::/0'] }), undefined)
  for (const networks of [[], ['0.0.0.0/0'], ['::/0'], ['localhost'], ['192.0.2.1/24'], ['192.0.2.0/33'],
    ['2001:db8::1/64'], ['::1/129'], ['::ffff:0:0/96'], ['::/128'], ['ff02::1'], Array(129).fill('10.0.0.1')]) {
    assert.equal(protectionError({ ...policy, trusted_proxies: networks }), 'settings.sshProtection.invalidProxies')
  }
  for (const change of [{ max_failures: 101 }, { ban_minutes: 0 }, { max_ban_minutes: 14 }, { max_pending: 65 },
    { repeat_days: 366 }, { window_minutes: 1441 }, { exemptions: ['10.0.0.0//8'] }]) {
    assert.ok(protectionError({ ...policy, ...change }))
  }
  assert.ok(validManualBan('2001:db8::1', 0, ''))
  assert.ok(validManualBan('169.254.1.1', 525600, 'a'.repeat(160)))
  for (const ip of ['0.0.0.0', '::', '224.0.0.1', '::ffff:224.0.0.1', 'localhost', '192.0.2.1/32']) {
    assert.equal(validManualBan(ip, 15, ''), false)
  }
  assert.equal(validManualBan('192.0.2.1', 525601, ''), false)
  assert.equal(validManualBan('192.0.2.1', 1, 'a'.repeat(161)), false)

  const sshTarget = { sftp_available: true, login: 'ops+001+02', host_number: '001', connection_number: '02', host_name: 'display\nanother line' }
  const snippet = sshConnection(sshSettings, sshTarget)
  assert.equal(snippet.terminal, 'ssh -o ControlPath=none -p 443 ops+001+02@ops.example.com')
  assert.equal(snippet.sftp, 'sftp -o ControlPath=none -P 443 ops+001+02@ops.example.com')
  assert.equal(snippet.config, 'Host opscairn-ops+001+02\n    HostName ops.example.com\n    Port 443\n    User ops+001+02\n    ControlPath none')
  assert.equal(sshConnection({ ...sshSettings, enabled: false }, sshTarget), undefined)
  assert.equal(sshConnection({ ...sshSettings, public_host: '2001:db8::5' }, sshTarget).sftp,
    'sftp -o ControlPath=none -P 443 "ops+001+02@[2001:db8::5]"')
  for (const public_host of ['0.0.0.0', '::', '[::1]', 'ops.example.com:443', 'ops\nHost other', 'host/path', '--help', 'ops; echo unexpected']) {
    assert.equal(sshConnection({ ...sshSettings, public_host }, sshTarget), undefined)
  }
  for (const login of ['ops', 'ops+001', 'ops+001+01', 'ops+001+02\n', 'ops user+001+02']) {
    assert.equal(sshConnection(sshSettings, { ...sshTarget, login }), undefined)
  }

  const forwardTarget = { ...sshTarget, forward_available: true }
  const forward = { kind: 'local', address: 'localhost', port: 5432, localPort: 15432, username: 'remote' }
  const forwarded = change => sshForwardCommand(sshSettings, forwardTarget, { ...forward, ...change })
  assert.equal(sshForwardCommand(sshSettings, { ...sshTarget, forward_available: false }, forward), undefined)
  assert.equal(forwarded({}), 'ssh -o ControlPath=none -p 443 -N -o ExitOnForwardFailure=yes -L 127.0.0.1:15432:127.0.0.1:5432 ops+001+02@ops.example.com')
  assert.equal(forwarded({ kind: 'socks', localPort: 1080 }),
    'ssh -o ControlPath=none -p 443 -N -o ExitOnForwardFailure=yes -D 127.0.0.1:1080 ops+001+02@ops.example.com')
  assert.equal(forwarded({ kind: 'stdio', address: '2001:db8::5' }),
    'ssh -o ControlPath=none -p 443 -W "[2001:db8::5]:5432" ops+001+02@ops.example.com')
  assert.equal(sshForwardCommand({ ...sshSettings, public_host: '::1' }, forwardTarget,
    { ...forward, kind: 'jump', port: 22, address: '192.0.2.5' }),
    'ssh -o ControlPath=none -J "ops+001+02@[::1]:443" -p 22 remote@192.0.2.5')
  assert.equal(forwardAddress('::ffff:192.0.2.5'), '192.0.2.5')
  assert.equal(forwardAddress('::1'), '::1')
  for (const address of ['', 'ops.example.com', '127.0.0.1:80', '127.0.0.1/32', '0.0.0.0', '::', '::ffff:0:0',
    '224.0.0.1', 'ff02::1', '169.254.1.2', 'fe80::2', 'fe90::1', 'fec0::1%zone', '::ffff:169.254.1.1', '255.255.255.255']) {
    assert.equal(forwarded({ address }), undefined, address)
  }
  for (const change of [{ localPort: 0 }, { port: 65536 }, { port: 22.1 }, { kind: 'jump', username: '-oOption' },
    { kind: 'jump', username: 'remote\nhost' }]) {
    assert.equal(forwarded(change), undefined)
  }

  const reverse = { kind: 'reverse', listenAddress: '127.0.0.1', listenPort: 8080, address: 'localhost', port: 3000 }
  const agent = { ...sshTarget, transport: 'agent', reverse_available: true, forward_available: false }
  const ssh = { ...agent, transport: 'ssh' }
  const localSSH = { ...ssh, gateway_ports: 'no' }
  const specified = { ...ssh, gateway_ports: 'clientspecified' }
  const reversed = (route, change = {}, allow_external_listen = false) =>
    sshForwardCommand({ ...sshSettings, allow_external_listen }, route, { ...reverse, ...change })
  assert.equal(reversed(agent),
    'ssh -o ControlPath=none -p 443 -N -o ExitOnForwardFailure=yes -R 127.0.0.1:8080:127.0.0.1:3000 ops+001+02@ops.example.com')
  assert.ok(reversed(localSSH, { listenAddress: '::1' }))
  assert.equal(reversed({ ...agent, reverse_available: false }), undefined)
  assert.equal(reversed(ssh), undefined)
  assert.equal(reversed({ ...ssh, gateway_ports: 'yes' }), undefined)
  for (const listenAddress of ['::', '0.0.0.0', '192.0.2.5', '::ffff:192.0.2.5']) {
    assert.equal(reversed(specified, { listenAddress }), undefined)
    assert.equal(reversed(localSSH, { listenAddress }, true), undefined)
    assert.ok(reversed(specified, { listenAddress }, true))
    assert.ok(reversed(agent, { listenAddress }, true))
  }
  assert.match(reversed(specified, { listenAddress: '::', address: '::1' }, true), /-R "\[::\]:8080:\[::1\]:3000"/)
  for (const change of [{ listenAddress: 'ops.example.com' }, { listenAddress: 'fe80::1' }, { address: '0.0.0.0' },
    { listenPort: 0 }, { listenPort: 65536 }, { port: 0 }]) {
    assert.equal(reversed(specified, change, true), undefined)
  }

  const { default: Targets } = await server.ssrLoadModule('/src/components/SSHTargets.vue')
  const { sshGatewayApi } = await server.ssrLoadModule('/src/apis/sshGateway.ts')
  const targets = await setup(Targets)
  sshGatewayApi.targets = async () => ({ ...sshSettings, items: [sshTarget] })
  await targets.load()
  assert.equal(targets.connection.login, sshTarget.login)
  assert.equal(targets.command, snippet.terminal)
  targets.mode = 'sftp'
  assert.equal(targets.unavailable, undefined)
  assert.equal(targets.forwarding, false)
  assert.equal(targets.command, snippet.sftp)
  sshGatewayApi.targets = async () => ({ ...sshSettings, items: [{ ...sshTarget, sftp_available: false }] })
  await targets.load()
  assert.equal(targets.unavailable, 'settings.sshGateway.upgradeAgent')
  sshGatewayApi.targets = async () => ({ ...sshSettings, items: [{ ...sshTarget, login: 'ops+002+02', host_number: '002' }] })
  await targets.load()
  assert.equal(targets.connection, undefined, 'Do not silently switch hosts when the selected SSH connection disappears')

  const dialogs = await server.ssrLoadModule('/src/utils/dialogs.ts')
  const { default: Bans } = await server.ssrLoadModule('/src/components/SSHBans.vue')
  const { useSettingsLeaveGuard } = await server.ssrLoadModule('/src/settingsDrafts.ts')
  const settingsRouter = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/settings', component: { setup() { useSettingsLeaveGuard(); return () => h(Bans) } } }],
  })
  await settingsRouter.push('/settings')
  const bans = await setup(Bans, {}, settingsRouter, RouterView)
  const observed = { id: '1', ip: '192.0.2.1', kind: 'observed', reason: 'key_rejected' }
  const { tr } = await server.ssrLoadModule('/src/i18n/index.ts')
  assert.equal(bans.details(observed), tr('settings.sshProtection.keysRejected'))
  assert.equal(bans.details({ ...observed, kind: 'manual' }), 'key_rejected')
  let resolvePoll
  sshGatewayApi.bans = () => new Promise(resolve => { resolvePoll = resolve })
  const poll = bans.readPage(false, 1, true)
  sshGatewayApi.bans = async () => ({ items: [], total: 0 })
  await bans.readPage(true, 1)
  resolvePoll({ items: [observed], total: 1 })
  await poll
  assert.equal(bans.history, true, 'Older poll must not replace the history tab')
  assert.equal(bans.total, 0)
  const changes = []
  sshGatewayApi.changeBan = async (payload, ticket) => { changes.push({ payload, ticket }) }
  sshGatewayApi.bans = async () => ({ items: [observed], total: 1 })
  bans.verification = { run: action => action({ ticket: 'proof' }) }
  bans.startBan(observed.ip)
  bans.permanent = true
  await bans.readPage(false, 1, true)
  assert.equal(bans.history, true, 'A manual ban draft pauses polling')
  await bans.add()
  assert.equal(bans.history, false)
  assert.deepEqual(changes[0], { payload: { ip: observed.ip, reason: '', minutes: 0 }, ticket: 'proof' })
  const release = { ip: observed.ip, release_id: observed.id }
  for (const confirmed of [false, true]) {
    const pending = bans.submit(release)
    assert.ok(dialogs.activeDialog.value.title.includes(observed.ip))
    dialogs.finishDialog(confirmed)
    dialogs.dialogClosed()
    await pending
    assert.equal(changes.length, confirmed ? 2 : 1)
  }
  assert.deepEqual(changes[1], { payload: release, ticket: 'proof' })
  sshGatewayApi.changeBan = async () => { throw new Error('No response') }
  bans.startBan(observed.ip)
  await bans.add()
  assert.equal(bans.reload, true, 'After an ambiguous write the list must be reloaded before retrying')
  assert.ok(bans.addError)

  const { default: Certificates } = await server.ssrLoadModule('/src/components/SSHCertificates.vue')
  const certificates = await setup(Certificates)
  const cert = { ...sshTarget, id: '9007199254740993', serial: '18446744073709551615', status: 'active', client_name: 'Client' }
  const revocations = []
  sshGatewayApi.certificates = async () => ({ items: [cert] })
  await certificates.load()
  assert.equal(certificates.paginated, false, 'A legacy response has no next page')

  const pageRequests = []
  const cursor = '2336928623552290817'
  const firstCertificate = { ...cert, id: cursor, status: 'expired' }
  let hasMoreCertificates = true
  let failNextPage = true
  sshGatewayApi.certificates = async (signal, before) => {
    assert.ok(signal instanceof AbortSignal && !signal.aborted)
    pageRequests.push(before)
    if (before === undefined) return { items: [firstCertificate], next_cursor: hasMoreCertificates ? cursor : null }
    if (failNextPage) throw new Error('page unavailable')
    return { items: hasMoreCertificates ? [{ ...cert, status: revocations.length ? 'revoked' : 'active' }] : [], next_cursor: null }
  }
  sshGatewayApi.revokeCertificate = async id => { revocations.push(id) }
  await certificates.load()
  await certificates.changePage('previous')
  await certificates.changePage('next')
  assert.ok(certificates.error)
  assert.equal(certificates.rows[0].id, firstCertificate.id)
  assert.deepEqual(pageRequests, [undefined, cursor])
  failNextPage = false
  const list = { scrollTop: 150 }
  certificates.viewport = list
  const changingPage = certificates.changePage('next')
  assert.equal(list.scrollTop, 150)
  assert.ok(certificates.error)
  void certificates.load()
  await changingPage
  assert.deepEqual(pageRequests, [undefined, cursor, cursor, cursor], 'Refresh queued during pagination must use the new page')
  assert.equal(certificates.error, '')
  assert.equal(list.scrollTop, 0)
  list.scrollTop = 100
  assert.equal(certificates.paginated, true)
  assert.equal(certificates.rows[0].id, cert.id)
  await certificates.changePage('next')
  assert.equal(pageRequests.length, 4, 'The last page has no next request')
  await certificates.revoke({ ...cert, status: 'expired' })
  assert.equal(dialogs.activeDialog.value, undefined)
  const cancelRevoke = certificates.revoke(cert)
  assert.ok(dialogs.activeDialog.value.title.includes(cert.serial))
  dialogs.finishDialog(false)
  dialogs.dialogClosed()
  await cancelRevoke
  assert.deepEqual(revocations, [])
  const revoke = certificates.revoke(cert)
  await certificates.revoke(cert)
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await revoke
  assert.deepEqual(revocations, [cert.id])
  assert.equal(certificates.rows[0].status, 'revoked')
  assert.equal(pageRequests.at(-1), cursor, 'Refresh the same page after revocation')
  assert.equal(list.scrollTop, 100, 'Refreshing the visible page preserves its scroll position')
  await certificates.changePage('previous')
  assert.equal(list.scrollTop, 0)
  assert.equal(certificates.rows[0].id, firstCertificate.id)
  await certificates.changePage('next')
  hasMoreCertificates = false
  await certificates.load()
  assert.deepEqual(pageRequests.slice(-2), [cursor, undefined], 'A missing page falls back to the first page')
  assert.equal(certificates.paginated, false)
  assert.equal(certificates.rows[0].id, firstCertificate.id)

  const { availableScopes, consentAccess, matchesCallback, mcpOrigin } = await server.ssrLoadModule('/src/utils/mcp.ts')
  assert.equal(mcpOrigin(' https://OPS.example.com:443/ '), 'https://ops.example.com')
  assert.equal(mcpOrigin('http://127.0.0.1:5555/'), 'http://127.0.0.1:5555')
  for (const value of ['http://ops.example.com', 'https://user@ops.example.com',
    'https://ops.example.com/path', 'https://ops.example.com?x', 'https://ops.example.com/#fragment']) {
    assert.equal(mcpOrigin(value), '', value)
  }
  const callback = 'http://[::1]:8000/callback'
  assert.equal(matchesCallback(callback, callback + '?code=test&state=nonce'), true)
  for (const value of [callback + '/other', callback + '#fragment', 'http://[::1]:8001/callback',
    'http://localhost:8000/callback', 'http://user@[::1]:8000/callback', 'file:///tmp/callback', 'invalid', undefined]) {
    assert.equal(matchesCallback(callback, value), false, value)
  }
  assert.deepEqual(availableScopes(['shell', 'files.read', 'shell', 'unknown']), ['shell', 'files.read'])
  assert.deepEqual(availableScopes(['shell']), ['shell'])
  assert.deepEqual(availableScopes(['ssh.certificates']), ['ssh.certificates'])
  assert.deepEqual(availableScopes(['files.write']), [])
  assert.deepEqual(availableScopes(['files.read', 'files.write']), ['files.read', 'files.write'])
  const grant = { scopes: ['monitor'], all_resources: false, host_ids: ['1'], database_ids: ['2'] }
  assert.deepEqual(consentAccess(grant), { ...grant, database_ids: [] })
  assert.deepEqual(consentAccess({ ...grant, scopes: ['database.write'] }).host_ids, [])
  assert.deepEqual(consentAccess({ ...grant, scopes: ['memory'] }).host_ids, ['1'])
  assert.deepEqual(consentAccess({ ...grant, all_resources: true }),
    { ...grant, all_resources: true, host_ids: [], database_ids: [] })
  assert.deepEqual(availableScopes(['web', 'memory']), ['memory'])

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
  const { default: Consent } = await server.ssrLoadModule('/src/views/OAuthConsentView.vue')
  const { mcpApi } = await server.ssrLoadModule('/src/apis/mcp.ts')
  const { default: MCPClientLogo } = await server.ssrLoadModule('/src/components/MCPClientLogo.vue')
  const logo = props => renderToString(createSSRApp(MCPClientLogo, props))
  const grantLogo = await logo({ registration: 'cimd', grantId: '9007199254740993' })
  assert.ok(grantLogo.includes('src="/api/oauth/grants/9007199254740993/logo"'))
  assert.ok(grantLogo.includes('referrerpolicy="no-referrer"'))
  const consentLogo = await logo({ registration: 'cimd', requestId: 'pending&another=yes' })
  assert.ok(consentLogo.includes('src="/api/oauth/consent/logo?request_id=pending%26another%3Dyes"'))
  for (const [props, size] of [[{ grantId: '1' }, 28], [{ requestId: 'pending' }, 32]]) {
    const fallback = await logo({ registration: 'dcr', ...props })
    assert.ok(fallback.includes(`<svg width="${size}" height="${size}"`))
    assert.doesNotMatch(fallback, /<img/)
  }
  const requestID = 'opaque-request'
  const decisions = []
  const scopes = ['monitor', 'shell', 'files.read', 'files.write', 'database.read', 'database.write', 'memory', 'alerts', 'ssh.certificates', 'assets.create', 'database.create', 'credentials.manage']
  const consentRequest = {
    user_id: '1', scopes, redirect_uri: callback,
    expires_at: new Date(Date.now() + 60_000).toISOString(),
    max_grant_expiry: new Date(Date.now() + 365 * 86400_000).toISOString(),
  }
  let reads = 0
  mcpApi.consent = async id => {
    assert.equal(id, requestID)
    reads++
    return consentRequest
  }
  mcpApi.decide = async (id, decision) => {
    decisions.push({ id, decision })
    if (decision.allow) throw new Error('lost response')
    return { redirect_uri: 'https://wrong.example.com/callback' }
  }
  const openConsent = async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/oauth/consent', name: 'oauth-consent', component: Consent }],
    })
    await router.push({ name: 'oauth-consent', query: { request_id: requestID } })
    const state = await setup(Consent, {}, router)
    await state.load()
    return state
  }
  window.self = window
  window.top = {}
  assert.equal((await openConsent()).error, 'settings.mcp.invalid')
  assert.equal(reads, 0, 'An embedded consent page must not bind the pending request')
  window.top = window
  consentRequest.user_id = '2'
  assert.equal((await openConsent()).error, 'settings.mcp.invalid')
  consentRequest.user_id = '1'
  const consent = await openConsent()
  assert.deepEqual(consent.form.choices, scopes)
  assert.deepEqual(consent.form.grant.scopes, [])
  assert.equal(consent.canAllow, false)
  consent.form.grant.scopes = ['monitor']
  assert.equal(consent.canAllow, false)
  consent.form.grant.host_ids = ['42']
  assert.equal(consent.canAllow, true)
  assert.equal(consent.grantExpiry.getHours(), 0)
  assert.equal(consent.disabledDate(new Date(0)), true)
  const limit = new Date(consentRequest.max_grant_expiry)
  assert.equal(consent.disabledDate(limit), false)
  assert.equal(consent.disabledDate(new Date(limit.getTime() + 1)), true)
  consent.grantExpiry = new Date(limit.getTime() + 86400_000)
  assert.equal(consent.canAllow, false)
  await consent.decide(true)
  assert.equal(decisions.length, 0)
  const chosen = new Date(limit.getFullYear(), limit.getMonth(), limit.getDate() - 5)
  consent.grantExpiry = chosen
  assert.equal(consent.canAllow, true)
  consent.note = '  office laptop  '
  await Promise.all([consent.decide(true), consent.decide(true)])
  assert.equal(consent.error, 'settings.mcp.unknown')
  await consent.decide(true)
  assert.deepEqual(decisions, [{ id: requestID, decision: {
    allow: true, note: 'office laptop', expires_at: chosen.toISOString(), scopes: ['monitor'], all_resources: false, host_ids: ['42'], database_ids: [],
  } }], 'The decision is never retried on a lost response')
  const declined = await openConsent()
  declined.note = 'keep this private'
  await declined.decide(false)
  assert.deepEqual(decisions[1], { id: requestID, decision: { allow: false } })
  assert.equal(declined.error, 'settings.mcp.unknown', 'A mismatched callback must not be followed')
  const certificateConsent = await openConsent()
  assert.deepEqual(certificateConsent.form.choices, scopes)
  assert.deepEqual(certificateConsent.form.grant.scopes, [], 'Every new consent starts unselected')
  assert.equal(certificateConsent.canAllow, false)
  certificateConsent.form.grant.scopes = ['ssh.certificates']
  assert.equal(certificateConsent.canAllow, false)
  assert.deepEqual(certificateConsent.form.fields.map(item => item.field), ['host_ids'])
  certificateConsent.form.grant.all_resources = true
  assert.equal(certificateConsent.canAllow, true)
  certificateConsent.form.grant.all_resources = false
  certificateConsent.form.grant.database_ids = ['7']
  assert.equal(certificateConsent.canAllow, false)
  certificateConsent.form.grant.host_ids = ['9007199254740993']
  assert.equal(certificateConsent.canAllow, true)
  await certificateConsent.decide(true)
  assert.deepEqual(decisions[2], { id: requestID, decision: {
    allow: true, scopes: ['ssh.certificates'], expires_at: certificateConsent.grantExpiry.toISOString(),
    all_resources: false, host_ids: ['9007199254740993'], database_ids: [],
  } })
  delete window.self
  delete window.top

  const { grantDate, expiryOptions, validExpiry } = await server.ssrLoadModule('/src/utils/mcpExpiry.ts')
  assert.equal(grantDate(1, new Date(2028, 1, 28, 18)).getDate(), 29)
  assert.equal(grantDate(30, new Date(2026, 2, 1, 10)).getHours(), 0)
  const presets = expiryOptions(consentRequest.max_grant_expiry, grantDate(90).toISOString())
  assert.deepEqual(presets.map(p => p.disabled), [true, true, false, false])
  assert.equal(presets[2].date.getTime(), grantDate(180).getTime())
  assert.equal(presets[3].date.getTime(), grantDate(0, limit).getTime())
  assert.equal(validExpiry(limit, consentRequest.max_grant_expiry, limit.toISOString()), false)
  const { default: Renew } = await server.ssrLoadModule('/src/components/MCPRenewDialog.vue')
  const renewalApp = { id: '55', expires_at: grantDate(90).toISOString() }
  const renewals = []
  mcpApi.renew = async (app, expires) => {
    renewals.push({ app, expires })
    throw { response: { status: 409 } }
  }
  const renewal = await setup(Renew, { app: renewalApp, limit: consentRequest.max_grant_expiry })
  assert.equal(renewal.expiry.getTime(), grantDate(180).getTime())
  renewal.expiry = new Date(renewalApp.expires_at)
  await renewal.renew()
  assert.equal(renewals.length, 0)
  renewal.expiry = chosen
  await Promise.all([renewal.renew(), renewal.renew()])
  assert.equal(renewal.stale, true)
  await renewal.renew()
  assert.deepEqual(renewals, [{ app: renewalApp, expires: chosen.toISOString() }])

  const { default: EditAccess } = await server.ssrLoadModule('/src/components/MCPAccessDialog.vue')
  const { hostApi } = await server.ssrLoadModule('/src/apis/hosts.ts')
  hostApi.list = async () => ['42', '9007199254740993'].map(host_id => ({ host_id, name: 'Test', address: 'localhost' }))
  const restricted = {
    id: '77', scopes: ['monitor', 'files.read', 'files.write', 'ssh.certificates'],
    all_resources: false, host_ids: ['9007199254740993', '404'], database_ids: [],
  }
  const edits = []
  mcpApi.updateAccess = async (original, access) => {
    edits.push({ original, access })
    return { ...original, ...access }
  }
  const editor = await setup(EditAccess, { app: restricted, scopes })
  assert.equal(editor.canSave, false)
  assert.deepEqual(editor.form.choices, scopes)
  assert.deepEqual([...editor.form.fields[0].options.keys()], ['42', '9007199254740993'])
  assert.deepEqual(editor.form.fields[0].unavailable, ['404'])
  editor.form.grant.scopes = ['monitor', 'ssh.certificates']
  await editor.save()
  assert.equal(edits.length, 0, 'An unavailable host must be removed first')
  editor.form.grant.host_ids = ['42']
  assert.equal(editor.canSave, true, 'An authorized user can replace a host')
  assert.equal(editor.restrictCertificates, true)
  editor.form.grant.all_resources = true
  assert.equal(editor.canSave, true)
  assert.equal(editor.restrictCertificates, false, 'Moving from selected hosts to all does not narrow SSH access')
  editor.form.grant.all_resources = false
  editor.form.grant.scopes = ['monitor', 'shell', 'ssh.certificates']
  assert.equal(editor.canSave, true)
  assert.deepEqual(restricted.host_ids, ['9007199254740993', '404'], 'Editing must not modify the original')
  await Promise.all([editor.save(), editor.save()])
  assert.deepEqual(edits, [{ original: restricted, access: {
    scopes: ['monitor', 'shell', 'ssh.certificates'], all_resources: false, host_ids: ['42'], database_ids: [],
  } }])
  const expanded = await setup(EditAccess, { app: { ...restricted, host_ids: ['42'] }, scopes })
  expanded.form.grant.host_ids = ['42', '9007199254740993']
  assert.equal(expanded.canSave, true)
  assert.equal(expanded.restrictCertificates, false, 'Adding a new host leaves prior SSH access unchanged')
  const allHosts = { ...restricted, all_resources: true, host_ids: [] }
  const broad = await setup(EditAccess, { app: allHosts, scopes })
  broad.form.grant.scopes = [...restricted.scopes, 'shell']
  assert.equal(broad.canSave, true, 'An existing grant can gain another supported scope')
  assert.equal(broad.restrictCertificates, false)
  broad.form.grant.scopes = ['unknown']
  assert.equal(broad.canSave, false)
  broad.form.grant.scopes = ['monitor']
  assert.equal(broad.canSave, true)
  assert.equal(broad.restrictCertificates, true)
  mcpApi.updateAccess = async () => { throw { response: { status: 409 } } }
  await broad.save()
  assert.equal(broad.open, true)
  assert.equal(broad.canSave, false, 'Conflicting edits require a reload')

  // SSR teardown stops watchers. Exercise resource changes in an active effect scope.
  const { databaseApi } = await server.ssrLoadModule('/src/apis/databases.ts')
  databaseApi.list = async () => [{ id: '7', name: 'Test', database: 'dev', address: 'localhost', port: 5432 }]
  const { useMCPAccess } = await server.ssrLoadModule('/src/composables/useMCPAccess.ts')
  const effects = effectScope()
  const adminAccess = effects.run(() => useMCPAccess(() => scopes))
  adminAccess.grant.scopes = ['credentials.manage']
  assert.equal(adminAccess.fields.length, 0)
  assert.equal(adminAccess.valid, true)
  for (const create of ['assets.create', 'database.create']) {
    adminAccess.grant.scopes = [create]
    assert.equal(adminAccess.valid, true, 'Direct registration supports an empty selection')
    assert.deepEqual(adminAccess.fields.map(item => [item.field, item.required]), [['host_ids', false]])
    adminAccess.grant.scopes = [create, 'shell']
    assert.equal(adminAccess.valid, false, 'Shell still requires hosts')
  }
  const changing = effects.run(() => useMCPAccess(() => scopes, allHosts))
  changing.grant.scopes = ['monitor', 'files.write']
  assert.deepEqual(changing.grant.scopes, ['monitor'], 'File write must follow file read')
  assert.equal(changing.grant.all_resources, true)
  changing.grant.scopes = ['monitor', 'database.read']
  assert.equal(changing.grant.all_resources, false, 'Adding databases cannot silently grant all databases')
  assert.equal(changing.reselect, true)
  assert.equal(changing.valid, false)
  await nextTick()
  await Promise.all(changing.fields.map(item => item.list.load()))
  changing.grant.host_ids = ['42']
  changing.grant.database_ids = ['7']
  assert.equal(changing.valid, true)
  changing.grant.all_resources = true
  changing.grant.scopes = ['database.read']
  assert.equal(changing.grant.all_resources, true, 'Removing a resource type preserves all for remaining resources')
  changing.grant.scopes = ['database.read', 'monitor']
  assert.equal(changing.grant.all_resources, false, 'Adding hosts cannot silently grant all hosts')
  assert.equal(changing.valid, false)
  effects.stop()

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
  assert.match(password.error, /重新登录.*密码是否已更改/)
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
  const { default: UsersView } = await server.ssrLoadModule('/src/views/UsersView.vue')
  const { userApi } = await server.ssrLoadModule('/src/apis/users.ts')
  const users = await setup(UsersView)
  users.formRef = { validate: async () => true }
  const updates = []
  userApi.list = async () => []
  userApi.update = async (id, data) => { updates.push([id, data]) }
  const admin = { id: '3', username: 'admin', role: 'admin', enabled: true }
  users.open('edit', admin)
  assert.equal(users.form.sshAccess, false, 'A missing SSH setting defaults to off even for administrators')
  admin.ssh_access_enabled = true
  users.form.enabled = false
  await users.save()
  assert.deepEqual(updates.pop(), ['3', { role: 'admin', enabled: false }], 'An unrelated save must not overwrite a newer SSH setting')
  users.open('edit', admin)
  assert.equal(users.form.sshAccess, true)
  users.form.sshAccess = false
  await users.save()
  assert.deepEqual(updates.pop(), ['3', { role: 'admin', enabled: true, ssh_access_enabled: false }])

  const ordinary = { id: '4', username: 'ordinary', role: 'user', enabled: true, ssh_access_enabled: false }
  users.open('edit', ordinary)
  users.form.sshAccess = true
  assert.equal(users.draft.dirty.value, true)
  await users.save()
  assert.deepEqual(updates.pop(), ['4', { role: 'user', enabled: true, ssh_access_enabled: true }])
  users.open('edit', ordinary)
  users.form.sshAccess = true
  users.form.sshAccess = false
  assert.equal(users.draft.dirty.value, false)
  users.form.role = 'admin'
  await users.save()
  assert.deepEqual(updates.pop(), ['4', { role: 'admin', enabled: true }])
  users.open('edit', admin)
  users.open('create')
  assert.equal(users.form.sshAccess, false)

  const { agentEnrollmentApi } = await server.ssrLoadModule('/src/apis/agentEnrollment.ts')
  const { default: Enrollment } = await server.ssrLoadModule('/src/components/AgentEnrollment.vue')
  const enrollment = await setup(Enrollment, { hostId: 'host-one', hostName: 'Test Host' })
  enrollment.status = { platforms: [], windows_available: false, macos_architectures: [] }
  for (const [platform, label] of [['linux', 'Linux'], ['darwin', 'macOS'], ['windows', 'Windows']]) {
    enrollment.platform = platform
    assert.ok(enrollment.platformNotice.includes(label), 'Unavailable packages name the selected platform')
  }
  enrollment.platform = 'linux'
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
  const { applyAccountLocale, languageOptions } = await server.ssrLoadModule('/src/i18n/index.ts')
  const { default: MCPSetup } = await server.ssrLoadModule('/src/components/MCPSetup.vue')
  const prompts = new Set()
  const updatePrompts = new Set()
  for (const { value } of languageOptions) {
    applyAccountLocale(value)
    const panel = await setup(MCPSetup, { origin: 'https://panel.example.com:8443' })
    assert.ok(panel.prompt.endsWith('https://panel.example.com:8443/api/agent-setup/prompt.md'), value)
    prompts.add(panel.prompt)
    panel.mode = 'update'
    assert.ok(panel.prompt.endsWith('https://panel.example.com:8443/api/agent-setup/skills-update.md'), value)
    updatePrompts.add(panel.prompt)
  }
  assert.equal(prompts.size, 9)
  assert.equal(updatePrompts.size, 9)
  applyAccountLocale('zh-CN')
  const linux = {
    ...active, agent_os: 'linux', agent_version: 'v0.1.1-rc.1', auto_update_enabled: true,
    remote_update_state: 'unsupported', update: { ...offer, sha256: 'a'.repeat(64) },
  }
  for (const platform of ['linux', 'darwin', 'windows']) {
    agentEnrollmentApi.status = async () => ({ ...linux, agent_os: platform, agent_id: platform })
    await enrollment.load()
    assert.equal(enrollment.allowRemoteUpdate, true)
    assert.equal(enrollment.firstUpgrade, true)
    enrollment.allowRemoteUpdate = false
    await enrollment.showUpdateCommand()
    assert.equal(updateRequest[5], true, `The first manual ${platform} upgrade can disable remote updates`)
  }

  const { default: Remote } = await server.ssrLoadModule('/src/components/AgentRemoteUpdate.vue')
  const remote = (status) => setup(Remote, { hostId: 'host-one', status, disabled: false })
  const available = { ...linux, remote_update_state: 'available' }
  const task = { id: 'task', source: 'automatic', status: 'waiting_idle', from_version: linux.agent_version, to_version: target }
  assert.equal((await remote(linux)).canUpgrade, false)
  const disabled = await remote({ ...available, remote_update_state: 'disabled' })
  assert.equal(disabled.canUpgrade, false)
  let automatic
  agentEnrollmentApi.autoUpdate = async (host, enabled) => {
    automatic = [host, enabled]
    return { auto_update_enabled: enabled }
  }
  await disabled.setAutoUpdate(true)
  assert.deepEqual(automatic, ['host-one', true], 'The asset preference remains independent of the local opt-out')
  assert.equal(disabled.canUpgrade, false)
  assert.match(disabled.remoteHint, /主机已禁用/)
  const pausedTask = { ...task, status: 'queued', reason: 'rollout_paused' }
  const paused = await remote({ ...available, update_task: pausedTask })
  assert.match(paused.taskText, /暂停/)
  assert.equal(paused.canUpgrade, true)
  const preparingTask = { ...task, status: 'queued', reason: 'preparing_package' }
  for (const source of ['manual', 'automatic']) {
    const preparing = await remote({ ...available, update_task: { ...preparingTask, source } })
    assert.match(preparing.taskText, /准备更新包/)
    assert.equal(preparing.locked, false, 'Panel download does not lock the Agent')
    assert.equal(preparing.canUpgrade, source === 'automatic', 'Only automatic preparation can be preempted')
    assert.equal(preparing.running, source === 'manual')
  }
  const missing = { ...preparingTask, reason: 'package_unavailable' }
  const retry = await remote({ ...available, update_task: missing })
  assert.match(retry.taskText, /自动重试/)
  assert.equal(retry.canUpgrade, true)
  const cancelled = await remote({ ...available, update_task: { ...missing, source: 'manual', status: 'cancelled' } })
  assert.equal(cancelled.taskText, 'Panel 无法下载或校验更新包。')
  assert.equal(cancelled.canUpgrade, true)
  agentEnrollmentApi.status = async () => ({ ...available, update_task: pausedTask })
  await enrollment.load()
  await enrollment.showUpdateCommand()
  await enrollment.load()
  assert.ok(enrollment.updateCommand, 'The manual command remains available while automatic updates are paused')
  agentEnrollmentApi.status = async () => ({ ...available, update_task: { ...task, status: 'applying' } })
  await enrollment.load()
  await enrollment.showUpdateCommand()
  assert.equal(enrollment.updateCommand, undefined, 'A version switch clears the command and prevents regeneration')
  for (const reason of ['checksum_mismatch', 'build_mismatch', 'invalid_package', 'insufficient_space', 'trial_interrupted']) {
    const failed = await remote({ ...available, update_task: { ...task, status: 'failed', reason } })
    assert.match(failed.taskText, /失败。 .+。/)
  }
  const running = await remote({ ...available, update_task: { ...task, status: 'downloading', received: 1, size: 4 } })
  assert.equal(running.canUpgrade, false)
  assert.equal(running.running, true)
  assert.match(running.taskText, /25%/)
  const waiting = await remote({ ...available, update_task: task })
  await waiting.setAutoUpdate(false)
  assert.deepEqual(automatic, ['host-one', false])
  assert.equal(waiting.canUpgrade, true)
  const submitted = []
  agentEnrollmentApi.updateNow = async (...args) => { submitted.push(args); return { ...task, source: 'manual', status: 'queued' } }
  const stale = (await remote(available)).upgrade()
  assert.match(dialogs.activeDialog.value.message, /中断.*任务.*连接/)
  available.update = { ...linux.update, sha256: 'b'.repeat(64) }
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await stale
  assert.equal(submitted.length, 0, 'A changed package cannot use a previous confirmation')
  const immediate = waiting.upgrade()
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await immediate
  assert.deepEqual(submitted, [['host-one', active.agent_id, linux.agent_version, target, linux.update.sha256]])
  const uncertain = await remote({ ...available, update_task: { ...task, status: 'reconciling' } })
  assert.equal(uncertain.canUpgrade, false)
  assert.equal(uncertain.running, false)
  assert.match(uncertain.taskText, /升级结果未知/)
  let resolved
  agentEnrollmentApi.resolveUpdate = async (...args) => { resolved = args; return { ...task, status: 'failed' } }
  const resolve = uncertain.resolve()
  assert.match(dialogs.activeDialog.value.message, /主机.*无法撤回/)
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await resolve
  assert.deepEqual(resolved, ['host-one', active.agent_id, task.id])

  const { formError, hasFormErrorDetail } = await server.ssrLoadModule('/src/utils/forms.ts')
  const unconfirmed = { response: { status: 400, data: { code: 'outcome_unknown', error: 'untranslated detail' } } }
  assert.equal(hasFormErrorDetail(unconfirmed), false)
  assert.equal(formError(unconfirmed, '查看目标目录'), '查看目标目录')
  assert.equal(formError(unconfirmed), '操作结果未知')
  for (const code of ['ETIMEDOUT', 'ECONNABORTED', 'ERR_NETWORK']) {
    assert.equal(hasFormErrorDetail({ code }), false)
    assert.doesNotMatch(formError({ code }), /保存失败/)
    assert.match(formError({ code }, '查看目标目录'), /查看目标目录$/)
    assert.equal(formError({ code, config: { method: 'GET' } }, '列表加载失败'), formError({ code }))
    assert.match(formError({ code, config: { method: 'post' } }, '查看目标目录'), /查看目标目录$/)
  }
  const rejected = { response: { status: 400, data: { error: 'Invalid input' } } }
  assert.equal(hasFormErrorDetail(rejected), true)
  assert.equal(formError(rejected, '查看目标目录'), 'Invalid input')
  assert.equal(formError(rejected, ''), 'Invalid input')
  assert.equal(formError({}, ''), '')
  assert.equal(formError({}), '请求失败。')

  const { securityApi } = await server.ssrLoadModule('/src/apis/security.ts')
  const { default: Profile } = await server.ssrLoadModule('/src/components/AccountProfile.vue')
  const profile = await setup(Profile)
  profile.open(profile.fields.find(field => field.key === 'nickname'))
  profile.draft = 'tester'
  securityApi.updateProfile = async () => { throw rejected }
  await profile.save()
  assert.equal(dialogs.activeDialog.value.title, '保存昵称失败')
  assert.equal(profile.canSave, true)
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  securityApi.updateProfile = async () => { throw new Error('connection lost') }
  await profile.save()
  assert.equal(dialogs.activeDialog.value.title, '保存昵称 · 未知')
  assert.equal(profile.canSave, false)
  dialogs.finishDialog(true)
  dialogs.dialogClosed()

  const { credentialApi } = await server.ssrLoadModule('/src/apis/credentials.ts')
  const { default: Credentials } = await server.ssrLoadModule('/src/views/CredentialsView.vue')
  const credentials = await setup(Credentials)
  credentials.formRef = { validate: async () => true }
  credentials.form.private_key = 'unit-test'
  credentialApi.create = async () => { throw unconfirmed }
  await credentials.save()
  assert.match(credentials.saveError, /凭据是否已创建/)
  assert.equal(credentials.form.private_key, '')
  credentialApi.create = async () => { throw rejected }
  await credentials.save()
  assert.equal(credentials.saveError, 'Invalid input', 'Validation errors do not ask users to resubmit blindly')

  const { fileUndoMessage } = await server.ssrLoadModule('/src/ai/fileUndo.ts')
  const { toolPresentation } = await server.ssrLoadModule('/src/ai/toolPresentation.ts')
  const updating = formError({ response: { data: { code: 'agent_updating' } } })
  assert.match(updating, /Agent 正在升级/)
  assert.equal(fileUndoMessage('agent_updating'), updating)
  for (const result of [{ code: 'agent_updating' }, { error: { reason_code: 'agent_updating' } }]) {
    assert.deepEqual(toolPresentation({ name: 'asset_docker_read', arguments: {}, result }, {}).messages, [updating])
  }

  const { privateInputs } = await server.ssrLoadModule('/src/apis/privateInputs.ts')
  const { default: Inputs } = await server.ssrLoadModule('/src/components/AIPrivateInputs.vue')
  privateInputs.list = async () => []
  privateInputs.submit = async () => { throw { isAxiosError: true, response: { status: 503, data: { code: 'agent_updating' } } } }
  const input = await setup(Inputs, { conversation: '1', active: false, ensureConversation: async () => '1' })
  Object.assign(input, { visible: true, host: '1', purpose: 'test', token: 'fixture' })
  await input.submit()
  assert.equal(input.error, updating)

  for (const [version, action] of [['v0.1.1-rc.1', 'upgrade'], [target, 'reinstall'], ['v0.1.1', 'downgrade']]) {
    const available = action === 'upgrade' ? { update: offer } : { force_update: { ...offer, action } }
    agentEnrollmentApi.status = async () => ({ ...active, agent_version: version, ...available })
    await enrollment.load()
    assert.equal(enrollment.updateCommand, undefined, 'A version change clears the old command')
    await enrollment.showUpdateCommand()
    assert.deepEqual(updateRequest, ['host-one', active.agent_id, version, target, action !== 'upgrade', false])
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
  let interruptedIssues = 0
  agentEnrollmentApi.issue = async () => {
    interruptedIssues++
    throw new Error('connection lost')
  }
  await enrollment.issue()
  await enrollment.issue()
  assert.match(enrollment.error, /刷新状态.*是否已生成/)
  assert.equal(interruptedIssues, 1, 'A lost response requires a status refresh before issuing another command')
  await enrollment.load()
  clearTimeout(enrollment.timer)
  let issueCalls = 0
  enrollment.allowRemoteUpdate = false
  agentEnrollmentApi.issue = async (host, replace, oldAgent, platform, disableRemoteUpdate) => {
    assert.equal(platform, 'linux')
    assert.equal(disableRemoteUpdate, true)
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
  let current = { ...active }
  agentEnrollmentApi.status = async () => ({ ...current })
  await enrollment.load()
  const flags = []
  agentEnrollmentApi.retire = async (_host, _agent, clear) => {
    flags.push(clear)
    current = { ...retired, retired_monitoring: !clear }
  }
  for (const clear of [false, true]) {
    current = { ...active }
    await enrollment.load()
    const retiring = enrollment.retire()
    assert.ok(dialogs.activeDialog.value.options.checkbox)
    dialogs.finishDialog(true, clear ? 'checked' : '')
    dialogs.dialogClosed()
    await retiring
    assert.equal(enrollment.status.retired_monitoring, !clear)
  }
  assert.deepEqual(flags, [false, true])
  const cleanups = []
  agentEnrollmentApi.clearMonitoring = async (host, agent) => {
    cleanups.push([host, agent])
    current.retired_monitoring = false
  }
  current = { ...retired, retired_monitoring: true }
  await enrollment.load()
  const staleCleanup = enrollment.clearMonitoringData()
  enrollment.status = { ...active, agent_id: 'replacement' }
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await staleCleanup
  assert.equal(enrollment.needsRefresh, true)
  assert.equal(cleanups.length, 0)
  await enrollment.load()
  const cleanup = enrollment.clearMonitoringData()
  dialogs.finishDialog(true)
  dialogs.dialogClosed()
  await cleanup
  assert.deepEqual(cleanups, [['host-one', 'old-agent']])
  assert.equal(enrollment.status.retired_monitoring, false)
  clearTimeout(enrollment.timer)

  const { downloadOptions, downloadCommand, releaseTag } = await server.ssrLoadModule('/src/utils/agentDownload.ts')
  assert.equal(releaseTag('v0.0.1-dev-1f94af092821'), false)
  assert.equal(releaseTag('v0.2.0'), true)
  const url = 'https://github.com/naluoxi/opscairn/releases/download/v0.2.0-rc.2/'
  const curl = "curl --disable -fsSL --proto '=https' "
  const command = curl + `'${url}install.sh' | sudo sh -s -- --server 'https://panel.example' --token 'unit-fixture'`
  const proxy = 'http://127.0.0.1:7890'
  const options = { ...downloadOptions(), proxy, ghProxy: 'https://mirror.example/github///', trusted: true }
  const mirror = 'https://mirror.example/github/'
  const installerArgs = ` --proxy '${proxy}' --ghproxy '${mirror}'`
  const proxied = command.replace(curl, curl + `--proxy '${proxy}' `).replace(url, mirror + url) + installerArgs
  assert.equal(downloadCommand(command, options, false).command, proxied)
  assert.equal(downloadCommand(command, { ...options, proxy: '' }, false).command,
    command.replace(url, mirror + url) + ` --ghproxy '${mirror}'`)
  assert.match(downloadCommand(command, { ...options, proxy: 'http://proxy.example:80' }, false).command, /proxy.example:80'/)
  const mac = curl + `'${url}install-macos.sh' | sudo /bin/bash -p -s -- --update-agent 'old-agent'`
  const httpProxy = 'http://[::1]:7891'
  assert.equal(downloadCommand(mac, { ...options, separate: true, httpProxy }, false).command,
    `http_proxy='${httpProxy}' https_proxy='${proxy}' ` + mac.replace(url, mirror + url) + installerArgs)
  assert.equal(downloadCommand(mac, { ...downloadOptions(), separate: true, httpProxy }, false).command,
    `http_proxy='${httpProxy}' ` + mac, 'HTTP_PROXY does not control HTTPS package downloads')
  const ps = `& ([scriptblock]::Create([Text.Encoding]::UTF8.GetString((iwr -UseBasicParsing -ErrorAction Stop -Uri '${url}install.ps1').RawContentStream.ToArray()))) -Token 'unit-fixture'`
  assert.equal(downloadCommand(ps, options, true).command,
    ps.replace('-Uri', `-Proxy '${proxy}' -Uri`).replace(url, mirror + url) + ` -Proxy '${proxy}' -GHProxy '${mirror}'`)
  const update = ps.replace('install.ps1', 'update.ps1').replace('-Token', '-ExpectedAgentId')
  assert.equal(downloadCommand(update, { ...downloadOptions(), proxy }, true).command,
    update.replace('-Uri', `-Proxy '${proxy}' -Uri`) + ` -Proxy '${proxy}'`)
  assert.equal(downloadCommand(ps, options, false).error, 'unsupported')
  assert.equal(downloadCommand(command, { ...options, ghProxy: proxy }, false).error, 'prefix')
  for (const unsafe of ["https://example.com/'", 'https://...', 'http://user:password@host', 'https://proxy.example/?q=token',
    'https://proxy.example/#fragment', 'https://host/../path', "https://proxy.example/’", 'https://host/$(foo)', 'https://host/\nscript']) {
    assert.equal(downloadCommand(command, { ...options, proxy: unsafe }, false).error, 'proxy')
    assert.equal(downloadCommand(ps, { ...options, ghProxy: unsafe }, true).error, 'prefix')
  }
  const preview = await setup(Enrollment, { hostId: 'host-two' })
  agentEnrollmentApi.status = async () => ({ ...active, version: 'v0.2.0-rc.2', bound: false, agent_id: '' })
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
    preview.download = { ...options, trusted: false }
    await preview.copyCommand()
    assert.equal(preview.preview.error, 'trust')
    assert.deepEqual(captured, [command], 'Untrusted GHProxy blocks copying')
    preview.download.trusted = true
    await preview.copyCommand()
    assert.deepEqual(captured, [command, proxied], 'Copy uses the preview, preserving the original token')
    assert.equal(requests, 1, 'Editing download settings and copying never issue a new token')
    preview.installation.expires_at = new Date(Date.now() - 1).toISOString()
    await preview.copyCommand()
    assert.deepEqual(captured, [command, proxied], 'Copy rechecks expiry even if the timer has been throttled')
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
