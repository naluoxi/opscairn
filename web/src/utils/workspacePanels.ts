export interface PanelWidth {
  width: number
  min: number
  max: number
}

function panel(preferred: number, min: number, max: number): PanelWidth {
  max = Math.max(min, max)
  return { width: Math.max(min, Math.min(max, preferred)), min, max }
}

interface WorkspaceLayout {
  viewportWidth: number
  detail?: { kind: 'schema' | 'status'; preferred: number }
  resourcesDocked: boolean
  copilotOpen: boolean
  remoteDesktop: boolean
  preferredResources: number
  preferredCopilot: number
}

export function workspacePanels({
  viewportWidth, detail, resourcesDocked, copilotOpen, remoteDesktop,
  preferredResources, preferredCopilot,
}: WorkspaceLayout) {
  // The remote display fits to at least 320px and has a separate side toolbar.
  const centerMin = remoteDesktop ? 368 : 280
  const detailMin = detail ? (detail.kind === 'schema' ? 208 : 280) : 0
  const resources = panel(preferredResources, 232, Math.min(480, viewportWidth - detailMin - centerMin))
  const available = Math.max(0, viewportWidth - (resourcesDocked ? resources.width : 0))
  const dockMin = Math.max(740, detailMin + centerMin + 320)
  const overlay = available < dockMin
  const copilotDocked = copilotOpen && !overlay
  const detailBudget = available - centerMin - (copilotDocked ? 320 : 0)
  const detailPanel = detail && panel(detail.preferred, detailMin,
    Math.min(detail.kind === 'schema' ? 480 : 560, detailBudget))
  const detailWidth = detailPanel?.width ?? 0
  const copilot = panel(preferredCopilot, Math.min(320, available),
    overlay ? available - 16 : available - detailWidth - centerMin)

  // A drag may use spare space but must leave room for every other docked panel.
  const reserved = centerMin + (copilotDocked ? copilot.width : 0)
  if (detailPanel) {
    detailPanel.max = Math.min(detailPanel.max, Math.max(detailPanel.min, available - reserved))
  }
  if (resourcesDocked) {
    const keep = Math.max(detailWidth + reserved, copilotDocked ? dockMin : 0)
    resources.max = Math.min(resources.max, Math.max(resources.min, viewportWidth - keep))
  }
  return { resources, copilot, detail: detailPanel, overlay }
}
