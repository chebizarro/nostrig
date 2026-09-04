import { useEffect, useState } from 'preact/hooks'
import { LiveRegion } from './live-region'

export function RouteAnnouncer({ routeKey, label }: { routeKey: string; label: string }) {
  const [announcement, setAnnouncement] = useState('')
  useEffect(() => {
    setAnnouncement(`Navigated to ${label}`)
  }, [routeKey, label])
  return <LiveRegion testId="route-announcer">{announcement}</LiveRegion>
}
