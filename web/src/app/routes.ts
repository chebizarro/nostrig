import type { ProductRoute } from './router'
export { ADMIN_SECTIONS, SETTINGS_SECTIONS } from './route-sections'
export type { AdminSection, SettingsSection } from './route-sections'

export type IdentityLevel = 'anonymous' | 'optional' | 'required'

export interface Breadcrumb {
  readonly label: string
  readonly route: ProductRoute
}

export interface RouteMetadata {
  readonly label: string
  readonly requiredIdentity: IdentityLevel
  readonly breadcrumbs: readonly Breadcrumb[]
}

const root = (label: string, route: ProductRoute): Breadcrumb => ({ label, route })

export function routeMetadata(route: ProductRoute): RouteMetadata {
  switch (route.name) {
    case 'tasks':
      return { label: 'Tasks', requiredIdentity: 'anonymous', breadcrumbs: [] }
    case 'task':
      return { label: `Task ${route.taskId}`, requiredIdentity: 'anonymous', breadcrumbs: [root('Tasks', { name: 'tasks' })] }
    case 'board':
      return route.view === undefined
        ? { label: 'Workflow board', requiredIdentity: 'anonymous', breadcrumbs: [] }
        : { label: `Saved-view board: ${route.view}`, requiredIdentity: 'anonymous', breadcrumbs: [root('Workflow board', { name: 'board' })] }
    case 'roadmap':
      return { label: 'Roadmap', requiredIdentity: 'anonymous', breadcrumbs: [] }
    case 'projects':
      return { label: 'Projects', requiredIdentity: 'anonymous', breadcrumbs: [] }
    case 'project':
      return { label: `Project ${route.projectId}`, requiredIdentity: 'anonymous', breadcrumbs: [root('Projects', { name: 'projects' })] }
    case 'cycles':
      return { label: 'Cycles', requiredIdentity: 'anonymous', breadcrumbs: [] }
    case 'cycle':
      return { label: `Cycle ${route.cycleId}`, requiredIdentity: 'anonymous', breadcrumbs: [root('Cycles', { name: 'cycles' })] }
    case 'dashboards':
      return { label: 'Dashboards', requiredIdentity: 'anonymous', breadcrumbs: [] }
    case 'dashboard':
      return { label: `Dashboard ${route.dashboardId}`, requiredIdentity: 'anonymous', breadcrumbs: [root('Dashboards', { name: 'dashboards' })] }
    case 'inbox':
      return { label: 'Inbox', requiredIdentity: 'required', breadcrumbs: [] }
    case 'triage':
      return route.intakeId === undefined
        ? { label: 'Triage', requiredIdentity: 'required', breadcrumbs: [] }
        : { label: `Intake ${route.intakeId}`, requiredIdentity: 'required', breadcrumbs: [root('Triage', { name: 'triage' })] }
    case 'customers':
      return route.customerId === undefined
        ? { label: 'Customers', requiredIdentity: 'required', breadcrumbs: [] }
        : { label: `Customer ${route.customerId}`, requiredIdentity: 'required', breadcrumbs: [root('Customers', { name: 'customers' })] }
    case 'admin':
      return { label: route.section === undefined ? 'Admin' : `Admin: ${route.section}`, requiredIdentity: 'required', breadcrumbs: [] }
    case 'outbox':
      return { label: 'Outbox', requiredIdentity: 'required', breadcrumbs: [] }
    case 'settings':
      return { label: route.section === undefined ? 'Settings' : `Settings: ${route.section}`, requiredIdentity: 'optional', breadcrumbs: [] }
  }
}
