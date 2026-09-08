import type { FreshnessEvidence } from '../store/evidence'
import type { TemplateV1 } from '../tasktemplate'

export type AdminRole =
  | 'admin' | 'operator' | 'maintainer' | 'dispatcher' | 'worker' | 'reviewer' | 'read-only'
  | 'organization-owner' | 'organization-admin' | 'team-lead' | 'team-member' | 'team-guest'
  | 'triager' | 'integration-bot' | 'notification-worker'

export interface OrganizationAdminRow {
  readonly coordinate: string
  readonly id: string
  readonly displayName: string
  readonly visibility: string
  readonly sourceEventId: string
}

export interface TeamAdminRow {
  readonly coordinate: string
  readonly organization: string
  readonly parent: string | null
  readonly id: string
  readonly displayName: string
  readonly visibility: string
  readonly sourceEventId: string
}

export interface GrantAdminRow {
  readonly coordinate: string
  readonly team: string
  readonly principal: string
  readonly grantId: string
  readonly state: 'active' | 'revoked'
  readonly roles: readonly AdminRole[]
  readonly repositoryScopes: readonly string[]
  readonly projectScopes?: readonly string[]
  readonly taskScopes?: readonly string[]
  readonly methodScopes: readonly string[]
  readonly expiresAt: number | null
  readonly policy: string
  readonly policyEventId: string
  readonly frontier: readonly string[]
  readonly sourceEventId: string
  /**
   * The app registration this grant installs, or null when the grant installs
   * nothing.
   *
   * An installation is an ordinary grant carrying one extra block, so on screen
   * it was indistinguishable from a hand-issued bot grant: both show
   * `roles: [integration-bot]` and nothing else, and WHICH APP holds the
   * authority appeared nowhere (nostrig-ifro). That is the one question an
   * operator looking at an installation actually has, and it is the one this
   * field answers.
   *
   * It is required rather than optional, and null rather than absent, so that
   * every construction site has to say which of the two a grant is instead of
   * leaving the distinction to a missing property.
   */
  readonly appCoordinate: string | null
}

export interface WorkflowStateAdminRow {
  readonly id: string
  readonly name: string
  readonly category: string
  readonly disabled: boolean
}

export interface WorkflowAdminRow {
  readonly coordinate: string
  readonly scope: string
  readonly repository: string
  readonly team: string | null
  readonly policy: string
  readonly policyEventId: string
  readonly sourceEventId: string
  readonly initialStateId: string
  readonly states: readonly WorkflowStateAdminRow[]
  readonly data: Readonly<Record<string, unknown>>
}

export interface TemplateAdminRow {
  readonly coordinate: string
  readonly scope: string
  readonly sourceEventId: string
  readonly template: TemplateV1
}

/**
 * One third-party application's signed registration, as an operator needs to
 * see it: what it is called, where a consent screen sends somebody, which
 * return targets it declared, what it may ever ask for, and whether it is
 * spent.
 *
 * `state` is derived from the revision's own tombstone rather than from the
 * absence of a row: a revoked registration stays readable, and hiding it would
 * make "this app was retired" indistinguishable from "this app never existed".
 */
export interface AppRegistrationAdminRow {
  readonly coordinate: string
  readonly id: string
  readonly repository: string
  readonly name: string
  readonly homepageUrl: string
  readonly redirectUriPatterns: readonly string[]
  readonly scopeProfiles: readonly string[]
  readonly contactPubkey: string
  readonly action: 'register' | 'update' | 'revoke'
  readonly state: 'active' | 'revoked'
  readonly revokedAt: number | null
  readonly originsEventId: string
  readonly previousEventId: string | null
  readonly sourceEventId: string
}

export interface AdminCollection<T> {
  readonly rows: readonly T[]
  /** Computed only after visibility filtering. */
  readonly count: number
}

export interface IdentityAuthorityAdminRow {
  readonly authorityPubkey: string
  readonly issuerCount: number
  /** Signed SAML issuer allowlist size. Counted apart from issuerCount because
   * the two allowlists carry different trust roots: an OIDC issuer publishes
   * its keys under an allowlisted origin, while a SAML issuer pins its own
   * certificates. Collapsing them would report one number an operator cannot
   * act on. */
  readonly samlIssuerCount: number
  readonly scimConfigured: boolean
  readonly sourceEventId: string
}

export interface IdentityBindingAdminRow {
  readonly pubkey: string
  readonly issuer: string
  readonly state: 'active' | 'unbound'
  readonly action: 'bind' | 'rotate' | 'unbind'
  readonly sourceEventId: string
}

export interface IdentityAdmin {
  readonly authority: IdentityAuthorityAdminRow | null
  readonly bindings: AdminCollection<IdentityBindingAdminRow>
}

export interface AdminAuthority {
  readonly level: 'owner' | 'grant' | 'none'
  readonly canGrant: boolean
  readonly canRevoke: boolean
  readonly canPublishWorkflow: boolean
  readonly canPublishTemplate: boolean
  readonly canConfigureCustomerOps: boolean
  readonly canManageApps: boolean
  readonly canViewIdentity: boolean
  readonly grantId: string | null
  /**
   * The viewer's own method narrowing, or null when no active grant narrows by
   * method -- which is what an unscoped grant means everywhere else in the
   * registry, and emphatically NOT "no methods".
   *
   * It is carried so a consent screen can refuse a scope profile the viewer
   * could not delegate. That check can only ever REFUSE: the role gate lives in
   * the coordinator's registry and is not reproduced here, so a profile this
   * client admits is a profile the coordinator still decides on.
   */
  readonly methodScopes: readonly string[] | null
  readonly policy: string | null
  readonly policyEventId: string | null
  readonly coordinator: string | null
  readonly evidenceEventIds: readonly string[]
  readonly complete: boolean
  readonly reason: string | null
}

export interface CustomerOpsConfigRow { readonly sourceEventId: string; readonly data: Record<string, unknown> }
export interface CustomerOpsAdmin {
  readonly routingRules: CustomerOpsConfigRow | null
  readonly slaPolicy: CustomerOpsConfigRow | null
  readonly conversationOrigins: CustomerOpsConfigRow | null
}

export interface AdminSnapshot {
  readonly generationId: string
  readonly repository: string
  readonly organizations: AdminCollection<OrganizationAdminRow>
  readonly teams: AdminCollection<TeamAdminRow>
  readonly grants: AdminCollection<GrantAdminRow>
  readonly workflows: AdminCollection<WorkflowAdminRow>
  readonly templates: AdminCollection<TemplateAdminRow>
  readonly apps: AdminCollection<AppRegistrationAdminRow>
  readonly customerOps: CustomerOpsAdmin
  readonly identity: IdentityAdmin
  readonly viewer: AdminAuthority
  readonly evidence: FreshnessEvidence
}
