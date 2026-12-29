import { computed } from 'vue'
import { isAdmin } from './api'
import { t } from './i18n'
import type { IconName } from './icons'

export interface Page {
  to: string
  text: string
  icon: IconName
}
export interface Section extends Page {
  pages?: Page[]
}

/** The menu. Sections with several pages list them next to it. */
export const sections = computed<Section[]>(() => [
  { to: '/', text: t('Stations'), icon: 'live' },
  ...(isAdmin()
    ? ([
        { to: '/report', text: t('Report'), icon: 'trend' },
        { to: '/users', text: t('Users'), icon: 'people' },
        {
          to: '/security',
          text: t('Security'),
          icon: 'shield',
          pages: [
            { to: '/security', text: t('Addresses and blocks'), icon: 'block' },
            { to: '/law5651', text: t('5651 records'), icon: 'archive' },
            { to: '/audit', text: t('Activity log'), icon: 'history' },
          ],
        },
        {
          to: '/settings',
          text: t('Administration'),
          icon: 'admin',
          pages: [
            { to: '/settings', text: t('Settings'), icon: 'settings' },
            { to: '/servers', text: t('Servers'), icon: 'server' },
            { to: '/backups', text: t('Backups'), icon: 'cloud' },
            { to: '/system', text: t('System'), icon: 'pulse' },
            { to: '/about', text: t('About'), icon: 'info' },
          ],
        },
      ] satisfies Section[])
    : []),
])

/** The pages of one station. The last part of the address chooses the page. */
export const stationPages = (id: string): Page[] => [
  { to: `/stations/${id}`, text: t('Connection'), icon: 'plug' },
  { to: `/stations/${id}/mounts`, text: t('Mounts and backup'), icon: 'sound' },
  { to: `/stations/${id}/listeners`, text: t('Listeners'), icon: 'listeners' },
  { to: `/stations/${id}/statistics`, text: t('Statistics'), icon: 'chart' },
  { to: `/stations/${id}/songs`, text: t('Songs'), icon: 'music' },
  { to: `/stations/${id}/page`, text: t('Public page'), icon: 'globe' },
  { to: `/stations/${id}/settings`, text: t('Settings'), icon: 'settings' },
]

/** The pages of the signed-in user. */
export const accountPages = computed<Page[]>(() => [
  { to: '/account', text: t('General'), icon: 'person' },
  { to: '/account/password', text: t('Password'), icon: 'lock' },
  { to: '/account/two-factor', text: t('Two-factor sign-in'), icon: 'shield' },
  { to: '/account/api-keys', text: t('API keys'), icon: 'key' },
])

export const isAt = (path: string, to: string) => (to === '/' ? path === '/' || path.startsWith('/stations') : to === '/account' ? path === to : path.startsWith(to))
export const holds = (path: string, s: Section) => (s.pages ? s.pages.some((p) => isAt(path, p.to)) : isAt(path, s.to))

/** Single pages for the search. */
export const pages = computed<Page[]>(() => [...sections.value.flatMap((s) => s.pages ?? [s]), { to: '/account', text: t('My account'), icon: 'person' }, ...accountPages.value.slice(1), ...(isAdmin() ? [] : [{ to: '/about', text: t('About'), icon: 'info' as const }])])
