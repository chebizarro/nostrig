import { useEffect, useRef } from 'preact/hooks'

export function FocusManager({ routeKey }: { routeKey: string }) {
  const previous = useRef(routeKey)
  useEffect(() => {
    if (previous.current === routeKey) return
    previous.current = routeKey
    const heading = document.querySelector<HTMLElement>('[data-route-heading]')
    if (heading !== null) {
      heading.tabIndex = -1
      heading.focus()
    }
  }, [routeKey])
  return null
}
