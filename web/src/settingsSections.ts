import type { MessageKey } from '@/i18n'

import type { Component } from 'vue'

export interface SettingsSection {
  name: string
  path: string
  alias?: string
  titleKey: MessageKey
  requiresAdmin?: boolean
  load: () => Promise<{ default: Component }>
}

export const settingsSections: SettingsSection[] = [
  {
    name: 'account-security',
    path: 'security',
    titleKey: 'navigation.settingsSections.accountSecurity',
    alias: '/account/security',
    load: () => import('./views/AccountSecurityView.vue'),
  },
  {
    name: 'appearance-settings',
    path: 'appearance',
    titleKey: 'navigation.settingsSections.appearance',
    load: () => import('./components/PersonalAppearanceSettings.vue'),
  },
  {
    name: 'authorized-apps',
    path: 'authorized-apps',
    titleKey: 'settings.mcp.apps',
    load: () => import('./components/AuthorizedApps.vue'),
  },
  {
    name: 'ssh-access',
    path: 'ssh-access',
    alias: '/settings/ssh-keys',
    titleKey: 'settings.sshGateway.access',
    load: () => import('./components/SSHAccess.vue'),
  },
  {
    name: 'terminal-settings',
    path: 'terminal',
    titleKey: 'navigation.settingsSections.terminalSettings',
    load: () => import('./components/TerminalSettings.vue'),
  },
  {
    name: 'ai-models',
    path: 'models',
    titleKey: 'navigation.settingsSections.aiModel',
    alias: '/ai/models',
    requiresAdmin: true,
    load: () => import('./views/AIModelsView.vue'),
  },
  {
    name: 'ai-library-settings',
    path: 'ai-library',
    titleKey: 'ai.library.settings',
    requiresAdmin: true,
    load: () => import('./components/AILibrarySettings.vue'),
  },
  {
    name: 'ai-workspace-settings',
    path: 'ai-workspace',
    titleKey: 'settings.aiWorkspace.title',
    requiresAdmin: true,
    load: () => import('./components/AIWorkspaceSettings.vue'),
  },
  {
    name: 'ssh-server',
    path: 'ssh-server',
    titleKey: 'settings.sshGateway.server',
    requiresAdmin: true,
    load: () => import('./components/SSHServerSettings.vue'),
  },
  {
    name: 'mcp-settings',
    path: 'mcp',
    titleKey: 'settings.mcp.title',
    requiresAdmin: true,
    load: () => import('./components/MCPSettings.vue'),
  },
  {
    name: 'memory-embedding-settings',
    path: 'memory-embeddings',
    titleKey: 'navigation.settingsSections.memoryXiangLiangModel',
    requiresAdmin: true,
    load: () => import('./components/MemoryEmbeddingSettings.vue'),
  },
  {
    name: 'icon-service-settings',
    path: 'icon-service',
    titleKey: 'navigation.settingsSections.tuBiaoFuWu',
    requiresAdmin: true,
    load: () => import('./components/IconServiceSettings.vue'),
  },
  {
    name: 'github-download-settings',
    path: 'github-download',
    titleKey: 'settings.githubDownload.title',
    requiresAdmin: true,
    load: () => import('./components/GitHubDownloadSettings.vue'),
  },
  {
    name: 'alert-settings',
    path: 'alerts',
    titleKey: 'navigation.settingsSections.alertSettings',
    requiresAdmin: true,
    load: () => import('./views/AlertSettingsView.vue'),
  },
  {
    name: 'authentication-settings',
    path: 'authentication',
    titleKey: 'navigation.settingsSections.signInRenZhengConfig',
    requiresAdmin: true,
    load: () => import('./components/AuthenticationSettings.vue'),
  },
  {
    name: 'watermark-settings',
    path: 'watermark',
    titleKey: 'navigation.settingsSections.quanJuShuiYin',
    requiresAdmin: true,
    load: () => import('./components/WatermarkSettings.vue'),
  },
  {
    name: 'database-settings',
    path: 'database',
    titleKey: 'navigation.settingsSections.database',
    requiresAdmin: true,
    load: () => import('./views/DatabaseSettingsView.vue'),
  },
  {
    name: 'space-settings',
    path: 'personal-space',
    titleKey: 'navigation.settingsSections.personalSpace',
    requiresAdmin: true,
    load: () => import('./components/PersonalSpaceSettings.vue'),
  },
  {
    name: 'agent-settings',
    path: 'agents',
    titleKey: 'navigation.settingsSections.certificateManagement',
    requiresAdmin: true,
    load: () => import('./components/AgentCertificateSettings.vue'),
  },
  {
    name: 'public-monitor-settings',
    path: 'public-monitor',
    titleKey: 'monitoring.public.title',
    requiresAdmin: true,
    load: () => import('./components/PublicMonitorSettings.vue'),
  },
]
