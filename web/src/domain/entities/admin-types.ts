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

export interface AdminCollection<T> {
  readonly rows: readonly T[]
  /** Computed only after visibility filtering. */
  readonly count: number
}

export interface IdentityAuthorityAdminRow {
  readonly authorityPubkey: string
  readonly issuerCount: number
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
  readonly canViewIdentity: boolean
  readonly grantId: string | null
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
  readonly customerOps: CustomerOpsAdmin
  readonly identity: IdentityAdmin
  readonly viewer: AdminAuthority
  readonly evidence: FreshnessEvidence
}
