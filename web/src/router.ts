import type { MessageKey } from '@/i18n'
import { routeAvailability } from '@/consoleRuntime'

import { createRouter, type RouterHistory, type RouteRecordRaw } from 'vue-router'
import type { Ref } from 'vue'
import type { User } from '@/apis/types'
import { settingsSections } from './settingsSections'
import { workspaceURL } from './workspace'

declare module 'vue-router' {
  interface RouteMeta {
    titleKey?: MessageKey
    sectionKey?: MessageKey
  }
}

interface AuthState {
  user: Ref<User | null>
  init(): Promise<void>
}

function memoryPage(userID: string, kind?: 'personal' | 'environment') {
  const key = `opscairn.memory-page.${userID}`
  try {
    if (kind) localStorage.setItem(key, kind)
    return localStorage.getItem(key) === 'environment' ? 'environment' : 'personal'
  } catch {
    return 'personal'
  }
}

// 登录回跳只接受站内绝对路径；权限仍由导航守卫及后端分别检查。
export function loginDestination(value: unknown): string {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//') || /[\\\s]/.test(value)) {
    return '/assets'
  }
  if (value.split(/[?#]/)[0] === '/login') return '/assets'
  return value
}

export const routes: RouteRecordRaw[] = [
  {
    path: '/status/:key?',
    name: 'public-monitor',
    component: () => import('./views/PublicMonitorView.vue'),
    meta: { publicMonitor: true, titleKey: 'monitoring.public.title' },
  },
  {
    path: '/docker',
    name: 'docker',
    component: () => import('./views/DockerView.vue'),
    meta: { titleKey: 'navigation.router.dockerContainers', sectionKey: 'navigation.router.resources' },
  },
  {
    path: '/ai',
    redirect: (to) => {
      const { conversation, ...query } = to.query
      const id = typeof conversation === 'string' && /^[1-9]\d{0,18}$/.test(conversation) ? conversation : 'new'
      return { name: 'ai-chat', params: { conversationId: id }, query, hash: to.hash }
    },
  },
  {
    path: '/ai/:conversationId(new|[1-9]\\d{0,18})',
    name: 'ai-chat',
    component: () => import('./views/AIChatView.vue'),
    meta: { titleKey: 'navigation.router.assistant' },
  },
  {
    path: '/workspace/database/:databaseId',
    name: 'workspace-database',
    component: () => import('./views/TerminalView.vue'),
    meta: { titleKey: 'navigation.router.workspace', workspace: true },
  },
  {
    path: '/',
    redirect: (to) => {
      // 仅兼容旧书签，导航入口与页面状态统一使用标准路径。
      if (to.query.workspace === '1') {
        return { path: workspaceURL(typeof to.query.host === 'string' ? to.query.host : undefined), query: {} }
      }
      return { path: to.query.view === 'users' ? '/users' : '/dashboard', query: {} }
    },
  },
  {
    path: '/database-workspace/:databaseId',
    redirect: (to) => `/workspace/database/${encodeURIComponent(String(to.params.databaseId))}`,
  },
  {
    path: '/login',
    name: 'login',
    component: () => import('./views/LoginView.vue'),
    meta: { titleKey: 'navigation.router.signIn' },
  },
  {
    path: '/oauth/consent',
    name: 'oauth-consent',
    component: () => import('./views/OAuthConsentView.vue'),
    meta: { titleKey: 'settings.mcp.authorize' },
  },
  {
    path: '/dashboard',
    name: 'dashboard',
    component: () => import('./views/DashboardView.vue'),
    meta: { titleKey: 'navigation.router.dashboard' },
  },
  {
    path: '/personal-space',
    name: 'personal-space',
    component: () => import('./views/PersonalSpaceView.vue'),
    meta: { titleKey: 'navigation.router.personalSpace' },
  },
  {
    path: '/alerts',
    name: 'alerts',
    component: () => import('./views/AlertsView.vue'),
    meta: { titleKey: 'navigation.router.alerts' },
  },
  {
    path: '/monitoring/:hostId',
    name: 'monitoring',
    component: () => import('./views/MonitoringView.vue'),
    meta: { titleKey: 'navigation.router.assetMonitoring' },
  },
  {
    path: '/assets',
    component: () => import('./views/AssetManagementView.vue'),
    meta: { sectionKey: 'navigation.router.assetManagement' },
    children: [
      {
        path: '',
        alias: '/assets/hosts',
        name: 'assets',
        component: () => import('./views/HostsView.vue'),
        meta: { titleKey: 'navigation.router.host' },
      },
      {
        path: '/databases',
        name: 'databases',
        component: () => import('./views/DatabasesView.vue'),
        meta: { titleKey: 'navigation.router.database' },
      },
    ],
  },
  {
    path: '/assets/:hostId/memories',
    name: 'machine-memories',
    component: () => import('./views/MemoriesView.vue'),
    meta: { titleKey: 'navigation.router.machineMemory', sectionKey: 'navigation.router.assetManagement', memoryKind: 'machine' },
  },
  {
    path: '/memories',
    name: 'memories',
    component: () => import('./views/MemoriesView.vue'),
    meta: { titleKey: 'navigation.router.memory' },
  },
  {
    path: '/memories/environment',
    name: 'environment-memories',
    component: () => import('./views/MemoriesView.vue'),
    meta: { titleKey: 'navigation.router.environmentMemory', sectionKey: 'navigation.router.memory', memoryKind: 'environment' },
  },
  {
    path: '/memories/personal',
    name: 'personal-memories',
    component: () => import('./views/MemoriesView.vue'),
    meta: { titleKey: 'navigation.router.personalMemory', sectionKey: 'navigation.router.memory', memoryKind: 'personal' },
  },
  {
    path: '/users',
    name: 'users',
    component: () => import('./views/UsersView.vue'),
    meta: { titleKey: 'navigation.router.usersAndGrants', requiresAdmin: true },
  },
  {
    path: '/workspace/:hostId?',
    name: 'workspace',
    component: () => import('./views/TerminalView.vue'),
    meta: { titleKey: 'navigation.router.workspace', workspace: true },
  },
  {
    path: '/workspace/:hostId/rdp/:connectionId?',
    name: 'workspace-rdp',
    component: () => import('@/views/TerminalView.vue'),
    meta: { titleKey: 'navigation.router.workspace', workspace: true },
  },
  {
    path: '/workspace/:hostId/vnc/:connectionId?',
    name: 'workspace-vnc',
    component: () => import('@/views/TerminalView.vue'),
    meta: { titleKey: 'navigation.router.workspace', workspace: true },
  },
  {
    path: '/workspace/:hostId/ssh/:connectionId',
    name: 'workspace-ssh',
    component: () => import('./views/TerminalView.vue'),
    meta: { titleKey: 'navigation.router.workspace', workspace: true },
  },
  {
    path: '/credentials',
    name: 'credentials',
    component: () => import('./views/CredentialsView.vue'),
    meta: { titleKey: 'navigation.router.credentials', requiresAdmin: true },
  },
  {
    path: '/audit-logs',
    name: 'audit-logs',
    component: () => import('./views/AuditLogView.vue'),
    meta: { titleKey: 'navigation.router.auditLog', requiresAdmin: true },
  },
  {
    path: '/settings',
    name: 'settings',
    component: () => import('./views/SystemSettingsView.vue'),
    meta: { titleKey: 'navigation.router.settings', sectionKey: 'navigation.router.settings', settings: true },
    // The parent renders a single document. Child URLs select sections without
    // mounting a second copy or unmounting the other forms.
    children: settingsSections.map(section => ({
      path: section.path,
      name: section.name,
      alias: section.alias ?? [],
      components: {},
      meta: { titleKey: section.titleKey, requiresAdmin: section.requiresAdmin },
    })),
  },
  {
    path: '/forbidden',
    name: 'forbidden',
    component: () => import('./views/RouteErrorView.vue'),
    props: { forbidden: true },
    meta: { titleKey: 'navigation.router.forbidden' },
  },
  {
    path: '/:pathMatch(.*)*',
    name: 'not-found',
    component: () => import('./views/RouteErrorView.vue'),
    meta: { titleKey: 'navigation.router.notFound' },
  },
]

export function createConsoleRouter(history: RouterHistory, auth: AuthState) {
  const router = createRouter({ history, routes })
  const availability = routeAvailability
  if (availability) {
    router.beforeEach(to => availability.allows(to.name) ? undefined : availability.fallback)
  }
  router.beforeEach(async (to) => {
    if (to.meta.publicMonitor) return true
    await auth.init()
    const user = auth.user.value
    if (!user && to.name !== 'login') {
      return { name: 'login', query: { redirect: to.fullPath } }
    }
    if (user && to.name === 'memories') {
      return { name: `${memoryPage(user.id)}-memories`, query: to.query, hash: to.hash }
    }
    if (user && to.name === 'login') {
      const saved = to.query.oauth === 'success' ? sessionStorage.getItem('opscairn:login-redirect') : undefined
      if (saved) sessionStorage.removeItem('opscairn:login-redirect')
      return loginDestination(saved ?? to.query.redirect)
    }
    if ((to.meta.settings || to.name === 'oauth-consent') && user?.id === '0') return { name: 'forbidden' }
    if (to.name === 'settings') return { name: 'account-security', query: to.query, hash: to.hash }
    if (to.meta.requiresAdmin && (user?.role !== 'admin' || user.id === '0')) {
      return { name: 'forbidden' }
    }
    return true
  })
  router.afterEach((to, _from, failure) => {
    const user = auth.user.value
    const kind = to.meta.memoryKind
    if (!failure && user && (kind === 'personal' || kind === 'environment')) {
      memoryPage(user.id, kind)
    }
  })
  return router
}
