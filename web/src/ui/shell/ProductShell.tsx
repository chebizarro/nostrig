import type { ComponentChildren } from 'preact'
import { routeMetadata } from '../../app/routes'
import { routeHref, type ProductRoute } from '../../app/router'
import { FocusManager } from '../a11y/focus-manager'
import { RouteAnnouncer } from '../a11y/route-announcer'

const navigation: readonly { readonly label: string; readonly route: ProductRoute }[] = [
  { label: 'Tasks', route: { name: 'tasks' } },
  { label: 'Board', route: { name: 'board' } },
  { label: 'Roadmap', route: { name: 'roadmap' } },
  { label: 'Projects', route: { name: 'projects' } },
  { label: 'Cycles', route: { name: 'cycles' } },
  { label: 'Dashboards', route: { name: 'dashboards' } },
  { label: 'Inbox', route: { name: 'inbox' } },
  { label: 'Triage', route: { name: 'triage' } },
  { label: 'Customers', route: { name: 'customers' } },
  { label: 'Admin', route: { name: 'admin' } },
  { label: 'Outbox', route: { name: 'outbox' } },
  { label: 'Settings', route: { name: 'settings' } },
]

export function ProductShell({
  route,
  onNavigate,
  status,
  children,
}: {
  route: ProductRoute | null
  onNavigate: (route: ProductRoute) => void
  status: ComponentChildren
  children: ComponentChildren
}) {
  const metadata = route === null
    ? { label: 'Unknown address', requiredIdentity: 'anonymous' as const, breadcrumbs: [] }
    : routeMetadata(route)
  const routeKey = route === null ? window.location.pathname : routeHref(route)
  const go = (event: MouseEvent, target: ProductRoute) => {
    event.preventDefault()
    onNavigate(target)
  }

  return (
    <div class="app product-shell">
      <a class="skip-link" href="#main-content">Skip to content</a>
      <header class="app-header">
        <h1><a class="product-mark" href="/tasks" onClick={(event) => go(event, { name: 'tasks' })}>Manifest</a></h1>
        <nav aria-label="Primary">
          {navigation.map(({ label, route: target }) => {
            const active = route !== null && (
              route.name === target.name ||
              (target.name === 'tasks' && route.name === 'task') ||
              (target.name === 'projects' && route.name === 'project') ||
              (target.name === 'cycles' && route.name === 'cycle')
            )
            return (
              <a key={target.name} href={routeHref(target)} aria-current={active ? 'page' : undefined} onClick={(event) => go(event, target)}>
                {label}
              </a>
            )
          })}
        </nav>
        <div class="app-status">{status}</div>
      </header>
      {metadata.breadcrumbs.length !== 0 && (
        <nav class="breadcrumbs" aria-label="Breadcrumb">
          <ol>
            {metadata.breadcrumbs.map((crumb) => (
              <li key={routeHref(crumb.route)}>
                <a href={routeHref(crumb.route)} onClick={(event) => go(event, crumb.route)}>{crumb.label}</a>
              </li>
            ))}
            <li aria-current="page">{metadata.label}</li>
          </ol>
        </nav>
      )}
      <main id="main-content" tabIndex={-1}>{children}</main>
      <RouteAnnouncer routeKey={routeKey} label={metadata.label} />
      <FocusManager routeKey={routeKey} />
    </div>
  )
}
