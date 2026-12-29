import { createRouter, createWebHistory } from 'vue-router'
import { isAdmin, mustEnroll, session } from './api'
import { t } from './i18n'
import { toast } from './ui'
import Overview from './views/Overview.vue'
import Login from './views/Login.vue'

const admin = { admin: true }

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', component: Login },
    { path: '/two-factor', component: () => import('./views/TwoFactorSetup.vue') },
    { path: '/', component: Overview },
    { path: '/stations/:id/:tab?', component: () => import('./views/Station.vue') },
    { path: '/about', component: () => import('./views/About.vue') },
    { path: '/account/:tab(password|two-factor|api-keys)?', component: () => import('./views/Account.vue') },
    { path: '/report/:tab(countries|networks|players|days)?', component: () => import('./views/ServerReport.vue'), meta: admin },
    { path: '/users/:tab(admins|owners|two-factor)?', component: () => import('./views/Users.vue'), meta: admin },
    { path: '/security', component: () => import('./views/Security.vue'), meta: admin },
    { path: '/law5651', component: () => import('./views/Law5651.vue'), meta: admin },
    { path: '/settings', component: () => import('./views/Settings.vue'), meta: admin },
    { path: '/servers', component: () => import('./views/Servers.vue'), meta: admin },
    { path: '/backups', component: () => import('./views/Backups.vue'), meta: admin },
    { path: '/system', component: () => import('./views/System.vue'), meta: admin },
    { path: '/audit', component: () => import('./views/Audit.vue'), meta: admin },
    { path: '/:rest(.*)', redirect: '/' },
  ],
})

// After an update of the panel the files of an open tab are gone: load the page anew.
router.onError((_, to) => {
  const last = Number(sessionStorage.getItem('reloaded') ?? 0)
  if (Date.now() - last < 10_000) return toast(t('The page could not be loaded. Check your connection and try again.'), true)
  sessionStorage.setItem('reloaded', String(Date.now()))
  location.assign(to.fullPath)
})

router.beforeEach((to) => {
  if (to.path === '/login') return session.user ? '/' : true
  if (!session.user) return { path: '/login', query: to.path === '/' ? {} : { to: to.fullPath } }
  if (to.path === '/two-factor') return mustEnroll() ? true : '/'
  if (mustEnroll()) return { path: '/two-factor', query: to.path === '/' ? {} : { to: to.fullPath } }
  if (to.meta.admin && !isAdmin()) return '/'
  return true
})
