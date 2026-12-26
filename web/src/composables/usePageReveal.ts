import { computed, onScopeDispose } from 'vue'
import { useRoute, useRouter, type RouteLocationNormalized } from 'vue-router'
import { useReveal } from '@/directives/reveal'
import { provideMonitorTransition } from './useMonitorTransition'

// Settings is one scrolling document. AI switches threads inside the chat pane.
function pageIdentity(route: RouteLocationNormalized) {
  if (route.meta.settings) return '/settings'
  if (route.name === 'ai-chat') return '/ai'
  if (route.name === 'oauth-consent') return route.fullPath
  return route.path
}

function inConsole(route: RouteLocationNormalized) {
  return !route.meta.publicMonitor && route.name !== 'login' && route.name !== 'oauth-consent'
}

export function usePageReveal() {
  const route = useRoute()
  const router = useRouter()
  const { vReveal, fadeOut, cancelFade } = useReveal()
  const prepareMonitor = provideMonitorTransition()
  let destination: RouteLocationNormalized | undefined

  // Wait for permission checks, leave guards and lazy imports before dimming.
  onScopeDispose(router.beforeResolve(async (to, from) => {
    if (to.meta.workspace || from.meta.workspace || pageIdentity(to) === pageIdentity(from)) return
    destination = to
    // Never carry a snapshot between the console, sign-in, consent or public views.
    await fadeOut(inConsole(from) && inConsole(to), prepareMonitor(to, from))
  }))
  onScopeDispose(router.afterEach((to, _from, failure) => {
    if (to !== destination) return
    destination = undefined
    if (failure) cancelFade()
  }))
  return { vReveal, pageKey: computed(() => pageIdentity(route)) }
}
