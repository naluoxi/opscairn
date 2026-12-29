import type { Component } from 'vue'
import type { RouteLocationRaw, RouteLocationResolved, Router } from 'vue-router'

export type RouteAvailability = {
  allows: (name: RouteLocationResolved['name']) => boolean
  fallback: RouteLocationRaw
}

// Presentation defaults for the console. Authentication and grants are handled separately.
export const showStandardHeaderActions = true
export const showTerminalFiles = true
export const showAIImageAttachments = true
export const showAIModeControls = true
export const showAlertManagement = true
export const showAlertDiagnosis = true

export const routeAvailability: RouteAvailability | undefined = undefined
export const ConsoleBanner: Component | undefined = undefined
export const AssistantSuggestions: Component | undefined = undefined
export const HostMonitoringActions: Component | undefined = undefined

export const openConsoleContextInNewTab: boolean = true

export function openConsoleContext(_router: Router, path: string) {
  window.open(path, '_blank', 'noopener')
}

export function workspaceDownloadURL(conversation: string, file: string) {
  return `/api/ai/conversations/${encodeURIComponent(conversation)}/workspace-files/${encodeURIComponent(file)}`
}
