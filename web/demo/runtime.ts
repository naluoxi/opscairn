import { defineAsyncComponent } from 'vue'
import type { Router } from 'vue-router'
import type { RouteAvailability } from '../src/consoleRuntime'

export { workspaceDownloadURL } from './ai'

export const showStandardHeaderActions = false
export const showTerminalFiles = false
export const showAIImageAttachments = false
export const showAIModeControls = false
export const showAlertManagement = false
export const showAlertDiagnosis = false

const availableRoutes = new Set([
  'dashboard', 'monitoring', 'assets', 'databases', 'docker', 'ai-chat', 'workspace',
  'workspace-database', 'alerts', 'not-found',
])

export const routeAvailability: RouteAvailability = {
  allows: name => typeof name === 'string' && availableRoutes.has(name),
  fallback: { name: 'dashboard', query: { demo: 'unavailable' } },
}

export const ConsoleBanner = defineAsyncComponent(() => import('./DemoToolbar.vue'))
export const AssistantSuggestions = defineAsyncComponent(() => import('./DemoPrompts.vue'))
export const HostMonitoringActions = defineAsyncComponent(() => import('./DemoMonitoringActions.vue'))

export const openConsoleContextInNewTab = false

export function openConsoleContext(router: Router, path: string) {
  return router.push(path)
}
