import { createApp, h, watchEffect } from 'vue'
import ElementPlus, { ElConfigProvider } from 'element-plus'
import zhCN from 'element-plus/es/locale/lang/zh-cn'
import enUS from 'element-plus/es/locale/lang/en'
import zhTW from 'element-plus/es/locale/lang/zh-tw'
import jaJP from 'element-plus/es/locale/lang/ja'
import koKR from 'element-plus/es/locale/lang/ko'
import esES from 'element-plus/es/locale/lang/es'
import ptBR from 'element-plus/es/locale/lang/pt-br'
import frFR from 'element-plus/es/locale/lang/fr'
import deDE from 'element-plus/es/locale/lang/de'
import 'dayjs/locale/zh-cn'
import 'dayjs/locale/zh-tw'
import 'dayjs/locale/ja'
import 'dayjs/locale/ko'
import 'dayjs/locale/es'
import 'dayjs/locale/pt-br'
import 'dayjs/locale/fr'
import 'dayjs/locale/de'
import { locale, tr, type Locale } from './i18n'
import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import './styles/theme.css'
import './styles/scrollbars.css'
import './styles/responsive.css'
import './styles/files.css'
import { responsiveTable } from './directives/responsiveTable'
import App from './App.vue'
import { followBrowserFavicon } from './utils/favicon'
import { mountOverlayScrollbars } from './utils/overlayScrollbars'
import { createWebHistory, RouterView } from 'vue-router'
import { createConsoleRouter } from './router'
import { useAuth } from './stores/auth'

watchEffect(() => {
  document.documentElement.lang = locale.value
  document.title = tr('navigation.app.documentTitle')
  document.documentElement.style.setProperty('--oc-save-receipt', JSON.stringify(tr('common.feedback.saved')))
})
followBrowserFavicon()

const router = createConsoleRouter(createWebHistory(), useAuth())
const dialogConfig = { transition: 'oc-dialog-fade' }
const elementLocales: Record<Locale, typeof zhCN> = {
  'zh-CN': zhCN,
  'en-US': enUS,
  'zh-TW': zhTW,
  'ja-JP': jaJP,
  'ko-KR': koKR,
  'es-ES': esES,
  'pt-BR': ptBR,
  'fr-FR': frFR,
  'de-DE': deDE,
}
const app = createApp({
  render: () => h(
    ElConfigProvider,
    { dialog: dialogConfig, locale: elementLocales[locale.value] },
    () => h(router.currentRoute.value.meta.publicMonitor ? RouterView : App),
  ),
}).use(ElementPlus, { locale: zhCN }).use(router)
app.directive('responsive-table', responsiveTable)
void router.isReady().then(() => {
  app.mount('#app')
  app.onUnmount(mountOverlayScrollbars())
})
