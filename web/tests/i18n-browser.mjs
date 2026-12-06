import assert from 'node:assert/strict'
import { createHmac } from 'node:crypto'
import { mkdir, readFile } from 'node:fs/promises'
import { resolve } from 'node:path'

assert.equal(process.env.OPSCAIRN_I18N_ACCEPTANCE, '1', 'disposable acceptance opt-in required')
const runtime = JSON.parse(await readFile(process.env.OPSCAIRN_I18N_RUNTIME, 'utf8'))
const { origin } = runtime
assert.ok(['localhost', '127.0.0.1'].includes(new URL(origin).hostname), 'use an isolated loopback Panel')
const evidence = resolve(process.env.OPSCAIRN_I18N_EVIDENCE ?? 'work/i18n-evidence')
await mkdir(evidence, { recursive: true, mode: 0o700 })
const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const browser = await chromium.launch({
  executablePath: process.env.OPSCAIRN_CHROMIUM ?? '/usr/bin/chromium',
  headless: true,
  args: ['--no-sandbox'],
})
const messages = {
  'account.loginView.signIn': 'Fixture sign in',
  'account.loginView.username': 'Fixture account',
  'account.loginView.password': 'Fixture password',
  'account.usersView.username': 'Account label fixture',
  'account.usersView.grants': 'Grant label fixture',
  'account.usersView.actions': 'Action label fixture',
  'navigation.app.settings': 'Fixture settings',
}

const errors = []
async function pageFor({ mobile = false, fixture = false, locale = 'zh-CN', languages } = {}) {
  const context = await browser.newContext({
    locale,
    ignoreHTTPSErrors: true,
    viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 1000 },
    isMobile: mobile,
    hasTouch: mobile,
    deviceScaleFactor: mobile ? 2 : 1,
  })
  if (languages) await context.addInitScript(values => {
    Object.defineProperty(navigator, 'languages', { get: () => values })
  }, languages)
  if (fixture) {
    await context.route(/\/src\/i18n\/en-US\/index\.ts(?:\?|$)/, route => route.fulfill({
      contentType: 'application/javascript',
      body: 'export default ' + JSON.stringify(messages),
    }))
  }
  const page = await context.newPage()
  page.on('pageerror', error => errors.push(error.message))
  return page
}

const trigger = page => page.getByTestId('language-trigger')
const signIn = (page, fixture = false) => page.getByRole('button', { exact: true, name: fixture ? messages['account.loginView.signIn'] : '登录' })
const me = async page => {
  const response = await page.request.get(origin + '/api/auth/me')
  assert.equal(response.status(), 200)
  return response.json()
}
async function language(page, expected) {
  await page.waitForFunction(value => document.documentElement.lang === value, expected)
  const label = { 'en-US': 'English', 'zh-CN': '简体中文', 'zh-TW': '繁體中文', 'fr-FR': 'Français' }[expected]
  await trigger(page).getByText(label, { exact: true }).waitFor()
}
async function choose(page, label) {
  await trigger(page).click()
  await page.getByRole('menuitemradio', { name: label, exact: true }).click()
}
async function submit(page, actor, { fixture = false, wrong = false } = {}) {
  await page.getByRole('textbox', { name: fixture ? messages['account.loginView.username'] : '用户名', exact: true }).fill(actor.username)
  await page.getByRole('textbox', { name: fixture ? messages['account.loginView.password'] : '密码', exact: true }).fill(wrong ? 'disposable-wrong-password' : actor.password)
  await signIn(page, fixture).click()
}
async function authenticated(page) {
  await page.waitForURL(url => url.pathname !== '/login')
  await page.locator('.header-user .user-menu-trigger').waitFor()
}
async function loginInBrowserLocale(page, actor) {
  await page.locator('[autocomplete="username"]').fill(actor.username)
  await page.locator('[autocomplete="current-password"]').fill(actor.password)
  await page.locator('.login-card button[type="submit"]').click()
  await authenticated(page)
}
async function capture(page, label) {
  const target = trigger(page)
  const bounds = await target.boundingBox()
  assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= page.viewportSize().width)
  const touch = await page.evaluate(() => matchMedia('(pointer: coarse)').matches)
  const fill = () => target.evaluate(element => getComputedStyle(element).backgroundColor)
  assert.equal(await fill(), 'rgba(0, 0, 0, 0)')
  if (touch) await target.tap()
  else await target.click()
  const popup = page.getByRole('menu')
  const menu = await popup.boundingBox()
  assert.ok(menu && menu.x >= 0 && menu.x + menu.width <= page.viewportSize().width)
  assert.equal(await popup.getByRole('menuitemradio').count(), 9)
  assert.equal(await popup.getByRole('menuitemradio', { checked: true }).count(), 1)
  await page.mouse.move(0, 0)
  assert.equal(await fill(), 'rgba(0, 0, 0, 0)')
  // Capture the settled touch state after Chromium's transient tap highlight.
  if (touch) await page.waitForTimeout(320)
  await page.screenshot({ path: resolve(evidence, label + '.png'), animations: 'disabled' })
  await page.keyboard.press('Escape')
}
async function order(page) {
  const rightEdge = await page.locator('.header-user').evaluate(header => [...header.children].map(element =>
    [element.querySelector('.user-menu-trigger') ? 'user-menu-trigger' : element.className, element.getBoundingClientRect().left]))
  assert.equal(rightEdge.length, 3)
  assert.match(rightEdge[0][0], /workspace-entry/)
  assert.match(rightEdge[1][0], /language-picker/)
  assert.match(rightEdge[2][0], /user-menu-trigger/)
  assert.ok(rightEdge[0][1] < rightEdge[1][1] && rightEdge[1][1] < rightEdge[2][1])
}
function otp(secret, step) {
  let bits = ''
  for (const char of secret.replace(/=+$/, '').toUpperCase()) {
    const index = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(char)
    assert.ok(index >= 0)
    bits += index.toString(2).padStart(5, '0')
  }
  const key = Buffer.from(bits.match(/.{8}/g).map(chunk => Number.parseInt(chunk, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(step))
  const digest = createHmac('sha1', key).update(counter).digest()
  const offset = digest[digest.length - 1] & 15
  return String((digest.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).padStart(6, '0')
}

try {
  for (const [locale, languages, expected] of [
    ['en-GB', undefined, 'en-US'], ['zh-HK', undefined, 'zh-TW'], ['zh-SG', undefined, 'zh-CN'],
    ['fi-FI', undefined, 'zh-CN'], ['en-GB', ['fi-FI', 'fr-CA', 'de'], 'fr-FR'],
    ['en-GB', [], 'en-US'], ['zh-Hant-CN', undefined, 'zh-TW'], ['zh-Hans-TW', undefined, 'zh-CN'],
  ]) {
    const page = await pageFor({ locale, languages })
    await page.goto(origin + '/login')
    await language(page, expected)
    assert.equal(await page.evaluate(() => sessionStorage.getItem('opscairn:login-locale')), null)
    await page.context().close()
  }
  const first = await pageFor({ locale: 'en-GB' })
  await first.goto(origin + '/login')
  await language(first, 'en-US')
  await loginInBrowserLocale(first, runtime.member)
  await language(first, 'en-US')
  assert.equal((await me(first)).locale, 'en-US')
  await first.reload()
  await language(first, 'en-US')
  await choose(first, '简体中文')
  await language(first, 'zh-CN')
  await first.reload()
  await language(first, 'zh-CN')
  assert.equal((await me(first)).locale, 'zh-CN')
  await first.context().close()

  const returning = await pageFor({ locale: 'en-GB' })
  await returning.goto(origin + '/login')
  await language(returning, 'en-US')
  await loginInBrowserLocale(returning, runtime.member)
  await language(returning, 'zh-CN')
  await returning.context().close()

  // A session issued before browser defaults were saved can still have no preference row.
  const restored = await pageFor({ locale: 'zh-HK' })
  const oldSession = await restored.request.post(origin + '/api/auth/login', { data: runtime.admin })
  assert.equal(oldSession.status(), 200)
  assert.equal((await oldSession.json()).locale_unset, true)
  await restored.goto(origin + '/')
  await authenticated(restored)
  await language(restored, 'zh-TW')
  assert.equal((await me(restored)).locale, 'zh-TW')
  await choose(restored, '简体中文')
  await language(restored, 'zh-CN')
  await restored.context().close()
  console.log('PASS browser language negotiation, first login, reload and saved account preference')

  const a = await pageFor()
  await a.goto(origin + '/login')
  await language(a, 'zh-CN')
  const loginPosition = await trigger(a).boundingBox()
  assert.ok(loginPosition.y <= 25 && loginPosition.x > a.viewportSize().width / 2)
  await trigger(a).focus()
  await a.keyboard.press('ArrowDown')
  await a.waitForFunction(() => document.activeElement?.getAttribute('role') === 'menuitemradio')
  await a.keyboard.press('ArrowDown')
  await a.keyboard.press('Escape')
  assert.ok(await trigger(a).evaluate(element => element === document.activeElement))
  await capture(a, 'locale-login-desktop')
  await submit(a, runtime.admin)
  await authenticated(a)
  await order(a)
  await capture(a, 'locale-header-desktop')
  assert.equal((await me(a)).locale, 'zh-CN')

  const c = await pageFor({ mobile: true })
  await c.goto(origin + '/settings/security')
  await c.waitForURL(url => url.pathname === '/login')
  await language(c, 'zh-CN')
  const mobileLogin = await trigger(c).boundingBox()
  assert.ok(mobileLogin.y <= 25 && mobileLogin.x > c.viewportSize().width / 2)
  await capture(c, 'locale-login-mobile')
  await submit(c, runtime.member)
  await authenticated(c)
  await c.waitForURL(url => url.pathname === '/settings/security')
  await order(c)
  await capture(c, 'locale-header-mobile')
  const member = await me(c)

  const b = await pageFor({ mobile: true, fixture: true })
  await b.goto(origin + '/login?redirect=%2Fusers')
  await choose(b, 'English')
  await language(b, 'en-US')
  await b.reload()
  await language(b, 'en-US')
  await b.getByRole('heading', { name: messages['account.loginView.signIn'], exact: true }).waitFor()
  await submit(b, runtime.admin, { fixture: true, wrong: true })
  const dialog = b.getByRole('dialog')
  await dialog.getByText('用户名或密码错误', { exact: true }).waitFor()
  assert.equal((await me(a)).locale, 'zh-CN', 'failed login cannot change an existing account preference')
  await dialog.getByRole('button', { name: '知道了' }).click()
  await submit(b, runtime.admin, { fixture: true })
  await authenticated(b)
  assert.equal((await me(b)).id, (await me(a)).id)
  assert.equal((await me(b)).locale, 'en-US')
  assert.equal((await me(c)).locale, 'zh-CN')
  await language(b, 'en-US')
  await order(b)
  const table = b.locator('[data-responsive-table]').first()
  await table.locator('th.oc-mobile-primary').getByText(messages['account.usersView.username']).waitFor({ state: 'attached' })
  const row = table.locator('.el-table__body tbody tr').filter({ hasText: runtime.member.username })
  for (const [attribute, label] of [
    ['data-mobile-primary', messages['account.usersView.username']],
    ['data-mobile-full', messages['account.usersView.grants']],
    ['data-mobile-actions', messages['account.usersView.actions']],
  ]) {
    const cell = row.locator('td[' + attribute + ']')
    await cell.waitFor()
    assert.equal(await cell.getAttribute('data-mobile-label'), label)
    assert.ok(await cell.evaluate(element => {
      const bounds = element.getBoundingClientRect()
      return bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth + 1
    }))
  }
  await row.getByRole('button', { name: '编辑', exact: true }).click()
  await b.getByRole('dialog').waitFor()
  await b.keyboard.press('Escape')

  let readWrites = 0
  a.on('request', request => {
    if (request.method() === 'PUT' && request.url().endsWith('/api/account/preferences/locale')) readWrites++
  })
  await a.reload()
  await language(a, 'en-US')
  assert.equal(readWrites, 0)
  await c.reload()
  await language(c, 'zh-CN')
  const mismatched = await a.request.put(origin + '/api/account/preferences/locale', {
    data: { account_id: member.id, locale: 'en-US' },
  })
  assert.equal(mismatched.status(), 403)
  assert.equal((await me(c)).locale, 'zh-CN')
  await choose(a, '简体中文')
  await language(a, 'zh-CN')
  assert.equal(readWrites, 1, 'only the deliberate setting change writes a preference from the page')
  await b.reload()
  await language(b, 'zh-CN')
  console.log('PASS default, immediate label switch, failed login, two sessions, third-account isolation, authenticated change and translated mobile table markers')

  if (runtime.mfa) {
    const mfa = await pageFor()
    await mfa.goto(origin + '/login')
    await submit(mfa, runtime.mfa)
    await authenticated(mfa)
    const account = await me(mfa)
    await mfa.goto(origin + '/account/security')
    await mfa.getByRole('button', { name: '启用', exact: true }).click()
    await mfa.getByLabel('当前密码', { exact: true }).fill(runtime.mfa.password)
    await mfa.getByRole('button', { name: '下一步', exact: true }).click()
    const secret = await mfa.locator('.totp-setup code').textContent()
    let lastStep = -1
    async function nextCode() {
      const step = Math.max(lastStep + 1, Math.floor(Date.now() / 30_000))
      // Each verification needs a new authenticator step. Wait until that
      // code is inside the server's normal one-step clock skew allowance.
      const wait = (step - 1) * 30_000 - Date.now()
      if (wait >= 0) await new Promise(resolve => setTimeout(resolve, wait + 50))
      lastStep = step
      return otp(secret, step)
    }
    await mfa.getByLabel('TOTP 验证码', { exact: true }).fill(await nextCode())
    await mfa.getByRole('button', { name: '确认', exact: true }).click()
    await mfa.waitForURL(url => url.pathname === '/login')
    await choose(mfa, 'English')
    await mfa.locator('[autocomplete="username"]').fill(runtime.mfa.username)
    await mfa.locator('[autocomplete="current-password"]').fill(runtime.mfa.password)
    await mfa.getByRole('button', { name: 'Sign in', exact: true }).click()
    const otpField = mfa.getByRole('textbox', { name: 'TOTP verification code' })
    await otpField.fill(await nextCode())
    await mfa.getByRole('button', { name: 'Verify TOTP' }).click()
    await authenticated(mfa)
    assert.equal((await me(mfa)).locale, 'en-US')
    const cdp = await mfa.context().newCDPSession(mfa)
    await cdp.send('WebAuthn.enable')
    await cdp.send('WebAuthn.addVirtualAuthenticator', {
      options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true,
        isUserVerified: true, automaticPresenceSimulation: true },
    })
    await mfa.bringToFront()
    await mfa.goto(origin + '/settings/security')
    await mfa.getByRole('button', { name: 'Add Passkey', exact: true }).click()
    const passkeyDialog = mfa.getByRole('dialog', { name: 'Add Passkey', exact: true })
    await passkeyDialog.getByRole('textbox').fill('Locale QA virtual passkey')
    await passkeyDialog.getByRole('button', { name: 'Confirm', exact: true }).click()
    const verification = mfa.getByRole('dialog', { name: 'Two-step verification' })
    await verification.getByLabel('TOTP verification code').fill(await nextCode())
    await verification.getByRole('button', { name: 'Confirm', exact: true }).click()
    await mfa.waitForURL(url => url.pathname === '/login')
    await choose(mfa, '简体中文')
    await mfa.getByRole('button', { name: '使用 Passkey 登录' }).click()
    await authenticated(mfa)
    assert.equal((await me(mfa)).id, account.id)
    assert.equal((await me(mfa)).locale, 'zh-CN')
    console.log('PASS real password/TOTP and Chromium WebAuthn login set the authenticated account locale')
  }
  assert.deepEqual(errors, [], 'browser page errors')
} catch (error) {
  const redacted = [runtime.admin, runtime.member, runtime.mfa].filter(Boolean).reduce(
    (text, actor) => text.replaceAll(actor.password, '[redacted]'), String(error.stack ?? error))
  console.error(redacted)
  process.exitCode = 1
} finally {
  await browser.close()
}
