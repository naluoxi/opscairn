import lightIcon from '@/assets/brand/opscairn-b/ico/opscairn-light.ico'
import darkIcon from '@/assets/brand/opscairn-b/ico/opscairn-dark.ico'

export function followBrowserFavicon() {
  const icon = document.querySelector<HTMLLinkElement>('#app-favicon')
  if (!icon) return

  const preference = window.matchMedia('(prefers-color-scheme: dark)')
  const update = () => {
    icon.href = preference.matches ? darkIcon : lightIcon
  }

  update()
  preference.addEventListener('change', update)
  if (import.meta.hot) {
    import.meta.hot.dispose(() => preference.removeEventListener('change', update))
  }
}
