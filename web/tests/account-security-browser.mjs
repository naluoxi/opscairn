// Opt-in acceptance against an actual Panel, TLS Vite and disposable PostgreSQL.
// Run through scripts/ci/with-postgres.sh; no API routes are mocked.
import assert from 'node:assert/strict'
import { createHmac, randomBytes } from 'node:crypto'
import { spawn, spawnSync } from 'node:child_process'
import { mkdtemp, readFile, writeFile, mkdir, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { createServer as netServer } from 'node:net'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'

assert.equal(process.env.OPSCAIRN_CI, '1', 'use the disposable PostgreSQL wrapper')
assert.equal(process.env.PGHOST, '127.0.0.1')
assert.equal(process.env.PGDATABASE, 'opscairn_ci')
assert.ok(process.env.OPSCAIRN_SECURITY_BINARY)
const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const root = resolve(fileURLToPath(new URL('../..', import.meta.url)))
const runtime = await mkdtemp(join(tmpdir(), 'opscairn-security-browser-'))
const evidence = resolve(
  process.env.OPSCAIRN_SECURITY_EVIDENCE ?? '/workspace/scratch/account-security-evidence',
)
await mkdir(evidence, { recursive: true })
function sql(statement) {
  const result = spawnSync('psql', ['-X', '-qAt', '-v', 'ON_ERROR_STOP=1', '-c', statement], {
    encoding: 'utf8',
    env: process.env,
  })
  assert.equal(result.status, 0, 'isolated PostgreSQL fixture command failed')
  return result.stdout.trim()
}
async function port() {
  const server = netServer()
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  const value = server.address().port
  await new Promise((resolve) => server.close(resolve))
  return value
}
const apiPort = await port()
const webPort = await port()
const origin = `https://localhost:${webPort}`
const panelEnv = {
  PATH: process.env.PATH,
  LD_LIBRARY_PATH: process.env.LD_LIBRARY_PATH,
  DATABASE_PASSWORD: process.env.PGPASSWORD,
  CREDENTIALS_MASTER_KEY: randomBytes(32).toString('base64'),
  AUTH_PASSKEY_RP_ID: 'localhost',
}
const config = join(runtime, 'config.yaml')
const legacyEnv = join(runtime, '.env')
const oauthSecret = randomBytes(24).toString('hex')
await writeFile(legacyEnv, `AUTH_GITHUB_CLIENT_SECRET=${oauthSecret}\nAUTH_GITHUB_CLIENT_ID=isolated-env-client\n`, { mode: 0o600 })
await writeFile(
  config,
  `server:
  addr: "127.0.0.1:${apiPort}"
  node_id: 997
agent:
  listen: "127.0.0.1:0"
  tls_listen: ""
auth:
  cookie_secure: true
  bcrypt_cost: 4
  passkey:
    enabled: true
    rp_id: superseded.example
    origins: ["${origin}"]
  github:
    enabled: true
    client_id: isolated-ui-client
    callback_url: "${origin}/api/auth/github/callback"
database:
  host: 127.0.0.1
  port: ${process.env.PGPORT}
  name: opscairn_ci
  user: opscairn_ci
  sslmode: ${process.env.PGSSLMODE === 'disable' ? 'disable' : 'require'}
`,
  { mode: 0o600 },
)
let panelOutput = ''
let panel
const initialBinary = process.env.OPSCAIRN_OLD_SECURITY_BINARY ?? process.env.OPSCAIRN_SECURITY_BINARY
function startPanel(binary) {
  panelOutput = ''
  panel = spawn(binary, ['-config', config, '-env', legacyEnv], { env: panelEnv, stdio: ['ignore', 'pipe', 'pipe'] })
  panel.stdout.on('data', data => { panelOutput += data.toString() })
  panel.stderr.on('data', () => {})
}
async function stopPanel() {
  if (!panel || panel.exitCode !== null || panel.signalCode !== null) return
  panel.kill('SIGTERM')
  await new Promise(resolve => panel.once('exit', resolve))
}
async function ready() {
  for (let attempt = 0; attempt < 100; attempt++) {
    if (panel.exitCode !== null) throw new Error('isolated Panel exited before becoming ready')
    try {
      if ((await fetch(`http://127.0.0.1:${apiPort}/api/healthz`)).ok) return
    } catch {}
    await new Promise(resolve => setTimeout(resolve, 100))
  }
  throw new Error('isolated Panel startup timed out')
}
let vite
let browser
const results = []
function checked(label) {
  results.push(label)
  console.log(`PASS ${label}`)
}
function totp(secret, at = Date.now()) {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
  const bits = [...secret].map((ch) => alphabet.indexOf(ch).toString(2).padStart(5, '0')).join('')
  const key = Buffer.from(bits.match(/.{8}/g).map((bits) => parseInt(bits, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(Math.floor(at / 30000)))
  const mac = createHmac('sha1', key).update(counter).digest()
  const number = mac.readUInt32BE(mac[19] & 15) & 0x7fffffff
  return (number % 1000000).toString().padStart(6, '0')
}
// Fixture setup resets only the consumed time-step between independent cases.
// Explicit replay cases never reset it. No production clock/validation is relaxed.
function freshOTP(secret, id) {
  sql(`UPDATE users SET totp_last_step=-1 WHERE id=${id}`)
  return totp(secret)
}
try {
  startPanel(initialBinary)
  await ready()
  const adminPassword = panelOutput.match(/密\s*码：([^\r\n]+)/)?.[1]?.trim()
  assert.ok(adminPassword, 'fresh isolated bootstrap password missing')
  panelOutput = ''
  const user = spawnSync(
    initialBinary,
    ['user', 'add', '--name', 'browser-user', '--config', config, '--env', legacyEnv],
    { env: panelEnv, encoding: 'utf8' },
  )
  assert.equal(user.status, 0, 'isolated user provisioning failed')
  let password = user.stdout.match(/）：([^\r\n]+)/)?.[1]?.trim()
  assert.ok(password)
  const userID = sql("SELECT id FROM users WHERE username='browser-user'")
  const cert = join(runtime, 'server.crt')
  const key = join(runtime, 'server.key')
  assert.equal(
    spawnSync(
      'openssl',
      [
        'req',
        '-x509',
        '-newkey',
        'rsa:2048',
        '-nodes',
        '-days',
        '1',
        '-subj',
        '/CN=localhost',
        '-addext',
        'subjectAltName=DNS:localhost,IP:127.0.0.1',
        '-keyout',
        key,
        '-out',
        cert,
      ],
      { stdio: 'ignore' },
    ).status,
    0,
  )
  vite = await createServer({
    root: join(root, 'web'),
    configFile: join(root, 'web/vite.config.ts'),
    server: {
      host: '127.0.0.1',
      port: webPort,
      strictPort: true,
      https: { key: await readFile(key), cert: await readFile(cert) },
      proxy: { '/api': { target: `http://127.0.0.1:${apiPort}`, changeOrigin: false, ws: true } },
    },
  })
  await vite.listen()
  browser = await chromium.launch({
    executablePath: process.env.OPSCAIRN_CHROMIUM ?? '/usr/bin/chromium',
    headless: true,
    args: ['--no-sandbox'],
  })
  const context = await browser.newContext({
    ignoreHTTPSErrors: true,
    locale: 'zh-CN',
    viewport: { width: 1440, height: 1000 },
  })
  const page = await context.newPage()
  const consoleErrors = []
  page.on('pageerror', (error) => consoleErrors.push(error.message))
  const cdp = await context.newCDPSession(page)
  await cdp.send('WebAuthn.enable')
  let { authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', {
    options: {
      protocol: 'ctap2',
      transport: 'internal',
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  })
  await page.goto(origin + '/login')
  async function request(path, data, method = 'POST', headers = {}) {
    return page.evaluate(
      async ({ path, data, method, headers }) => {
        const response = await fetch('/api/auth/' + path, {
          method,
          headers: { 'Content-Type': 'application/json', ...headers },
          ...(method === 'GET' ? {} : { body: JSON.stringify(data ?? {}) }),
        })
        return { status: response.status, body: await response.json() }
      },
      { path, data, method, headers },
    )
  }
  async function login() {
    await page.goto(origin + '/login')
    await page.getByRole('textbox', { name: '用户名', exact: true }).fill('browser-user')
    await page.getByRole('textbox', { name: '密码', exact: true }).fill(password)
    await page.getByRole('button', { name: '登录', exact: true }).click()
  }
  const mfaDialog = page.getByRole('dialog', { name: '二次验证', exact: true })
  const passwordDialog = page.getByRole('dialog', { name: '验证身份', exact: true })
  const dialogPanel = page.locator('.verification-dialog:visible')
  async function captureVerification(name) {
    await dialogPanel.screenshot({ path: join(evidence, name + '.png'), animations: 'disabled' })
    return dialogPanel.evaluate(panel => {
      const bounds = panel.getBoundingClientRect()
      const icon = panel.querySelector('.verification-icon')
      const glyph = icon.getBoundingClientRect()
      const link = panel.querySelector('.el-dialog__footer button')?.getBoundingClientRect()
      const center = bounds.x + bounds.width / 2
      if (Math.abs(bounds.x + bounds.width / 2 - innerWidth / 2) > 2 ||
          Math.abs(bounds.y + bounds.height / 2 - innerHeight / 2) > 2 ||
          Math.abs(glyph.x + glyph.width / 2 - center) > 1 ||
          (link && Math.abs(link.x + link.width / 2 - center) > 1)) {
        throw new Error('verification dialog, icon, or alternate method is off center')
      }
      return icon.querySelector('path').getAttribute('d')
    })
  }
  async function enterSecurity() {
    await page.goto(origin + '/account/security')
    await page.getByRole('heading', { name: 'Passkey', exact: true }).waitFor()
  }
  async function setAccountLanguage(accountID, locale) {
    const response = await page.request.put(origin + '/api/account/preferences/locale', {
      headers: { Origin: origin }, data: { account_id: accountID, locale },
    })
    assert.equal(response.status(), 200)
    await page.reload()
    await page.waitForFunction(language => document.documentElement.lang === language, locale)
  }
  await page.getByRole('button', { name: '使用 GitHub 登录', exact: true }).waitFor()
  await page.screenshot({ path: join(evidence, 'login-desktop.png'), fullPage: true })
  await page.locator('.login-card').screenshot({ path: join(evidence, 'login-component.png') })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: join(evidence, 'login-mobile.png'), fullPage: true })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await login()
  await page.waitForURL('**/assets')
  await enterSecurity()
  assert.equal(
    await page.getByRole('button', { name: '添加 Passkey', exact: true }).isDisabled(),
    true,
  )
  const guarded = await request('security/passkeys/begin', { name: 'forbidden', otp: '123456' })
  assert.equal(guarded.status, 400)
  checked('TOTP prerequisite enforced in UI and backend')
  await page.getByRole('button', { name: '启用', exact: true }).click()
  await page.getByRole('textbox', { name: '当前密码', exact: true }).fill(password)
  await page.getByRole('button', { name: '下一步', exact: true }).click()
  const setupCode = page.locator('.totp-setup code')
  await setupCode.waitFor()
  const secret = await setupCode.textContent()
  await page.getByRole('textbox', { name: 'TOTP 验证码', exact: true }).fill(totp(secret))
  await page.getByRole('button', { name: '确认', exact: true }).click()
  await page.waitForURL('**/login**')
  checked('real UI TOTP enrollment confirms and revokes existing login')
  await login()
  await page.getByRole('heading', { name: '二次验证' }).waitFor()
  assert.equal((await request('me', undefined, 'GET')).status, 401)
  assert.equal((await request('totp/login', { otp: totp(secret) })).status, 400)
  checked('restricted password login rejects ordinary API and enrollment OTP replay')
  await request('cancel')
  await login()
  const otp = freshOTP(secret, userID)
  await page.getByRole('textbox', { name: 'TOTP 验证码', exact: true }).fill(otp)
  await page.getByRole('button', { name: '验证 TOTP', exact: true }).click()
  await page.waitForURL('**/assets')
  async function addPasskey(name, first = false) {
    await enterSecurity()
    await page.getByRole('button', { name: '添加 Passkey', exact: true }).click()
    const form = page.getByRole('dialog', { name: '添加 Passkey', exact: true })
    await form.getByRole('textbox', { name: 'Passkey 名称' }).fill(name)
    assert.equal(await form.locator('[autocomplete="one-time-code"]').count(), 0)
    await form.getByRole('button', { name: '确认', exact: true }).click()
    if (first) {
      await mfaDialog.getByLabel('TOTP 验证码', { exact: true }).fill(freshOTP(secret, userID))
      await mfaDialog.getByRole('button', { name: '确认', exact: true }).click()
    }
    await page.waitForURL('**/login**')
  }
  await addPasskey('笔记本通行密钥', true)
  checked('Chromium native resident Passkey registration with UV')
  async function directLogin() {
    const signedIn = page.waitForResponse(response => response.url().endsWith('/passkeys/login/finish'))
    await page.getByRole('button', { name: '使用 Passkey 登录', exact: true }).click()
    assert.equal((await signedIn).status(), 200)
    await page.waitForURL((url) => url.pathname !== '/login')
    assert.equal((await request('me', undefined, 'GET')).status, 200)
  }
  if (process.env.OPSCAIRN_OLD_SECURITY_BINARY) {
    const oldOptions = await request('github/login')
    assert.equal(oldOptions.status, 200)
    assert.equal(new URL(oldOptions.body.url).searchParams.get('client_id'), 'isolated-env-client')
    assert.equal(sql("SELECT to_regclass('auth_login_settings') IS NULL"), 't')
    await stopPanel()
    startPanel(process.env.OPSCAIRN_SECURITY_BINARY)
    await ready()
    assert.equal(sql('SELECT version FROM auth_login_settings WHERE singleton'), '1')
    await page.reload()
    await directLogin()
    await request('logout')
    await page.goto(origin + '/login')
    const imported = await request('github/login')
    assert.equal(imported.status, 200)
    assert.equal(new URL(imported.body.url).searchParams.get('client_id'), 'isolated-env-client')
    checked('unchanged YAML and env upgrade preserves Passkey and the effective OAuth client')
  }
  await directLogin()
  // Use the existing authenticator to authorize the addition, then present a
  // different device for creation. Both requests reach the real Panel.
  const registerEndpoint = '**/api/auth/security/passkeys/begin'
  await page.route(registerEndpoint, async route => {
    if (route.request().postDataJSON().ticket) {
      await cdp.send('WebAuthn.removeVirtualAuthenticator', { authenticatorId })
      ;({ authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', {
        options: {
          protocol: 'ctap2', transport: 'internal', hasResidentKey: true,
          hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true,
        },
      }))
    }
    await route.continue()
  })
  const additionVerified = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/finish'))
  await addPasskey('备用通行密钥')
  assert.equal((await additionVerified).status(), 200)
  await page.unroute(registerEndpoint)
  await directLogin()
  await enterSecurity()
  assert.equal(await page.locator('.passkeys-table tbody tr').count(), 2)
  assert.equal(await page.getByRole('button', { name: '关闭', exact: true }).isDisabled(), true)
  assert.equal(
    (await request('security/totp/disable', { otp: freshOTP(secret, userID) })).status,
    409,
  )
  checked('multiple credentials and remaining-Passkey TOTP-disable guard')
  // Capture full page, focused region and enlarged region without secret material.
  await page.screenshot({ path: join(evidence, 'account-security-desktop.png'), fullPage: true })
  await page
    .locator('.account-security')
    .screenshot({ path: join(evidence, 'account-security-component.png') })
  const zoom = await browser.newContext({
    ignoreHTTPSErrors: true,
    viewport: { width: 1440, height: 1000 },
    deviceScaleFactor: 2,
    storageState: await context.storageState(),
  })
  const zoomPage = await zoom.newPage()
  await zoomPage.goto(origin + '/account/security')
  await zoomPage.getByText('备用通行密钥', { exact: true }).waitFor()
  await zoomPage
    .locator('.account-security')
    .screenshot({ path: join(evidence, 'account-security-2x.png') })
  await zoom.close()
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: join(evidence, 'account-security-mobile.png'), fullPage: true })
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true)
  await page.setViewportSize({ width: 1440, height: 1000 })
  // Rename is authenticated but does not change key material or revoke sessions.
  await page.getByRole('button', { name: '重命名', exact: true }).first().click()
  await page.getByRole('textbox', { name: 'Passkey 名称' }).fill('常用设备')
  let renameRequests = 0
  const renameObserver = (request) => {
    if (request.url().includes('/rename')) renameRequests++
  }
  page.on('request', renameObserver)
  await page.getByRole('button', { name: '确认', exact: true }).evaluate((button) => {
    button.click()
    button.click()
  })
  await page.getByText('常用设备', { exact: true }).waitFor()
  assert.equal(renameRequests, 1)
  page.off('request', renameObserver)
  await setAccountLanguage(userID, 'en-US')
  await page.setViewportSize({ width: 390, height: 844 })
  const personalDialog = page.getByRole('dialog', { name: 'Two-step verification', exact: true })
  await page.getByRole('button', { name: 'Bind', exact: true }).click()
  const linkForm = page.getByRole('dialog', { name: 'Link GitHub', exact: true })
  assert.equal(await linkForm.locator('input').count(), 0)
  const finishPath = '**/api/auth/security/step-up/passkey/finish'
  const submission = Promise.withResolvers()
  const releaseSignature = Promise.withResolvers()
  await page.route(finishPath, async route => {
    submission.resolve()
    await releaseSignature.promise
    sql("UPDATE auth_flows SET expires_at=clock_timestamp() WHERE purpose='passkey_step_up'")
    await route.continue()
  })
  await linkForm.getByRole('button', { name: 'Confirm', exact: true }).click()
  await submission.promise
  try {
    await personalDialog.getByRole('status').waitFor()
    await page.screenshot({ path: join(evidence, 'member-github-en-mobile.png'), fullPage: true, animations: 'disabled' })
    await captureVerification('member-github-en-component')
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true)
  } finally {
    releaseSignature.resolve()
  }
  await personalDialog.getByRole('alert').waitFor()
  await page.unroute(finishPath)
  await personalDialog.getByRole('button', { name: 'Use a verification code', exact: true }).click()
  assert.equal(await personalDialog.locator('input[type="password"]').count(), 0)
  // Stop at the provider boundary. Go acceptance covers the OAuth callback
  // with a local provider and the real PKCE/state exchange.
  await page.route('https://github.com/login/oauth/authorize**', route => route.fulfill({ status: 200, body: '' }))
  const englishOTP = personalDialog.getByLabel('TOTP verification code')
  await englishOTP.fill('00000')
  assert.equal(await personalDialog.getByRole('button', { name: 'Confirm', exact: true }).isDisabled(), true)
  const invalidOTP = ['000000', '111111', '222222', '333333'].find(value =>
    ![-30000, 0, 30000].some(offset => value === totp(secret, Date.now() + offset)))
  await englishOTP.fill(invalidOTP)
  await personalDialog.getByRole('button', { name: 'Confirm', exact: true }).click()
  await personalDialog.getByText('Authentication failed', { exact: true }).waitFor()
  await englishOTP.fill(freshOTP(secret, userID))
  await personalDialog.getByRole('button', { name: 'Confirm', exact: true }).click()
  await page.waitForURL('https://github.com/login/oauth/authorize**')
  await page.goto(origin + '/account/security')
  await page.unroute('https://github.com/login/oauth/authorize**')
  checked('English mobile GitHub linking: automatic Passkey, rejected challenge, TOTP fallback and verified OAuth redirect')

  await page.setViewportSize({ width: 1440, height: 1000 })
  for (const username of ['member-renamed', 'browser-user']) {
    await page.getByRole('button', { name: 'Edit Login name', exact: true }).click()
    const form = page.getByRole('dialog', { name: 'Edit Login name', exact: true })
    await form.getByLabel('Login name', { exact: true }).fill(username)
    const verified = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/finish'))
    await form.getByRole('button', { name: 'Save Login name', exact: true }).click()
    assert.equal((await verified).status(), 200)
    await form.waitFor({ state: 'hidden' })
    assert.equal((await request('me', undefined, 'GET')).body.username, username)
  }
  // Seed only the external identity for the independent unlink case.
  sql(`INSERT INTO account_github(github_id,user_id,login) VALUES ('710003',${userID},'linked-fixture')`)
  await page.reload()
  await page.getByRole('button', { name: 'Unbind', exact: true }).click()
  const unlinkForm = page.getByRole('dialog', { name: 'Unlink GitHub', exact: true })
  const unlinkVerified = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/finish'))
  await unlinkForm.getByRole('button', { name: 'Confirm', exact: true }).click()
  assert.equal((await unlinkVerified).status(), 200)
  await page.waitForURL('**/login**')
  assert.equal(sql(`SELECT count(*) FROM account_github WHERE user_id=${userID}`), '0')
  assert.equal(sql(`SELECT count(*) FROM sessions WHERE user_id=${userID} AND revoked_at IS NULL`), '0')
  await page.getByRole('button', { name: /使用 Passkey 登录|Sign in with Passkey/ }).click()
  await page.waitForURL(url => url.pathname === '/account/security')
  await setAccountLanguage(userID, 'zh-CN')
  await enterSecurity()
  checked('ordinary account changes its own sign-in name and unlinks GitHub using fresh Passkeys')
  await page.getByRole('button', { name: '添加 Passkey', exact: true }).click()
  await page.getByRole('textbox', { name: 'Passkey 名称' }).fill('cancelled-device')
  await page.getByRole('dialog', { name: '添加 Passkey' }).getByRole('button', { name: '取消', exact: true }).click()
  await page.getByRole('dialog', { name: '放弃未保存的修改？' }).getByRole('button', { name: '放弃修改' }).click()
  await page.getByRole('dialog', { name: '添加 Passkey' }).waitFor({ state: 'hidden' })
  await page.getByRole('button', { name: '添加 Passkey', exact: true }).click()
  assert.equal(await page.getByRole('textbox', { name: 'Passkey 名称' }).inputValue(), '')
  assert.equal(await page.getByRole('textbox', { name: 'TOTP 验证码', exact: true }).count(), 0)
  await page.getByRole('textbox', { name: 'Passkey 名称' }).fill('expired-session-device')
  await request('logout')
  await page.getByRole('button', { name: '确认', exact: true }).click()
  await page.waitForURL('**/login**')
  assert.equal(sql(`SELECT count(*) FROM account_passkeys WHERE user_id=${userID}`), '2')
  checked('credential naming, double-click suppression, cancel cleanup and expired session')
  // Use the browser's actual WebAuthn assertions for protocol failure tests.
  async function assertion(options) {
    return page.evaluate(async (options) => {
      const decode = (value) =>
        Uint8Array.from(atob(value.replace(/-/g, '+').replace(/_/g, '/')), (ch) => ch.charCodeAt(0))
      const encode = (value) =>
        value
          ? btoa(String.fromCharCode(...new Uint8Array(value)))
              .replace(/\+/g, '-')
              .replace(/\//g, '_')
              .replace(/=+$/, '')
          : null
      const publicKey = options.publicKey
      publicKey.challenge = decode(publicKey.challenge)
      publicKey.allowCredentials = publicKey.allowCredentials?.map((key) => ({
        ...key,
        id: decode(key.id),
      }))
      const key = await navigator.credentials.get({ publicKey })
      return {
        id: key.id,
        rawId: encode(key.rawId),
        type: key.type,
        response: {
          clientDataJSON: encode(key.response.clientDataJSON),
          authenticatorData: encode(key.response.authenticatorData),
          signature: encode(key.response.signature),
          userHandle: encode(key.response.userHandle),
        },
        clientExtensionResults: key.getClientExtensionResults(),
      }
    }, options)
  }
  await request('logout')
  await page.goto(origin + '/login')
  await page.getByRole('heading', { name: '登录', exact: true }).waitFor()
  const options1 = await request('passkeys/login/begin')
  assert.equal(options1.body.publicKey.userVerification, 'required')
  const signed = await assertion(options1.body)
  assert.deepEqual(
    (
      await Promise.all([
        request('passkeys/login/finish', signed),
        request('passkeys/login/finish', signed),
      ])
    )
      .map((result) => result.status)
      .sort(),
    [200, 400],
  )
  assert.equal((await request('passkeys/login/finish', signed)).status, 400)
  checked('signature verification and atomic challenge replay rejection')
  const nativeKeys = await cdp.send('WebAuthn.getCredentials', { authenticatorId })
  for (const credential of nativeKeys.credentials) {
    await cdp.send('WebAuthn.removeCredential', {
      authenticatorId,
      credentialId: credential.credentialId,
    })
    await cdp.send('WebAuthn.addCredential', {
      authenticatorId,
      credential: { ...credential, signCount: 0 },
    })
  }
  await request('logout')
  const syncOptions = await request('passkeys/login/begin')
  assert.equal(
    (await request('passkeys/login/finish', await assertion(syncOptions.body))).status,
    200,
  )
  checked('genuine non-increasing signature counter does not override valid UV/signature')

  await request('logout')
  const expires = await request('passkeys/login/begin')
  const expiredSigned = await assertion(expires.body)
  sql(
    "UPDATE auth_flows SET expires_at=clock_timestamp()-interval '1 second' WHERE purpose='passkey_login'",
  )
  assert.equal((await request('passkeys/login/finish', expiredSigned)).status, 400)
  const mismatch = await request('passkeys/login/begin')
  const mismatchSigned = await assertion(mismatch.body)
  const client = JSON.parse(
    Buffer.from(mismatchSigned.response.clientDataJSON, 'base64url').toString(),
  )
  client.origin = 'https://wrong.example'
  mismatchSigned.response.clientDataJSON = Buffer.from(JSON.stringify(client)).toString('base64url')
  assert.equal((await request('passkeys/login/finish', mismatchSigned)).status, 400)
  const wrongRP = await request('passkeys/login/begin')
  const wrongRPSigned = await assertion(wrongRP.body)
  const authData = Buffer.from(wrongRPSigned.response.authenticatorData, 'base64url')
  authData[0] ^= 1
  wrongRPSigned.response.authenticatorData = authData.toString('base64url')
  assert.equal((await request('passkeys/login/finish', wrongRPSigned)).status, 400)
  const missingUV = await request('passkeys/login/begin')
  // Ask the authenticator for a genuinely signed assertion without UV while the
  // server's stored ceremony still requires it; do not alter production options.
  missingUV.body.publicKey.userVerification = 'discouraged'
  await cdp.send('WebAuthn.setUserVerified', { authenticatorId, isUserVerified: false })
  const noUVSigned = await assertion(missingUV.body)
  assert.equal((await request('passkeys/login/finish', noUVSigned)).status, 400)
  await cdp.send('WebAuthn.setUserVerified', { authenticatorId, isUserVerified: true })
  checked('expired challenge, wrong Origin/RP and missing UV rejected')
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: false })
  const loginPrompt = page.waitForResponse(response => response.url().endsWith('/passkeys/login/begin'))
  await login()
  assert.equal((await loginPrompt).status(), 200)
  await mfaDialog.getByRole('status').waitFor()
  assert.equal(await page.getByRole('textbox', { name: 'TOTP 验证码' }).count(), 0)
  await page.screenshot({ path: join(evidence, 'second-factor-desktop.png'), fullPage: true, animations: 'disabled' })
  await captureVerification('second-factor-component')
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: join(evidence, 'second-factor-mobile.png'), fullPage: true, animations: 'disabled' })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await mfaDialog.getByRole('button', { name: '使用验证码', exact: true }).click()
  await page.waitForFunction(() => document.activeElement?.getAttribute('autocomplete') === 'one-time-code')
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: true })
  await mfaDialog.getByRole('button', { name: '使用 Passkey 验证', exact: true }).click()
  await page.waitForURL('**/assets')
  await request('logout')
  await login()
  await page.waitForURL('**/assets')
  checked('password sign-in automatically requests the enrolled Passkey, with a focused TOTP fallback')
  await enterSecurity()
  await page.getByRole('button', { name: '修改密码', exact: true }).click()
  const passwordForm = page.getByRole('dialog', { name: '修改密码', exact: true })
  assert.equal(await passwordForm.locator('[autocomplete="one-time-code"]').count(), 0)
  await passwordForm.screenshot({ path: join(evidence, 'password-component.png') })
  const previousPassword = password
  const newPassword = randomBytes(24).toString('base64url')
  await passwordForm.getByLabel('当前密码', { exact: true }).fill('incorrect-current-password')
  await passwordForm.getByLabel('新密码', { exact: true }).fill(newPassword)
  await passwordForm.getByLabel('确认新密码', { exact: true }).fill(newPassword)
  const change = passwordForm.getByRole('button', { name: '修改并重新登录', exact: true })
  await change.click()
  await passwordForm.getByRole('alert').waitFor()
  assert.equal(await mfaDialog.count(), 0)
  await passwordForm.getByLabel('当前密码', { exact: true }).fill(previousPassword)
  const passwordMFA = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/finish'))
  await change.click()
  assert.equal((await passwordMFA).status(), 200)
  await page.waitForURL('**/login**')
  password = newPassword
  assert.equal(
    (await request('login', { username: 'browser-user', password: previousPassword })).status,
    401,
  )
  assert.equal(sql(`SELECT count(*) FROM account_passkeys WHERE user_id=${userID}`), '2')
  sql('DELETE FROM auth_rate_limits') // Begin the independent lost-authenticator case.
  await directLogin()
  checked('password change checks the current password and a fresh Passkey despite a recent MFA login')

  await enterSecurity()
  await page.getByRole('button', { name: '吊销', exact: true }).first().click()
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: false })
  await page.getByRole('dialog', { name: '吊销 Passkey' }).getByRole('button', { name: '确认', exact: true }).click()
  await mfaDialog.getByRole('button', { name: '使用验证码', exact: true }).click()
  const revokeCode = freshOTP(secret, userID)
  const codeInput = mfaDialog.getByLabel('TOTP 验证码', { exact: true })
  const confirmCode = mfaDialog.getByRole('button', { name: '确认', exact: true })
  const wrongCode = ['000000', '111111', '222222', '333333'].find(value =>
    ![-30000, 0, 30000].some(offset => value === totp(secret, Date.now() + offset)))
  await codeInput.fill(wrongCode)
  await confirmCode.click()
  await mfaDialog.getByRole('alert').waitFor()
  assert.equal(sql(`SELECT count(*) FROM account_passkeys WHERE user_id=${userID}`), '2')
  await codeInput.fill(revokeCode)
  await confirmCode.click()
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: true })
  await page.waitForURL('**/login**')
  assert.equal(sql(`SELECT count(*) FROM account_passkeys WHERE user_id=${userID}`), '1')
  checked('lost Passkey can be revoked with fresh TOTP; invalid code keeps the dialog open and keys intact')
  // Give password reset its own administrator so its real factor attempts
  // are independent of the login-configuration and MFA-recovery cases.
  const operatorName = 'reset-operator'
  const initialOperatorPassword = 'browser-reset-operator-password'
  assert.equal((await request('login', { username: 'admin', password: adminPassword })).status, 200)
  const createdOperator = await page.request.post(origin + '/api/users', {
    headers: { Origin: origin }, data: { username: operatorName, role: 'admin', password: initialOperatorPassword },
  })
  assert.equal(createdOperator.status(), 201)
  const operatorID = (await createdOperator.json()).id
  assert.equal((await request('login', { username: operatorName, password: initialOperatorPassword })).status, 200)
  await page.goto(origin + '/users')
  await page.getByRole('button', { name: operatorName + ' 更多操作', exact: true }).click()
  await page.getByRole('menu').waitFor()
  assert.equal(await page.getByRole('menuitem', { name: '重置验证因素', exact: true }).count(), 0)
  assert.equal(await page.getByRole('menuitem', { name: '重置密码', exact: true }).count(), 0)
  await page.getByRole('menuitem', { name: '修改密码', exact: true }).click()
  const ownChange = page.getByRole('dialog', { name: '修改密码', exact: true })
  await ownChange.getByLabel('当前密码', { exact: true }).waitFor()
  await page.screenshot({ path: join(evidence, 'user-list-own-password.png'), fullPage: true, animations: 'disabled' })
  await page.locator('.el-dialog:visible').screenshot({ path: join(evidence, 'user-list-own-password-form.png'), animations: 'disabled' })
  await ownChange.getByLabel('当前密码', { exact: true }).fill('incorrect-current-password')
  const nextAdminPassword = 'browser-admin-changed-password'
  await ownChange.getByLabel('新密码', { exact: true }).fill(nextAdminPassword)
  await ownChange.getByLabel('确认新密码', { exact: true }).fill(nextAdminPassword)
  const changeOwn = ownChange.getByRole('button', { name: '修改并重新登录' })
  await changeOwn.click()
  await ownChange.getByText('当前密码不正确', { exact: true }).waitFor()
  await ownChange.getByLabel('当前密码', { exact: true }).fill(initialOperatorPassword)
  await changeOwn.click()
  await page.waitForURL('**/login**')
  assert.equal((await request('login', { username: operatorName, password: nextAdminPassword })).status, 200)
  await page.goto(origin + '/users')
  checked('administrator changes own password from Users through the current-password form and signs in again')

  const resetPasswordForm = page.getByRole('dialog', { name: '重置密码', exact: true })
  const resetDraft = resetPasswordForm.locator('input[autocomplete="new-password"]')
  const saveReset = resetPasswordForm.getByRole('button', { name: '保存', exact: true })
  async function enterPasswordReset(replacement) {
    await page.getByRole('button', { name: 'browser-user 更多操作', exact: true }).click()
    await page.getByRole('menuitem', { name: '重置密码', exact: true }).click()
    await resetDraft.fill(replacement)
  }
  const passwordOnlyReset = 'browser-target-reset-with-admin-password'
  await enterPasswordReset(passwordOnlyReset)
  await saveReset.click()
  await passwordDialog.getByLabel('当前密码', { exact: true }).fill(password)
  await passwordDialog.getByRole('button', { name: '确认', exact: true }).click()
  await passwordDialog.getByRole('alert').waitFor()
  await passwordDialog.getByLabel('当前密码', { exact: true }).fill(nextAdminPassword)
  await passwordDialog.getByRole('button', { name: '确认', exact: true }).click()
  await resetPasswordForm.waitFor({ state: 'hidden' })
  password = passwordOnlyReset
  assert.equal(sql(`SELECT totp_secret IS NOT NULL FROM users WHERE id=${userID}`), 't')
  checked('administrator without MFA confirms with their own password and preserves target MFA')

  const setupOperator = await request('security/totp/begin', { password: nextAdminPassword })
  assert.equal(setupOperator.status, 200)
  const operatorSecret = setupOperator.body.secret
  assert.equal((await request('security/totp/finish', { otp: totp(operatorSecret) })).status, 200)
  async function signInOperator() {
    assert.equal((await request('login', { username: operatorName, password: nextAdminPassword })).status, 200)
    assert.equal((await request('totp/login', { otp: freshOTP(operatorSecret, operatorID) })).status, 200)
  }
  await signInOperator()
  const registerOperator = await request('security/passkeys/begin', {
    name: 'reset-operator-passkey', otp: freshOTP(operatorSecret, operatorID),
  })
  assert.equal(registerOperator.status, 200)
  assert.equal((await request('security/passkeys/finish', await creation(registerOperator.body))).status, 200)
  await signInOperator()
  await page.goto(origin + '/users')
  const totpReset = 'browser-target-reset-with-admin-totp'
  await enterPasswordReset(totpReset)
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: false })
  const resetPrompt = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/begin'))
  await saveReset.click()
  assert.equal((await resetPrompt).status(), 200)
  await mfaDialog.getByRole('status').waitFor()
  await page.screenshot({ path: join(evidence, 'user-list-reset-passkey.png'), fullPage: true, animations: 'disabled' })
  await captureVerification('user-list-reset-passkey-dialog')
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: join(evidence, 'user-list-reset-mobile.png'), fullPage: true, animations: 'disabled' })
  await captureVerification('user-list-reset-mobile-dialog')
  await page.keyboard.press('Escape')
  await mfaDialog.waitFor({ state: 'hidden' })
  assert.equal(await resetDraft.inputValue(), totpReset)
  await saveReset.click()
  await mfaDialog.getByRole('button', { name: '使用验证码', exact: true }).click()
  await mfaDialog.getByLabel('TOTP 验证码', { exact: true }).fill(freshOTP(operatorSecret, operatorID))
  await mfaDialog.getByRole('button', { name: '确认', exact: true }).click()
  await resetPasswordForm.waitFor({ state: 'hidden' })
  await setAccountLanguage(operatorID, 'en-US')
  await page.getByRole('button', { name: 'More actions for browser-user', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Reset password', exact: true }).click()
  const englishReset = page.getByRole('dialog', { name: 'Reset password', exact: true })
  const passkeyReset = 'browser-target-reset-with-admin-passkey'
  await englishReset.locator('input[autocomplete="new-password"]').fill(passkeyReset)
  const englishSave = englishReset.getByRole('button', { name: 'Save', exact: true })
  await englishSave.click()
  const englishVerification = page.getByRole('dialog', { name: 'Two-step verification', exact: true })
  await englishVerification.getByRole('button', { name: 'Use a verification code', exact: true }).waitFor()
  await captureVerification('user-list-reset-en-mobile-dialog')
  await page.screenshot({ path: join(evidence, 'user-list-reset-en-mobile.png'), animations: 'disabled' })
  await page.keyboard.press('Escape')
  await englishVerification.waitFor({ state: 'hidden' })
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: true })
  const resetVerified = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/finish'))
  await englishSave.click()
  assert.equal((await resetVerified).status(), 200)
  await englishReset.waitFor({ state: 'hidden' })
  await page.setViewportSize({ width: 1440, height: 1000 })
  password = passkeyReset
  checked('each reset challenges even after fresh MFA, preserves a cancelled draft and accepts TOTP fallback or a virtual passkey')
  await setAccountLanguage(operatorID, 'zh-CN')
  assert.equal((await request('logout')).status, 200)
  await page.goto(origin + '/login')

  sql('DELETE FROM auth_rate_limits') // Start independent account-confusion/race cases.
  // Separate account and authenticator: a valid signature for B must never
  // complete A's password-verified second-factor flow.
  const second = spawnSync(
    process.env.OPSCAIRN_SECURITY_BINARY,
    ['user', 'add', '--name', 'browser-other', '--config', config, '--env', ''],
    { env: panelEnv, encoding: 'utf8' },
  )
  assert.equal(second.status, 0)
  const secondPassword = second.stdout.match(/）：([^\r\n]+)/)?.[1]?.trim()
  const secondID = sql("SELECT id FROM users WHERE username='browser-other'")
  assert.equal(
    (await request('login', { username: 'browser-other', password: secondPassword })).status,
    200,
  )
  const secondSetup = await request('security/totp/begin', { password: secondPassword })
  assert.equal(secondSetup.status, 200)
  const secondSecret = secondSetup.body.secret
  assert.equal((await request('security/totp/finish', { otp: totp(secondSecret) })).status, 200)
  await request('login', { username: 'browser-other', password: secondPassword })
  assert.equal((await request('totp/login', { otp: freshOTP(secondSecret, secondID) })).status, 200)
  await cdp.send('WebAuthn.removeVirtualAuthenticator', { authenticatorId })
  ;({ authenticatorId } = await cdp.send('WebAuthn.addVirtualAuthenticator', {
    options: {
      protocol: 'ctap2',
      transport: 'internal',
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  }))
  async function creation(options) {
    return page.evaluate(async (options) => {
      const decode = (value) =>
        Uint8Array.from(atob(value.replace(/-/g, '+').replace(/_/g, '/')), (ch) => ch.charCodeAt(0))
      const encode = (value) =>
        btoa(String.fromCharCode(...new Uint8Array(value)))
          .replace(/\+/g, '-')
          .replace(/\//g, '_')
          .replace(/=+$/, '')
      const publicKey = options.publicKey
      publicKey.challenge = decode(publicKey.challenge)
      publicKey.user.id = decode(publicKey.user.id)
      publicKey.excludeCredentials = publicKey.excludeCredentials?.map((key) => ({
        ...key,
        id: decode(key.id),
      }))
      const key = await navigator.credentials.create({ publicKey })
      return {
        id: key.id,
        rawId: encode(key.rawId),
        type: key.type,
        response: {
          clientDataJSON: encode(key.response.clientDataJSON),
          attestationObject: encode(key.response.attestationObject),
          transports: key.response.getTransports(),
        },
        clientExtensionResults: key.getClientExtensionResults(),
      }
    }, options)
  }
  const secondBegin = await request('security/passkeys/begin', {
    name: 'other-account',
    otp: freshOTP(secondSecret, secondID),
  })
  assert.equal(secondBegin.status, 200)
  const secondCredential = await creation(secondBegin.body)
  assert.equal((await request('security/passkeys/finish', secondCredential)).status, 200)
  await request('login', { username: 'browser-user', password })
  const confused = await request('passkeys/login/begin')
  assert.equal(confused.status, 200)
  confused.body.publicKey.allowCredentials = [{ type: 'public-key', id: secondCredential.rawId }]
  const wrongAccountSignature = await assertion(confused.body)
  assert.equal((await request('passkeys/login/finish', wrongAccountSignature)).status, 400)
  assert.equal((await request('pending', undefined, 'GET')).body.pending, true)
  assert.equal((await request('totp/login', { otp: freshOTP(secret, userID) })).body.id, userID)
  await request('logout')
  checked('a rejected assertion leaves the valid primary login available for TOTP')
  // Complete a browser-signed registration concurrently with TOTP shutdown.
  // Both requests pass normal protocol validation; the account row lock must
  // make one fail without leaving a credential after TOTP is disabled.
  await request('login', { username: 'browser-other', password: secondPassword })
  assert.equal((await request('totp/login', { otp: freshOTP(secondSecret, secondID) })).status, 200)
  assert.equal(
    (
      await request(`security/passkeys/${secondCredential.id}/delete`, {
        otp: freshOTP(secondSecret, secondID),
      })
    ).status,
    200,
  )
  await request('login', { username: 'browser-other', password: secondPassword })
  await request('totp/login', { otp: freshOTP(secondSecret, secondID) })
  await cdp.send('WebAuthn.clearCredentials', { authenticatorId })
  const raceBegin = await request('security/passkeys/begin', {
    name: 'race-device',
    otp: freshOTP(secondSecret, secondID),
  })
  const raceCredential = await creation(raceBegin.body)
  const raceOTP = freshOTP(secondSecret, secondID)
  const race = await Promise.all([
    request('security/passkeys/finish', raceCredential),
    request('security/totp/disable', { otp: raceOTP }),
  ])
  assert.equal(race.filter((response) => response.status === 200).length, 1)
  assert.equal(
    sql(
      `SELECT NOT(totp_secret IS NULL AND EXISTS(SELECT 1 FROM account_passkeys WHERE user_id=${secondID})) FROM users WHERE id=${secondID}`,
    ),
    't',
  )
  checked('valid registration and TOTP shutdown race preserves factor invariant')
  await request('cancel')
  assert.equal((await request('login', { username: 'admin', password: adminPassword })).status, 200)
  await page.goto(origin + '/settings/authentication')
  await page.getByRole('region', { name: '登录认证配置', exact: true }).waitFor()
  const rpIDInput = page.locator('.authentication-settings').getByLabel('Passkey RP ID')
  await rpIDInput.waitFor()
  assert.equal(await rpIDInput.inputValue(), 'localhost')
  assert.equal(await rpIDInput.isEditable(), true)
  const directory = page.getByRole('navigation', { name: '设置分类' })
  const contents = page.getByRole('region', { name: '设置内容' })
  const chapterAtTop = (path) => page.waitForFunction((path) => {
    const chapter = document.getElementById('settings-' + path)
    return chapter && Math.abs(chapter.parentElement.scrollTop - chapter.offsetTop) <= 2
  }, path)
  await chapterAtTop('authentication')
  // Step real DOM animation frames in a separate clock so a busy runner cannot skip the settling phase.
  const motion = await browser.newPage({
    storageState: await context.storageState(), ignoreHTTPSErrors: true, viewport: page.viewportSize(),
  })
  await motion.clock.install({ time: new Date(0) })
  await motion.clock.pauseAt(new Date(60000))
  await motion.goto(page.url())
  const target = motion.getByRole('navigation', { name: '设置分类' }).getByRole('link', { name: '终端设置' })
  await motion.locator('#settings-terminal form').waitFor()
  const tail = await target.evaluateHandle(link => {
    const chapter = document.getElementById('settings-terminal')
    const pane = chapter.parentElement
    const marker = link.closest('nav').querySelector('.directory-indicator')
    const samples = []
    function sample(time) {
      const remaining = Math.abs(chapter.offsetTop - pane.scrollTop)
      const markerTop = new DOMMatrixReadOnly(getComputedStyle(marker).transform).m42
      if (Math.abs(markerTop - link.offsetTop) <= 0.1) {
        const form = chapter.querySelector('form').getBoundingClientRect()
        const view = pane.getBoundingClientRect()
        const visible = Math.min(form.bottom, view.bottom) - Math.max(form.top, view.top)
        samples.push({ time, remaining, visible })
      }
      if (remaining > 1) requestAnimationFrame(sample)
    }
    link.click()
    requestAnimationFrame(sample)
    return samples
  })
  await motion.clock.runFor(2000)
  const samples = await tail.jsonValue()
  await motion.close()
  const first = samples[0]
  const mid = samples[Math.floor(samples.length / 2)]
  const last = samples.at(-1)
  assert.ok(first?.visible > 8 && first.remaining > 3, 'target form is visible when the marker lands')
  assert.ok(mid.remaining > 1 && mid.remaining < first.remaining && last.remaining <= 1,
    'document continues towards the chapter after the marker arrives')
  assert.ok((first.remaining - mid.remaining) / (mid.time - first.time)
    > (mid.remaining - last.remaining) / (last.time - mid.time), 'remaining motion decelerates')
  await directory.getByRole('link', { name: '终端设置' }).click()
  await chapterAtTop('terminal')
  // Wheel back to the first chapter and check that the outline follows without remounting the document.
  const terminalForm = await contents.locator('.terminal-settings').elementHandle()
  await contents.hover()
  await page.mouse.wheel(0, -10000)
  await directory.locator('a[aria-current="location"]').filter({ hasText: '账号安全' }).waitFor()
  await page.waitForURL('**/settings/security')
  assert.ok(await terminalForm.evaluate(node => node.isConnected))
  await terminalForm.dispose()
  await directory.getByRole('link', { name: '登录认证配置' }).click()
  await chapterAtTop('authentication')
  checked('settings deep links, directory jumps and wheel scrolling share one mounted document')
  await page.screenshot({
    path: join(evidence, 'authentication-settings-desktop.png'),
    fullPage: true,
  })
  await page
    .locator('.authentication-settings')
    .screenshot({ path: join(evidence, 'authentication-settings-component.png') })
  await cdp.send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 2,
    mobile: false,
  })
  await page
    .locator('.authentication-settings')
    .screenshot({ path: join(evidence, 'authentication-settings-2x.png') })
  await cdp.send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: false,
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({
    path: join(evidence, 'authentication-settings-mobile.png'),
    fullPage: true,
  })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(origin + '/users')
  const adminActions = page.getByRole('button', { name: 'admin 更多操作', exact: true })
  await adminActions.click()
  await page.getByRole('menu').waitFor()
  assert.equal(await page.getByRole('menuitem', { name: '重置验证因素', exact: true }).count(), 0)
  await page.keyboard.press('Escape')
  async function openReset(tab) {
    await tab.getByRole('button', { name: 'browser-user 更多操作', exact: true }).click()
    await tab.getByRole('menuitem', { name: '重置验证因素', exact: true }).click()
  }
  await openReset(page)
  await page.screenshot({ path: join(evidence, 'admin-reset-desktop.png'), fullPage: true })
  await page
    .locator('.el-dialog:visible')
    .screenshot({ path: join(evidence, 'admin-reset-component.png') })
  await cdp.send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 2,
    mobile: false,
  })
  await page
    .locator('.el-dialog:visible')
    .screenshot({ path: join(evidence, 'admin-reset-2x.png') })
  await cdp.send('Emulation.setDeviceMetricsOverride', {
    width: 1440,
    height: 1000,
    deviceScaleFactor: 1,
    mobile: false,
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: join(evidence, 'admin-reset-mobile.png'), fullPage: true })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.getByRole('button', { name: '重置', exact: true }).click()
  async function confirmPassword() {
    await passwordDialog.getByLabel('当前密码', { exact: true }).fill(adminPassword)
    const verified = page.waitForResponse(response => response.url().endsWith('/step-up/verify'))
    await passwordDialog.getByRole('button', { name: '确认', exact: true }).click()
    const response = await verified
    assert.equal(response.status(), 200, 'administrator current-password verification')
  }
  await page.waitForFunction(() => document.activeElement?.getAttribute('autocomplete') === 'current-password')
  assert.equal(await passwordDialog.getByRole('button', { name: '使用验证码' }).count(), 0)
  const lockIcon = await captureVerification('admin-step-up-password')
  await passwordDialog.getByLabel('当前密码', { exact: true }).fill('incorrect-test-password')
  await passwordDialog.getByRole('button', { name: '确认', exact: true }).click()
  await passwordDialog.getByRole('alert').waitFor()
  await confirmPassword()
  await page.getByRole('dialog', { name: '重置验证因素' }).waitFor({ state: 'hidden' })
  assert.equal(
    sql(
      `SELECT totp_secret IS NULL AND NOT EXISTS(SELECT 1 FROM account_passkeys WHERE user_id=${userID}) FROM users WHERE id=${userID}`,
    ),
    't',
  )
  checked('administrator settings and ordinary-user MFA reset UI')
  // CLI exact administrator recovery and cancelled confirmation on real DB.
  const adminID = sql("SELECT id FROM users WHERE username='admin'")
  const adminSetup = await request('security/totp/begin', { password: adminPassword })
  assert.equal(adminSetup.status, 200)
  const adminSecret = adminSetup.body.secret
  assert.equal((await request('security/totp/finish', { otp: totp(adminSecret) })).status, 200)
  await request('login', { username: 'admin', password: adminPassword })
  await request('totp/login', { otp: freshOTP(adminSecret, adminID) })
  const activeAdmin = `FROM sessions WHERE user_id=${adminID} AND revoked_at IS NULL`
  const expireAdmin = () => sql(`UPDATE sessions SET strong_auth_at=clock_timestamp()-interval '15 minutes' WHERE user_id=${adminID} AND revoked_at IS NULL`)
  const configSection = page.getByRole('region', { name: '登录认证配置', exact: true })
  const clientID = configSection.getByLabel('Client ID', { exact: true })
  const saveConfig = configSection.getByRole('button', { name: '保存', exact: true })
  expireAdmin()
  await page.goto(origin + '/settings/authentication')
  await clientID.fill('totp-only-draft')
  await saveConfig.click()
  await page.waitForFunction(() => document.activeElement?.getAttribute('autocomplete') === 'one-time-code')
  assert.equal(await mfaDialog.getByRole('button', { name: '使用 Passkey 验证' }).count(), 0)
  const phoneIcon = await captureVerification('admin-step-up-totp-only')
  await page.keyboard.press('Escape')
  await mfaDialog.waitFor({ state: 'hidden' })
  assert.equal(await clientID.inputValue(), 'totp-only-draft')
  await cdp.send('WebAuthn.clearCredentials', { authenticatorId })
  const adminBegin = await request('security/passkeys/begin', {
    name: 'admin-emergency-fixture',
    otp: freshOTP(adminSecret, adminID),
  })
  assert.equal(
    (await request('security/passkeys/finish', await creation(adminBegin.body))).status,
    200,
  )
  await page.goto(origin + '/login')
  await page.getByRole('button', { name: '使用 Passkey 登录', exact: true }).click()
  await page.waitForURL('**/assets')
  assert.equal(sql(`SELECT strong_auth_method ${activeAdmin}`), 'passkey')
  expireAdmin()
  await page.goto(origin + '/settings/authentication')
  assert.equal(await configSection.locator('[autocomplete="one-time-code"], [autocomplete="current-password"]').count(), 0)
  await clientID.fill('admin-step-up')
  await page.screenshot({ path: join(evidence, 'admin-before-save.png'), fullPage: true, animations: 'disabled' })
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: false })
  const automaticPrompt = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/begin'))
  await saveConfig.click()
  assert.equal((await automaticPrompt).status(), 200)
  await mfaDialog.getByRole('status').waitFor()
  await page.screenshot({ path: join(evidence, 'admin-step-up-page.png'), fullPage: true, animations: 'disabled' })
  const keyIcon = await captureVerification('admin-step-up-dialog')
  assert.equal(new Set([keyIcon, phoneIcon, lockIcon]).size, 3)
  await page.setViewportSize({ width: 390, height: 844 })
  await captureVerification('admin-step-up-mobile')
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.keyboard.press('Escape')
  await mfaDialog.waitFor({ state: 'hidden' })
  assert.equal(await clientID.inputValue(), 'admin-step-up')
  assert.equal((await request('security/login-settings', null, 'GET')).body.github.client_id, 'isolated-env-client')
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: true })
  const sessionBefore = sql(`SELECT id ${activeAdmin}`)
  await saveConfig.click()
  await configSection.getByText('已保存', { exact: true }).waitFor()
  assert.equal(sql(`SELECT id ${activeAdmin}`), sessionBefore)
  checked('one Save automatically opens Passkey and saves; TOTP-only and password-only dialogs focus their own fields and show distinct icons')
  const stamp = sql(`SELECT strong_auth_at ${activeAdmin}`)
  const nextTab = await context.newPage()
  await nextTab.goto(origin + '/users')
  await openReset(nextTab)
  const resetDialog = nextTab.getByRole('dialog', { name: '重置验证因素' })
  const version = sql(`SELECT security_version FROM users WHERE id=${userID}`)
  await resetDialog.getByRole('button', { name: '重置', exact: true }).click()
  await resetDialog.waitFor({ state: 'hidden' })
  assert.equal(sql(`SELECT security_version FROM users WHERE id=${userID}`), String(BigInt(version) + 1n))
  assert.equal(sql(`SELECT strong_auth_at ${activeAdmin}`), stamp)
  await nextTab.close()
  checked('expired admin session verifies with Passkey, then shares the fixed window with a second tab')

  expireAdmin()
  await clientID.fill('isolated-env-client')
  // Simulate dismissing the system chooser once. The subsequent retry uses
  // Chromium's native authenticator and can be cancelled by switching to TOTP.
  await page.evaluate(() => {
    Object.defineProperty(navigator.credentials, 'get', {
      configurable: true,
      value() {
        delete navigator.credentials.get
        return Promise.reject(new DOMException('Cancelled', 'NotAllowedError'))
      },
    })
  })
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: false })
  await saveConfig.click()
  await mfaDialog.getByRole('alert').waitFor()
  assert.equal((await request('security/login-settings', null, 'GET')).body.github.client_id, 'admin-step-up')
  const begun = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/begin'))
  await mfaDialog.getByRole('button', { name: '重试', exact: true }).click()
  assert.equal((await begun).status(), 200)
  await mfaDialog.getByRole('button', { name: '使用验证码', exact: true }).click()
  await page.waitForFunction(() => document.activeElement?.getAttribute('autocomplete') === 'one-time-code')
  assert.equal(await captureVerification('admin-step-up-totp'), phoneIcon)
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: true })
  assert.equal(await clientID.inputValue(), 'isolated-env-client')
  assert.equal((await request('security/login-settings', null, 'GET')).body.github.client_id, 'admin-step-up')
  await mfaDialog.getByLabel('TOTP 验证码', { exact: true }).fill(totp(adminSecret, Date.now() + 30000))
  await mfaDialog.getByRole('button', { name: '确认', exact: true }).click()
  await configSection.getByText('已保存', { exact: true }).waitFor()
  assert.equal(sql(`SELECT strong_auth_method ${activeAdmin}`), 'totp')
  assert.equal((await request('security/login-settings', null, 'GET')).body.github.client_id, 'isolated-env-client')
  checked('chooser dismissal leaves the draft intact; explicit retry and switching to TOTP save the original settings')

  await setAccountLanguage(adminID, 'en-US')
  await page.setViewportSize({ width: 390, height: 844 })
  expireAdmin()
  const englishSettings = page.getByRole('region', { name: 'Sign-in authentication configuration' })
  await englishSettings.getByLabel('Client ID', { exact: true }).fill('english-draft')
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: false })
  const mobilePrompt = page.waitForResponse(response => response.url().endsWith('/step-up/passkey/begin'))
  await englishSettings.getByRole('button', { name: 'Save', exact: true }).click()
  assert.equal((await mobilePrompt).status(), 200)
  await personalDialog.getByRole('status').waitFor()
  await captureVerification('admin-passkey-en-component')
  await page.screenshot({ path: join(evidence, 'admin-passkey-en-mobile.png'), fullPage: true, animations: 'disabled' })
  await page.keyboard.press('Escape')
  await personalDialog.waitFor({ state: 'hidden' })
  await cdp.send('WebAuthn.setAutomaticPresenceSimulation', { authenticatorId, enabled: true })
  await setAccountLanguage(adminID, 'zh-CN')
  await page.setViewportSize({ width: 1440, height: 1000 })
  checked('English mobile administrator uses the same dialog; cancelling preserves the saved settings')

  const stepUpPath = 'security/step-up/passkey/'
  async function signedStepUp() {
    const start = await request(stepUpPath + 'begin')
    assert.equal(start.status, 200)
    const signature = await assertion(start.body.options)
    return () => request(stepUpPath + 'finish', signature, 'POST', { 'X-OpsCairn-Flow': start.body.flow })
  }
  const firstSessionFinish = await signedStepUp()
  const independentLogin = await request('passkeys/login/begin')
  assert.equal((await request('passkeys/login/finish', await assertion(independentLogin.body))).status, 200)
  assert.equal(sql(`SELECT count(*) ${activeAdmin}`), '2')
  assert.equal((await firstSessionFinish()).status, 400)
  const secondSessionFinish = await signedStepUp()
  assert.equal((await secondSessionFinish()).status, 200)
  assert.equal((await secondSessionFinish()).status, 400)
  checked('Passkey step-up is bound to its live login session and each challenge is single use')
  const beforeVersion = sql(`SELECT security_version FROM users WHERE id=${adminID}`)
  const rejected = spawnSync(
    process.env.OPSCAIRN_SECURITY_BINARY,
    ['auth', 'reset-mfa', '--user-id', adminID, '--config', config, '--env', ''],
    { env: panelEnv, input: 'incorrect\n', encoding: 'utf8' },
  )
  assert.notEqual(rejected.status, 0)
  assert.equal(sql(`SELECT security_version FROM users WHERE id=${adminID}`), beforeVersion)
  const accepted = spawnSync(
    process.env.OPSCAIRN_SECURITY_BINARY,
    ['auth', 'reset-mfa', '--username', 'admin', '--config', config, '--env', ''],
    { env: panelEnv, input: 'admin\n', encoding: 'utf8' },
  )
  assert.equal(accepted.status, 0)
  assert.equal(accepted.stdout.includes(`目标 ID: ${adminID}`), true)
  assert.equal(accepted.stdout.includes('管理员: true'), true)
  assert.notEqual(sql(`SELECT security_version FROM users WHERE id=${adminID}`), beforeVersion)
  assert.equal(
    sql(
      `SELECT totp_secret IS NULL AND NOT EXISTS(SELECT 1 FROM account_passkeys WHERE user_id=${adminID}) FROM users WHERE id=${adminID}`,
    ),
    't',
  )
  checked('real CLI exact admin selection, enrolled-factor reset and rejected confirmation')
  await page.evaluate(async () => {
    await fetch(
      '/api/auth/github/callback?code=fixture-sensitive-code&state=fixture-sensitive-state',
    )
  })
  assert.equal(panelOutput.includes('fixture-sensitive-code'), false)
  assert.equal(panelOutput.includes('fixture-sensitive-state'), false)
  checked('OAuth callback parameters excluded from Panel access logs')
  const nonAdmin = await browser.newContext({ ignoreHTTPSErrors: true })
  try {
    const member = await nonAdmin.newPage()
    await member.goto(origin + '/login')
    await member.evaluate(async ({ username, password }) => fetch('/api/auth/login', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username, password }),
    }), { username: 'browser-user', password })
    const attempts = await member.evaluate(async () => Promise.all(['GET', 'PUT'].map(async method => (await fetch('/api/auth/security/login-settings', {
      method, headers: { 'Content-Type': 'application/json' }, ...(method === 'PUT' ? { body: '{}' } : {}),
    })).status)))
    assert.deepEqual(attempts, [403, 403])
    // This member has no factors after the admin reset. The general verifier
    // is reachable, but cannot start a Passkey assertion without credentials.
    assert.equal((await member.request.post(origin + '/api/auth/security/step-up/passkey/begin', { headers: { Origin: origin } })).status(), 400)
  } finally {
    await nonAdmin.close()
  }
  await page.goto(origin + '/login')
  assert.equal((await request('login', { username: 'admin', password: adminPassword })).status, 200)
  await page.goto(origin + '/settings/authentication')
  const loginSettings = page.getByRole('region', { name: '登录认证配置' })
  const initialSettings = await request('security/login-settings', null, 'GET')
  assert.equal(initialSettings.body.passkey.rp_id, 'localhost')
  assert.equal(initialSettings.body.github.client_id, 'isolated-env-client')
  assert.equal(initialSettings.body.github_has_secret, true)
  assert.equal(JSON.stringify(initialSettings.body).includes(oauthSecret), false)
  const secretField = loginSettings.getByLabel('Client Secret', { exact: true })
  await secretField.waitFor()
  assert.equal(await secretField.inputValue(), '')
  await page.screenshot({ path: join(evidence, 'login-configuration-desktop.png'), fullPage: true })
  await loginSettings.screenshot({ path: join(evidence, 'login-configuration-desktop-component.png') })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.screenshot({ path: join(evidence, 'login-configuration-mobile.png'), fullPage: true })
  await loginSettings.screenshot({ path: join(evidence, 'login-configuration-mobile-component.png') })
  const saveSettings = loginSettings.getByRole('button', { name: '保存', exact: true })
  await saveSettings.scrollIntoViewIfNeeded()
  await page.screenshot({ path: join(evidence, 'login-configuration-mobile-save.png') })
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true)
  const replacementSecret = randomBytes(24).toString('hex')
  await secretField.fill(replacementSecret)
  await saveSettings.click()
  await confirmPassword()
  await loginSettings.getByText('已保存', { exact: true }).waitFor()
  const rotated = await request('security/login-settings', null, 'GET')
  assert.equal(rotated.body.version, String(BigInt(initialSettings.body.version) + 1n))
  assert.equal(rotated.body.github_has_secret, true)
  assert.equal(JSON.stringify(rotated.body).includes(replacementSecret), false)
  assert.equal(await secretField.inputValue(), '')
  for (const name of ['启用 Passkey', '启用 GitHub 登录']) {
    const control = loginSettings.getByRole('switch', { name, exact: true })
    await control.locator('..').locator('.el-switch__core').click()
    assert.equal(await control.getAttribute('aria-checked'), 'false')
  }
  for (const name of ['Passkey RP ID', '允许的 Origin', 'Client ID', '回调地址']) {
    await loginSettings.getByRole('textbox', { name, exact: true }).fill('')
  }
  await loginSettings.getByText('移除已保存的 Secret', { exact: true }).click()
  assert.equal(await loginSettings.getByRole('checkbox', { name: '移除已保存的 Secret' }).isChecked(), true)
  await saveSettings.click()
  await confirmPassword()
  await loginSettings.getByText('已保存', { exact: true }).waitFor()
  assert.deepEqual((await request('options', null, 'GET')).body, { passkey: false, github: false })
  for (let attempt = 0; attempt < 2; attempt++) {
    await stopPanel()
    startPanel(process.env.OPSCAIRN_SECURITY_BINARY)
    await ready()
    assert.deepEqual((await request('options', null, 'GET')).body, { passkey: false, github: false })
    const persisted = await request('security/login-settings', null, 'GET')
    assert.equal(persisted.body.version, String(BigInt(rotated.body.version) + 1n))
    assert.equal(persisted.body.passkey.rp_id, '')
    assert.equal(persisted.body.github_has_secret, false)
  }
  checked('admin save, member rejection, cleared secret and explicit disable survive two restarts')
  assert.deepEqual(consoleErrors, [])
  const audit = sql('SELECT detail::text FROM audit_logs')
  for (const secretValue of [
    secret,
    adminSecret,
    previousPassword,
    password,
    secondSecret,
    secondPassword,
    adminPassword,
    initialOperatorPassword,
    nextAdminPassword,
    operatorSecret,
    passwordOnlyReset,
    totpReset,
    oauthSecret,
    replacementSecret,
    panelEnv.CREDENTIALS_MASTER_KEY,
  ])
    assert.equal(audit.includes(secretValue), false, 'secret leaked to audit')
  await writeFile(
    join(evidence, 'results.json'),
    JSON.stringify(
      {
        results,
        origin: 'isolated HTTPS localhost',
        backend: 'actual Go Panel',
        database: `PostgreSQL ${sql('SHOW server_version')}`,
        authenticator: 'Chromium native virtual CTAP2; not physical hardware',
        github: 'separate isolated-provider Go tests',
        screenshotsContainSecrets: false,
      },
      null,
      2,
    ) + '\n',
  )
  console.log(`Browser acceptance passed: ${results.length} checks; screenshots in ${evidence}`)
} finally {
  await browser?.close()
  await vite?.close()
  await stopPanel()
  await rm(runtime, { recursive: true, force: true })
}
