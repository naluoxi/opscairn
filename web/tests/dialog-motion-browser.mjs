import assert from 'node:assert/strict'
import { join } from 'node:path'
import { setTimeout as pause } from 'node:timers/promises'
import { createServer } from 'vite'

const fixture = {
  name: 'dialog-motion-fixture',
  enforce: 'pre',
  transform(_source, id) {
    if (!id.endsWith('/views/DashboardView.vue')) return
    return `
      <script setup>
      import { ref } from 'vue'
      import { ElDialog } from 'element-plus'
      import FormDialog from '/src/components/FormDialog.vue'
      import { confirmDialog } from '/src/utils/dialogs'

      const form = ref(false)
      const direct = ref(false)
      const drawer = ref(false)
      const result = ref('')
      async function confirmSQL() {
        result.value = ''
        try {
          await confirmDialog('在测试场景中确认继续执行当前语句。', '确认执行 SQL', {
            confirmButtonText: '确认执行',
            closeOnClickModal: false,
          })
          result.value = '已确认（夹具未执行 SQL）'
        } catch {
          result.value = '已取消执行'
        }
      }
      </script>

      <template>
        <section style="padding: 18px;display: grid;gap: 12px;justify-items: start">
          <el-button data-testid="open-form" @click="form = true">新建资产</el-button>
          <el-button data-testid="open-confirm" @click="confirmSQL">执行 SQL</el-button>
          <el-button data-testid="open-direct" @click="direct = true">查看资产信息</el-button>
          <el-button data-testid="open-drawer" @click="drawer = true">打开详情抽屉</el-button>
          <p v-if="result" role="status">{{ result }}</p>
        </section>
        <FormDialog v-model="form" title="新建资产">
          <el-form label-position="top">
            <el-form-item label="资产名称"><el-input placeholder="输入资产名称" /></el-form-item>
          </el-form>
          <template #footer="{ close }"><el-button @click="close">取消</el-button></template>
        </FormDialog>
        <ElDialog v-model="direct" title="资产信息" width="480px" append-to-body>
          <p>名称 · Demo PostgreSQL</p>
          <template #footer><el-button @click="direct = false">关闭</el-button></template>
        </ElDialog>
        <el-drawer v-model="drawer" title="详情抽屉"><p>资产详情</p></el-drawer>
      </template>
    `
  },
}

const { chromium } = await import(process.env.OPSCAIRN_PLAYWRIGHT_MODULE ?? 'playwright')
const server = await createServer({
  plugins: [fixture],
  optimizeDeps: { include: ['vue', 'vue-router', 'element-plus', 'axios'] },
  server: { host: '127.0.0.1', port: 0, ws: false },
})
const viewport = { width: 1160, height: 700 }
const evidence = process.env.OPSCAIRN_DIALOG_EVIDENCE
const dialogs = [
  ['form', '新建资产'],
  ['confirm', '确认执行 SQL'],
  ['direct', '资产信息'],
]

function measureDialogMotion() {
  window.dialogMotion = []
  document.addEventListener('transitionrun', event => {
    const overlay = event.target
    if (!overlay.matches('.el-overlay') || event.propertyName !== 'opacity') return
    const phase = ['enter', 'leave'].find(phase => overlay.classList.contains(`oc-dialog-fade-${phase}-active`))
    if (!phase) return
    const dialog = overlay.querySelector('.el-dialog')
    function sample() {
      const style = getComputedStyle(overlay)
      const panelStyle = getComputedStyle(dialog)
      const { x, y, width, height } = dialog.getBoundingClientRect()
      return {
        opacity: Number(style.opacity), panelOpacity: Number(panelStyle.opacity),
        x, y, width, height, properties: style.transitionProperty,
        duration: style.transitionDuration, transforms: [style.transform, panelStyle.transform],
      }
    }
    const run = { phase, samples: [sample()] }
    window.dialogMotion.push(run)
    function nextSample() {
      if (overlay.classList.contains(`oc-dialog-fade-${phase}-active`)) {
        run.samples.push(sample())
        requestAnimationFrame(nextSample)
      }
    }
    requestAnimationFrame(nextSample)
  })
}

async function openFixture(page, reducedMotion) {
  page.setDefaultTimeout(8000)
  await page.emulateMedia({ reducedMotion })
  await page.addInitScript(measureDialogMotion)
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/me') return route.fulfill({ json: { id: '1', username: 'demo', role: 'admin' } })
    return route.fulfill({ status: 404, json: {} })
  })
  await page.goto('/dashboard')
  await page.getByTestId('open-form').waitFor()
}

async function verifyDialog(page, kind, title, reduced = false) {
  const trigger = page.getByTestId(`open-${kind}`)
  const dialog = page.getByRole('dialog', { name: title, exact: true }).locator('.el-dialog')
  await page.evaluate(() => { window.dialogMotion.length = 0 })
  await trigger.focus()
  await trigger.press('Enter')
  await dialog.waitFor()
  if (kind === 'confirm') {
    assert.ok(await dialog.evaluate(element => element.closest('.el-overlay').parentElement === document.body))
    await page.waitForFunction(() => document.activeElement?.classList.contains('confirm-cancel'))
  } else {
    await page.waitForFunction(() => document.activeElement?.closest('.el-dialog'))
  }

  if (!reduced) {
    await page.waitForFunction(() => window.dialogMotion[0]?.phase === 'enter'
      && !document.querySelector('.oc-dialog-fade-enter-active'))
  }
  const box = await dialog.boundingBox()
  const viewport = page.viewportSize()
  assert.ok(box.x >= 0 && box.x + box.width <= viewport.width + 1, `${title} exceeds viewport`)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width)
  if (evidence && viewport.width === 390 && !reduced) {
    await page.screenshot({ path: join(evidence, `mobile-${kind}.png`) })
    await dialog.screenshot({ path: join(evidence, `mobile-${kind}-detail.png`) })
  }
  await page.keyboard.press('Escape')
  await dialog.waitFor({ state: 'hidden' })
  await page.waitForFunction(kind => document.activeElement?.dataset.testid === `open-${kind}`, kind)
  if (kind === 'confirm') assert.equal(await page.getByRole('status').textContent(), '已取消执行')

  const runs = await page.evaluate(() => window.dialogMotion)
  if (reduced) {
    assert.deepEqual(runs, [])
    return
  }
  assert.deepEqual(runs.map(run => run.phase), ['enter', 'leave'])
  for (const { phase, samples } of runs) {
    assert.ok(samples.some(sample => sample.opacity > 0.1 && sample.opacity < 0.9), `${title} ${phase} fades through intermediate opacity`)
    for (const sample of samples) {
      assert.equal(sample.properties, 'opacity')
      assert.equal(sample.duration, '0.18s')
      assert.deepEqual(sample.transforms, ['none', 'none'])
      assert.equal(sample.panelOpacity, 1)
      for (const key of ['x', 'y', 'width', 'height']) {
        assert.ok(Math.abs(sample[key] - box[key]) < 0.5, `${title} ${phase} changed ${key}`)
      }
    }
    const first = samples[0].opacity
    const last = samples.at(-1).opacity
    assert.ok(phase === 'enter' ? first < last : first > last, `${title} ${phase} opacity direction`)
  }
}

async function verifyDrawer(page) {
  await page.evaluate(() => { window.dialogMotion.length = 0 })
  await page.getByTestId('open-drawer').click()
  const drawer = page.locator('.el-drawer')
  await drawer.waitFor()
  await page.waitForFunction(() => {
    const drawer = document.querySelector('.el-drawer')
    return drawer.closest('.el-overlay').classList.contains('el-drawer-fade-enter-active')
      && drawer.getAnimations().some(animation => animation.transitionProperty === 'transform')
  })
  await page.waitForFunction(() => !document.querySelector('.el-drawer-fade-enter-active'))
  await page.keyboard.press('Escape')
  await page.waitForFunction(() => {
    const drawer = document.querySelector('.el-drawer')
    return drawer?.closest('.el-overlay').classList.contains('el-drawer-fade-leave-active')
      && drawer.getAnimations().some(animation => animation.transitionProperty === 'transform')
  })
  await drawer.waitFor({ state: 'hidden' })
  assert.deepEqual(await page.evaluate(() => window.dialogMotion), [])
}

async function record(page) {
  await page.evaluate(() => {
    const cursor = document.createElement('span')
    cursor.style.cssText = 'position:fixed;top:0;left:0;z-index:100000;pointer-events:none;color:#131c29;text-shadow:1px 1px white;font-size:21px'
    cursor.textContent = '➤'
    document.body.append(cursor)
    document.addEventListener('pointermove', event => {
      cursor.style.transform = `translate(${event.clientX}px, ${event.clientY}px) rotate(-135deg)`
    })
  })
  async function click(locator) {
    const box = await locator.boundingBox()
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 16 })
    await page.mouse.down()
    await page.mouse.up()
  }
  await page.mouse.move(475, 424)
  await page.screencast.start({ path: join(evidence, 'dialog-motion.webm'), size: viewport })
  await pause(1200)
  await click(page.getByTestId('open-form'))
  await pause(2000)
  await page.keyboard.press('Escape')
  await pause(1100)
  await click(page.getByTestId('open-confirm'))
  await pause(2100)
  await click(page.getByRole('button', { name: '确认执行', exact: true }))
  assert.equal(await page.getByRole('status').textContent(), '已确认（夹具未执行 SQL）')
  await pause(1400)
  await click(page.getByTestId('open-direct'))
  await pause(2000)
  await page.keyboard.press('Escape')
  await pause(1600)
  await page.screencast.stop()
}

let browser
try {
  await server.listen()
  const port = server.httpServer.address().port
  browser = await chromium.launch({ executablePath: process.env.OPSCAIRN_CHROMIUM, args: ['--no-sandbox'] })
  const baseURL = `http://127.0.0.1:${port}`
  const desktop = await browser.newPage({ viewport, baseURL })
  const mobile = await browser.newPage({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, baseURL })
  const reduced = await browser.newPage({ viewport, baseURL })
  await openFixture(desktop, 'no-preference')
  await openFixture(mobile, 'no-preference')
  await openFixture(reduced, 'reduce')
  for (const [kind, title] of dialogs) {
    await verifyDialog(desktop, kind, title)
    await verifyDialog(mobile, kind, title)
    await verifyDialog(reduced, kind, title, true)
  }
  await verifyDrawer(desktop)
  if (evidence) await record(desktop)
  console.log('Dialog motion passed: desktop, 390px, opacity and geometry, Teleport, Escape and focus restoration, reduced motion, Drawer.')
} finally {
  await browser?.close()
  await server.close()
}
