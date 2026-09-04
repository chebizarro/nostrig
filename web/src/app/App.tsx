import { useEffect, useState } from 'preact/hooks'
import { matchRoute, routeHref, type Route } from './router'

/**
 * The foundation shell.
 *
 * It renders navigation and an explicit "nothing has been observed yet" state.
 * Work item 1 deliberately ships no data surface: the semantic core is
 * certified here, and the views that present relay evidence arrive with the
 * ingestion and read work that can actually qualify what they show.
 */
export function App() {
  const [route, setRoute] = useState<Route | null>(() => matchRoute(window.location.pathname))

  useEffect(() => {
    const onPopState = () => setRoute(matchRoute(window.location.pathname))
    window.addEventListener('popstate', onPopState)
    return () => window.removeEventListener('popstate', onPopState)
  }, [])

  const navigate = (event: Event, target: Route) => {
    event.preventDefault()
    window.history.pushState(null, '', routeHref(target))
    setRoute(target)
  }

  const links: readonly Route[] = [
    { name: 'tasks' },
    { name: 'board' },
    { name: 'projects' },
    { name: 'cycles' },
    { name: 'inbox' },
    { name: 'settings' },
  ]

  return (
    <div class="app">
      <header>
        <h1>Manifest</h1>
        <nav aria-label="Primary">
          {links.map((target) => (
            <a key={target.name} href={routeHref(target)} onClick={(event) => navigate(event, target)}>
              {target.name}
            </a>
          ))}
        </nav>
      </header>
      <main>
        {route === null ? (
          <p>This address does not name a view.</p>
        ) : (
          <section aria-labelledby="view-heading">
            <h2 id="view-heading">{route.name}</h2>
            <p>
              No relay has been observed yet, so there is nothing to show. This view reports what was
              proven, never what was assumed.
            </p>
          </section>
        )}
      </main>
    </div>
  )
}
