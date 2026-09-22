package protocol

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

// Team-policy wire schemas. Organization, team, and role-grant snapshots are
// kind-30910 collaboration entities; the five security payloads are typed
// kind-1900 operation values in the security domain.
const (
	SchemaOrganizationTeamV1  = "manifest.organization-team.v1"
	SchemaRoleGrantSnapshotV1 = "manifest.role-grant-snapshot.v1"
	SchemaRoleGrantSnapshotV2 = "manifest.role-grant-snapshot.v2"
	SchemaRoleGrantSnapshotV3 = "manifest.role-grant-snapshot.v3"
	SchemaSecurityGrantV1     = "manifest.security-grant.v1"
	SchemaSecurityGrantV2     = "manifest.security-grant.v2"
	// V3 adds exactly one thing: the app-installation block. It is a new schema
	// name rather than an optional field on v2 for the reason the v2/task-scope
	// split already established -- a reader that silently ignored the block
	// would admit an app-scoped grant as an ordinary one, which is the widening
	// this whole workstream exists to prevent. A grant with no installation
	// stays byte-compatible v1 or v2 and keeps its existing scope digest.
	SchemaSecurityGrantV3       = "manifest.security-grant.v3"
	SchemaSecurityRevokeV1      = "manifest.security-revoke.v1"
	SchemaSecurityDelegateV1    = "manifest.security-delegate.v1"
	SchemaSecurityDelegateV2    = "manifest.security-delegate.v2"
	SchemaTeamKeyRotationV1     = "manifest.team-key-rotation.v1"
	SchemaTeamKeyDistributionV1 = "manifest.team-key-distribution.v1"
)

// Frozen team-policy bounds. Identifier and collection limits exist so a
// grant coordinate, which nests a team coordinate inside an organization
// coordinate inside a repository coordinate, stays inside the 512-byte d
// limit. Deeper names fail closed in BuildDValue rather than truncating.
const (
	MaxTeamPolicyIdentifierBytes  = 64
	MaxTeamPolicyDisplayNameBytes = 256
	MaxTeamRepositoryScopes       = 64
	MaxTeamProjectScopes          = 128
	MaxGrantRoles                 = 16
	MaxGrantRepositoryScopes      = 64
	MaxGrantProjectScopes         = 128
	MaxGrantTaskScopes            = 512
	MaxGrantMethodScopes          = 256
	MaxGrantOperationFrontier     = 256
	MaxSecurityReasonBytes        = 512
	MaxTeamKeyCiphertextBytes     = 16 << 10
	MaxTeamKeyRecipients          = 4096

	// MaxDelegatedKeyLifetimeSeconds bounds how far past its issuing event a
	// delegated device key may remain valid.
	MaxDelegatedKeyLifetimeSeconds = 24 * 60 * 60
	// MaxTeamKeyDistributionLifetimeSeconds bounds a key-distribution rumor's
	// replay window.
	MaxTeamKeyDistributionLifetimeSeconds = 24 * 60 * 60
	// MaxSecurityClockSkewSeconds is the maximum tolerated difference between a
	// security-sensitive command's signed instant and a resolver's clock.
	// Deployments may configure a smaller value, never a larger one.
	MaxSecurityClockSkewSeconds = 300
	// MaxGrantDelegationDepth bounds delegation edges after the implicit
	// repository-owner root.
	MaxGrantDelegationDepth = 4
	// MaxTeamHierarchyDepth bounds organization -> team -> subteam ancestry.
	MaxTeamHierarchyDepth = 8
)

// OrganizationVisibility is the closed organization/team visibility vocabulary.
type OrganizationVisibility string

const (
	VisibilityPublic  OrganizationVisibility = "public"
	VisibilityPrivate OrganizationVisibility = "private"
)

func (v OrganizationVisibility) Valid() bool {
	return v == VisibilityPublic || v == VisibilityPrivate
}

// RoleGrantState is the closed grant lifecycle vocabulary. Revocation is
// terminal for a grant ID; reinstating a principal requires a new grant.
type RoleGrantState string

const (
	RoleGrantActive  RoleGrantState = "active"
	RoleGrantRevoked RoleGrantState = "revoked"
)

func (s RoleGrantState) Valid() bool {
	return s == RoleGrantActive || s == RoleGrantRevoked
}

// SecurityRotationReason is the closed reason vocabulary for a group-key epoch
// rotation.
type SecurityRotationReason string

const (
	RotationMembershipChange   SecurityRotationReason = "membership-change"
	RotationDelegatedKeyChange SecurityRotationReason = "delegated-key-change"
	RotationManualRecovery     SecurityRotationReason = "manual-recovery"
)

func (r SecurityRotationReason) Valid() bool {
	switch r {
	case RotationMembershipChange, RotationDelegatedKeyChange, RotationManualRecovery:
		return true
	default:
		return false
	}
}

// GrantRole is the closed signed-role vocabulary. It is a superset of the
// service ACL roles; the service-side mapping is deliberately owned by the
// authorization layer, not by this wire contract.
type GrantRole string

const (
	GrantRoleAdmin              GrantRole = "admin"
	GrantRoleOperator           GrantRole = "operator"
	GrantRoleMaintainer         GrantRole = "maintainer"
	GrantRoleDispatcher         GrantRole = "dispatcher"
	GrantRoleWorker             GrantRole = "worker"
	GrantRoleReviewer           GrantRole = "reviewer"
	GrantRoleReadOnly           GrantRole = "read-only"
	GrantRoleOrganizationOwner  GrantRole = "organization-owner"
	GrantRoleOrganizationAdmin  GrantRole = "organization-admin"
	GrantRoleTeamLead           GrantRole = "team-lead"
	GrantRoleTeamMember         GrantRole = "team-member"
	GrantRoleTeamGuest          GrantRole = "team-guest"
	GrantRoleTriager            GrantRole = "triager"
	GrantRoleIntegrationBot     GrantRole = "integration-bot"
	GrantRoleNotificationWorker GrantRole = "notification-worker"
)

var grantRoles = map[GrantRole]struct{}{
	GrantRoleAdmin: {}, GrantRoleOperator: {}, GrantRoleMaintainer: {},
	GrantRoleDispatcher: {}, GrantRoleWorker: {}, GrantRoleReviewer: {},
	GrantRoleReadOnly: {}, GrantRoleOrganizationOwner: {},
	GrantRoleOrganizationAdmin: {}, GrantRoleTeamLead: {},
	GrantRoleTeamMember: {}, GrantRoleTeamGuest: {}, GrantRoleTriager: {},
	GrantRoleIntegrationBot: {}, GrantRoleNotificationWorker: {},
}

func (r GrantRole) Valid() bool {
	_, ok := grantRoles[r]
	return ok
}

// Grantable reports whether a signed grant may name this role. Organization
// ownership is an implicit authority derived from the anchor repository's
// owner; synthesizing it into a signed grant would let a grant manufacture the
// authority that authorizes grants.
func (r GrantRole) Grantable() bool {
	return r.Valid() && r != GrantRoleOrganizationOwner
}

// GrantRoles returns the complete sorted signed-role vocabulary so consumers
// and documentation can be checked against it rather than a hand-kept copy.
func GrantRoles() []GrantRole {
	out := make([]GrantRole, 0, len(grantRoles))
	for role := range grantRoles {
		out = append(out, role)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TeamGroupKeyEpochRef pins the current private-team group-key epoch to the
// exact rotation operation that committed it.
type TeamGroupKeyEpochRef struct {
	Epoch           uint64 `json:"epoch"`
	RotationEventID string `json:"rotation_event_id"`
}

// OrganizationTeamV1 is the typed payload shared by organization and team
// kind-30910 entities. Both are authored by the anchor repository owner; a
// delegated key can never author one.
type OrganizationTeamV1 struct {
	Schema               string                 `json:"schema"`
	ID                   string                 `json:"id"`
	DisplayName          string                 `json:"display_name"`
	AuthorityRepository  string                 `json:"authority_repository"`
	Organization         string                 `json:"organization,omitempty"`
	Parent               string                 `json:"parent,omitempty"`
	Visibility           OrganizationVisibility `json:"visibility"`
	RepositoryScopes     []string               `json:"repository_scopes"`
	ProjectScopes        []string               `json:"project_scopes,omitempty"`
	Policy               string                 `json:"policy"`
	PolicyEventID        string                 `json:"policy_event_id"`
	CurrentGroupKeyEpoch *TeamGroupKeyEpochRef  `json:"current_group_key_epoch,omitempty"`
}

// RoleGrantSnapshotV1 is the typed payload of a kind-30910 role-grant snapshot.
// It is a projection of the append-only security operation DAG signed by the
// coordination epoch authority; it never confers authority by itself.
type RoleGrantSnapshotV1 struct {
	Schema           string         `json:"schema"`
	Team             string         `json:"team"`
	Principal        string         `json:"principal"`
	GrantID          string         `json:"grant_id"`
	State            RoleGrantState `json:"state"`
	Roles            []GrantRole    `json:"roles"`
	RepositoryScopes []string       `json:"repository_scopes"`
	ProjectScopes    []string       `json:"project_scopes,omitempty"`
	TaskScopes       []string       `json:"task_scopes,omitempty"`
	MethodScopes     []string       `json:"method_scopes,omitempty"`
	WorkerIdentity   string         `json:"worker_identity,omitempty"`
	ReviewerIdentity string         `json:"reviewer_identity,omitempty"`
	DelegatedKey     string         `json:"delegated_key,omitempty"`
	ExpiresAt        *int64         `json:"expires_at,omitempty"`
	ParentGrantID    string         `json:"parent_grant_id,omitempty"`
	// App is present exactly on an app installation and requires v3.
	App                    *GrantAppInstallationV1 `json:"app,omitempty"`
	Policy                 string                  `json:"policy"`
	PolicyEventID          string                  `json:"policy_event_id"`
	GrantOperationFrontier []string                `json:"grant_operation_frontier"`
}

// SecurityGrantOperationV1 is the typed `security/grant` value. Its outer event
// ID is the immutable grant ID; duplicating it in content would be a hash
// self-reference and is forbidden.
type SecurityGrantOperationV1 struct {
	Schema           string      `json:"schema"`
	Team             string      `json:"team"`
	Principal        string      `json:"principal"`
	Roles            []GrantRole `json:"roles"`
	RepositoryScopes []string    `json:"repository_scopes"`
	ProjectScopes    []string    `json:"project_scopes,omitempty"`
	TaskScopes       []string    `json:"task_scopes,omitempty"`
	MethodScopes     []string    `json:"method_scopes,omitempty"`
	WorkerIdentity   string      `json:"worker_identity,omitempty"`
	ReviewerIdentity string      `json:"reviewer_identity,omitempty"`
	DelegatedKey     string      `json:"delegated_key,omitempty"`
	ExpiresAt        *int64      `json:"expires_at,omitempty"`
	ParentGrantID    string      `json:"parent_grant_id,omitempty"`
	DelegateEventID  string      `json:"delegate_event_id,omitempty"`
	// App is present exactly on an app installation and requires v3.
	App *GrantAppInstallationV1 `json:"app,omitempty"`
}

// SecurityRevokeOperationV1 is the typed `security/revoke` value.
type SecurityRevokeOperationV1 struct {
	Schema  string `json:"schema"`
	Team    string `json:"team"`
	GrantID string `json:"grant_id"`
	Reason  string `json:"reason,omitempty"`
}

// SecurityDelegateOperationV1 is the typed `security/delegate` value. It is a
// scoped proposal signed by the parent principal or its certified delegated
// key. It never activates a grant on its own.
type SecurityDelegateOperationV1 struct {
	Schema           string      `json:"schema"`
	Team             string      `json:"team"`
	ParentGrantID    string      `json:"parent_grant_id"`
	Principal        string      `json:"principal"`
	Roles            []GrantRole `json:"roles"`
	RepositoryScopes []string    `json:"repository_scopes"`
	ProjectScopes    []string    `json:"project_scopes,omitempty"`
	TaskScopes       []string    `json:"task_scopes,omitempty"`
	MethodScopes     []string    `json:"method_scopes,omitempty"`
	WorkerIdentity   string      `json:"worker_identity,omitempty"`
	ReviewerIdentity string      `json:"reviewer_identity,omitempty"`
	DelegatedKey     string      `json:"delegated_key,omitempty"`
	ExpiresAt        *int64      `json:"expires_at,omitempty"`
}

// TeamKeyRotationV1 is the typed `security/key-rotate` value. It is public
// metadata: it commits to an epoch and to the digest of the authorized
// recipient set without disclosing the membership itself.
type TeamKeyRotationV1 struct {
	Schema                  string                 `json:"schema"`
	Team                    string                 `json:"team"`
	Epoch                   uint64                 `json:"epoch"`
	PreviousRotationEventID string                 `json:"previous_rotation_event_id,omitempty"`
	Reason                  SecurityRotationReason `json:"reason"`
	RecipientDigest         string                 `json:"recipient_digest"`
	RecipientCount          uint32                 `json:"recipient_count"`
}

// TeamKeyDistributionV1 is the typed `security/key-distribute` value. It is an
// inner rumor delivered only inside NIP-59 gift wrap; publishing it directly is
// a contract violation. The epoch key appears exclusively as a NIP-44 payload
// encrypted to the recipient.
type TeamKeyDistributionV1 struct {
	Schema          string `json:"schema"`
	Team            string `json:"team"`
	Epoch           uint64 `json:"epoch"`
	RotationEventID string `json:"rotation_event_id"`
	Recipient       string `json:"recipient"`
	KeyCiphertext   string `json:"key_ciphertext"`
	NotAfter        int64  `json:"not_after"`
}

// SecurityOperationPayload is the closed set of typed security-domain values.
// The unexported marker keeps the set closed outside this package.
type SecurityOperationPayload interface {
	// SecurityOperation reports the operation name this payload belongs to.
	SecurityOperation() OperationName
	// TeamCoordinate reports the single team the payload acts on.
	TeamCoordinate() string
	isSecurityOperationPayload()
}

func (SecurityGrantOperationV1) isSecurityOperationPayload()    {}
func (SecurityRevokeOperationV1) isSecurityOperationPayload()   {}
func (SecurityDelegateOperationV1) isSecurityOperationPayload() {}
func (TeamKeyRotationV1) isSecurityOperationPayload()           {}
func (TeamKeyDistributionV1) isSecurityOperationPayload()       {}

func (SecurityGrantOperationV1) SecurityOperation() OperationName { return OpSecurityGrant }
func (SecurityRevokeOperationV1) SecurityOperation() OperationName {
	return OpSecurityRevoke
}
func (SecurityDelegateOperationV1) SecurityOperation() OperationName {
	return OpSecurityDelegate
}
func (TeamKeyRotationV1) SecurityOperation() OperationName { return OpSecurityKeyRotate }
func (TeamKeyDistributionV1) SecurityOperation() OperationName {
	return OpSecurityKeyDistribute
}

func (p SecurityGrantOperationV1) TeamCoordinate() string    { return p.Team }
func (p SecurityRevokeOperationV1) TeamCoordinate() string   { return p.Team }
func (p SecurityDelegateOperationV1) TeamCoordinate() string { return p.Team }
func (p TeamKeyRotationV1) TeamCoordinate() string           { return p.Team }
func (p TeamKeyDistributionV1) TeamCoordinate() string       { return p.Team }

// TeamKeyRecipientDigest is the normative commitment a key rotation publishes
// instead of the membership list: SHA-256 over the decimal epoch and each
// sorted lowercase recipient key, every component followed by one LF byte.
func TeamKeyRecipientDigest(epoch uint64, recipients []string) string {
	sorted := append([]string(nil), recipients...)
	sort.Strings(sorted)
	h := sha256.New()
	fmt.Fprintf(h, "%d\n", epoch)
	for _, recipient := range sorted {
		h.Write([]byte(strings.ToLower(recipient)))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// GrantScopeDigest is the deterministic commitment to one grant's effective
// capability surface. It is the identity a projection compares and a delegation
// hop narrows; it contains no key material.
func GrantScopeDigest(roles []GrantRole, repositoryScopes, projectScopes, taskScopes, methodScopes []string, workerIdentity, reviewerIdentity string) string {
	return GrantScopeDigestWithApp(roles, repositoryScopes, projectScopes, taskScopes, methodScopes, workerIdentity, reviewerIdentity, nil)
}

// GrantScopeDigestWithApp is the same commitment extended to cover an app
// installation. A grant with no installation produces the identical bytes
// GrantScopeDigest always produced, so every existing projection compares equal
// and no migration is needed; an installation adds one section, so two grants
// differing only in which app holds them can never share an identity.
func GrantScopeDigestWithApp(roles []GrantRole, repositoryScopes, projectScopes, taskScopes, methodScopes []string, workerIdentity, reviewerIdentity string, app *GrantAppInstallationV1) string {
	h := sha256.New()
	writeDigestSection(h, "roles", grantRoleStrings(roles))
	writeDigestSection(h, "repository_scopes", repositoryScopes)
	writeDigestSection(h, "project_scopes", projectScopes)
	// Preserve the v1 commitment byte-for-byte when no v2 task scope exists.
	if len(taskScopes) != 0 {
		writeDigestSection(h, "task_scopes", taskScopes)
	}
	writeDigestSection(h, "method_scopes", methodScopes)
	writeDigestSection(h, "worker_identity", []string{workerIdentity})
	writeDigestSection(h, "reviewer_identity", []string{reviewerIdentity})
	// Preserve the v1/v2 commitment byte-for-byte when the grant installs no app.
	if app != nil {
		writeDigestSection(h, "app_installation", []string{
			app.AppCoordinate, app.AppEventID, AppScopeProfileList(app.ScopeProfiles),
			app.ChallengeEventID, app.InstallerPubKey,
		})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// GrantOperationFrontierDigest is the commitment to a team's security-DAG
// frontier. It uses the same shape as the task frontier digest so one reader
// can verify either without a second convention.
func GrantOperationFrontierDigest(frontier []string) string {
	sorted := append([]string(nil), frontier...)
	sort.Strings(sorted)
	return FrontierDigest(sorted)
}

// TeamKeyDelivery names one recipient and the inner key-distribution event
// prepared for them. It never carries key bytes.
type TeamKeyDelivery struct {
	Recipient    string `json:"recipient"`
	InnerEventID string `json:"inner_event_id"`
}

// TeamKeyDistributionCommitment is the deterministic commitment over a rotation
// and its sorted (recipient, inner event) deliveries. It lets a reader prove
// every authorized recipient was addressed without learning any key.
func TeamKeyDistributionCommitment(rotationEventID string, deliveries []TeamKeyDelivery) string {
	sorted := append([]TeamKeyDelivery(nil), deliveries...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Recipient != sorted[j].Recipient {
			return sorted[i].Recipient < sorted[j].Recipient
		}
		return sorted[i].InnerEventID < sorted[j].InnerEventID
	})
	h := sha256.New()
	h.Write([]byte(strings.ToLower(rotationEventID)))
	h.Write([]byte{'\n'})
	for _, delivery := range sorted {
		h.Write([]byte(strings.ToLower(delivery.Recipient)))
		h.Write([]byte{'\t'})
		h.Write([]byte(strings.ToLower(delivery.InnerEventID)))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func rawJSONHasField(raw json.RawMessage, name string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	_, ok := fields[name]
	return ok
}

func writeDigestSection(h io.Writer, name string, values []string) {
	fmt.Fprintf(h, "%s\n", name)
	for _, value := range values {
		if value == "" {
			continue
		}
		h.Write([]byte(value))
		h.Write([]byte{'\n'})
	}
	h.Write([]byte{'\x00'})
}

func grantRoleStrings(roles []GrantRole) []string {
	out := make([]string, len(roles))
	for index, role := range roles {
		out[index] = string(role)
	}
	return out
}

// ParseOrganizationCoordinate decomposes a kind-30910 organization coordinate
// into its anchor repository coordinate and organization ID.
func ParseOrganizationCoordinate(coordinate string) (anchorRepository, organizationID string, err error) {
	_, scope, id, err := parseEntityCoordinate(coordinate, EntityOrganization)
	if err != nil {
		return "", "", err
	}
	if err := validateRepositoryCoordinate(scope); err != nil {
		return "", "", fmt.Errorf("organization coordinate scope: %w", err)
	}
	if !teamPolicyIdentifier(id) {
		return "", "", fmt.Errorf("organization coordinate id is not a canonical identifier")
	}
	return scope, id, nil
}

// ParseTeamCoordinate decomposes a kind-30910 team coordinate into its owning
// organization coordinate and team ID.
func ParseTeamCoordinate(coordinate string) (organizationCoordinate, teamID string, err error) {
	_, scope, id, err := parseEntityCoordinate(coordinate, EntityTeam)
	if err != nil {
		return "", "", err
	}
	if _, _, err := ParseOrganizationCoordinate(scope); err != nil {
		return "", "", fmt.Errorf("team coordinate scope: %w", err)
	}
	if !teamPolicyIdentifier(id) {
		return "", "", fmt.Errorf("team coordinate id is not a canonical identifier")
	}
	return scope, id, nil
}

// TeamAnchorRepository returns the kind-30617 repository a team coordinate is
// ultimately rooted in. Every security operation acting on that team must pin
// that repository and its policy.
func TeamAnchorRepository(teamCoordinate string) (string, error) {
	organization, _, err := ParseTeamCoordinate(teamCoordinate)
	if err != nil {
		return "", err
	}
	repository, _, err := ParseOrganizationCoordinate(organization)
	if err != nil {
		return "", err
	}
	return repository, nil
}

// parseEntityCoordinate decomposes a kind-30910 collaboration-entity coordinate
// into the author that signed it and the scope/id its d value names. The author
// is parts[1], which coordinateKind has already proven is a lowercase-hex public
// key, so callers that must check authorship no longer re-split the coordinate
// to recover it.
func parseEntityCoordinate(coordinate string, entityType EntityType) (author, scope, id string, err error) {
	namespace, ok := entityType.Namespace()
	if !ok {
		return "", "", "", fmt.Errorf("unknown entity type %q", entityType)
	}
	parts := strings.SplitN(coordinate, ":", 3)
	kind, err := coordinateKind(coordinate)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid %s coordinate", entityType)
	}
	if kind != KindCollaborationEntity {
		return "", "", "", fmt.Errorf("%s coordinate must use kind %d", entityType, KindCollaborationEntity)
	}
	value, err := ParseDValue(parts[2])
	if err != nil {
		return "", "", "", fmt.Errorf("%s coordinate d value: %w", entityType, err)
	}
	if value.Namespace != namespace {
		return "", "", "", fmt.Errorf("%s coordinate must use the %q namespace", entityType, namespace)
	}
	return parts[1], value.Scope, value.ID, nil
}

// parseOwnerScopedEntityCoordinate decomposes a per-repository singleton entity
// coordinate whose only legitimate author is the owner of the repository it is
// scoped to, and proves that authorship. It backs the policy coordinate parsers
// (abuse budget, SLA, retention, conversation origins, intake configuration)
// that were previously six near-identical copies. Notification preferences is
// deliberately not one of them: its coordinate is authored by the preference
// owner, who is any repository member, not the repository owner.
func parseOwnerScopedEntityCoordinate(coordinate string, entityType EntityType, entityID string) (owner, repository string, err error) {
	author, repository, id, err := parseEntityCoordinate(coordinate, entityType)
	if err != nil {
		return "", "", err
	}
	if id != entityID {
		return "", "", fmt.Errorf("%s coordinate id must be %s", entityType, entityID)
	}
	owner, err = RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", "", err
	}
	if author != owner {
		return "", "", fmt.Errorf("%s coordinate author is not the repository owner", entityType)
	}
	return owner, repository, nil
}

// CanonicalOrganizationTeamV1 validates and normalizes an organization or team
// payload for the given entity type.
func CanonicalOrganizationTeamV1(input OrganizationTeamV1, entityType EntityType) (OrganizationTeamV1, error) {
	if entityType != EntityOrganization && entityType != EntityTeam {
		return OrganizationTeamV1{}, fmt.Errorf("entity type %q is not an organization or team", entityType)
	}
	payload := input
	if payload.Schema != SchemaOrganizationTeamV1 {
		return OrganizationTeamV1{}, fmt.Errorf("organization/team schema must be %s", SchemaOrganizationTeamV1)
	}
	if !teamPolicyIdentifier(payload.ID) {
		return OrganizationTeamV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxTeamPolicyIdentifierBytes)
	}
	if !teamPolicyDisplayName(payload.DisplayName) {
		return OrganizationTeamV1{}, fmt.Errorf("display_name must be canonical non-empty UTF-8 no longer than %d bytes", MaxTeamPolicyDisplayNameBytes)
	}
	if err := validateRepositoryCoordinate(payload.AuthorityRepository); err != nil {
		return OrganizationTeamV1{}, fmt.Errorf("authority_repository: %w", err)
	}

	switch entityType {
	case EntityOrganization:
		if payload.Organization != "" {
			return OrganizationTeamV1{}, fmt.Errorf("organization entities forbid an organization reference")
		}
		if payload.Parent != "" {
			return OrganizationTeamV1{}, fmt.Errorf("organization entities forbid a parent; they are hierarchy roots")
		}
		// A private organization would need an organization-level group-key
		// lineage, and this contract revision defines rotation only for teams.
		// Refusing it keeps the epoch reference honest instead of accepting a
		// visibility no rotation path can enforce.
		if payload.Visibility != VisibilityPublic {
			return OrganizationTeamV1{}, fmt.Errorf("organization visibility must be %q in this contract revision; express privacy through private teams", VisibilityPublic)
		}
	case EntityTeam:
		organizationRepository, _, err := ParseOrganizationCoordinate(payload.Organization)
		if err != nil {
			return OrganizationTeamV1{}, fmt.Errorf("organization: %w", err)
		}
		if organizationRepository != payload.AuthorityRepository {
			return OrganizationTeamV1{}, fmt.Errorf("authority_repository must equal the organization's anchor repository")
		}
		if payload.Parent == "" {
			return OrganizationTeamV1{}, fmt.Errorf("team parent is required")
		}
		if payload.Parent != payload.Organization {
			parentOrganization, _, err := ParseTeamCoordinate(payload.Parent)
			if err != nil {
				return OrganizationTeamV1{}, fmt.Errorf("parent must be the owning organization or a team coordinate: %w", err)
			}
			if parentOrganization != payload.Organization {
				return OrganizationTeamV1{}, fmt.Errorf("parent team must belong to the same organization")
			}
		}
		if !payload.Visibility.Valid() {
			return OrganizationTeamV1{}, fmt.Errorf("visibility must be %q or %q", VisibilityPublic, VisibilityPrivate)
		}
	}

	repositoryScopes, err := canonicalCoordinateSet("repository_scopes", payload.RepositoryScopes, MaxTeamRepositoryScopes, KindRepositoryAnnouncement)
	if err != nil {
		return OrganizationTeamV1{}, err
	}
	if len(repositoryScopes) == 0 {
		return OrganizationTeamV1{}, fmt.Errorf("repository_scopes must not be empty")
	}
	if !containsString(repositoryScopes, payload.AuthorityRepository) {
		return OrganizationTeamV1{}, fmt.Errorf("repository_scopes must contain the authority repository")
	}
	payload.RepositoryScopes = repositoryScopes

	projectScopes, err := canonicalCoordinateSet("project_scopes", payload.ProjectScopes, MaxTeamProjectScopes, KindCollaborationEntity)
	if err != nil {
		return OrganizationTeamV1{}, err
	}
	for _, scope := range projectScopes {
		if _, _, _, err := parseEntityCoordinate(scope, EntityProject); err != nil {
			return OrganizationTeamV1{}, fmt.Errorf("project_scopes: %w", err)
		}
	}
	payload.ProjectScopes = projectScopes

	if err := validatePolicyCoordinate(payload.Policy, payload.AuthorityRepository); err != nil {
		return OrganizationTeamV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return OrganizationTeamV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}

	switch payload.Visibility {
	case VisibilityPrivate:
		if payload.CurrentGroupKeyEpoch == nil {
			return OrganizationTeamV1{}, fmt.Errorf("private teams require current_group_key_epoch")
		}
		if payload.CurrentGroupKeyEpoch.Epoch == 0 {
			return OrganizationTeamV1{}, fmt.Errorf("current_group_key_epoch.epoch must be positive")
		}
		if !lowerHexID(payload.CurrentGroupKeyEpoch.RotationEventID) {
			return OrganizationTeamV1{}, fmt.Errorf("current_group_key_epoch.rotation_event_id must be a lowercase event ID")
		}
	default:
		if payload.CurrentGroupKeyEpoch != nil {
			return OrganizationTeamV1{}, fmt.Errorf("public entities forbid current_group_key_epoch")
		}
	}
	return payload, nil
}

// BuildOrganizationEntity constructs the kind-30910 organization entity. Its
// generic scope is the anchor repository coordinate and its generic ID is the
// organization ID, so d is org:<encoded-repository>:<organization-id>.
func BuildOrganizationEntity(payload OrganizationTeamV1) (CollaborationEntity, error) {
	canonical, err := CanonicalOrganizationTeamV1(payload, EntityOrganization)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityOrganization, canonical.AuthorityRepository, canonical.ID, canonical)
}

// BuildTeamEntity constructs the kind-30910 team entity. Its generic scope is
// the owning organization coordinate and its generic ID is the team ID, so d is
// team:<encoded-organization-coordinate>:<team-id>.
func BuildTeamEntity(payload OrganizationTeamV1) (CollaborationEntity, error) {
	canonical, err := CanonicalOrganizationTeamV1(payload, EntityTeam)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityTeam, canonical.Organization, canonical.ID, canonical)
}

// DecodeOrganizationTeam strictly decodes an organization or team entity and
// proves that its generic identity agrees with its typed payload.
func DecodeOrganizationTeam(entity CollaborationEntity) (OrganizationTeamV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return OrganizationTeamV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityOrganization && entity.Type != EntityTeam {
		return OrganizationTeamV1{}, fmt.Errorf("entity is not an organization or team")
	}
	var payload OrganizationTeamV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return OrganizationTeamV1{}, fmt.Errorf("decode organization/team: %w", err)
	}
	canonical, err := CanonicalOrganizationTeamV1(payload, entity.Type)
	if err != nil {
		return OrganizationTeamV1{}, err
	}
	expectedScope := canonical.AuthorityRepository
	if entity.Type == EntityTeam {
		expectedScope = canonical.Organization
	}
	if entity.Scope != expectedScope || entity.ID != canonical.ID {
		return OrganizationTeamV1{}, fmt.Errorf("%s entity identity does not match data", entity.Type)
	}
	return canonical, nil
}

// CanonicalRoleGrantSnapshotV1 validates and normalizes a role-grant snapshot.
func CanonicalRoleGrantSnapshotV1(input RoleGrantSnapshotV1) (RoleGrantSnapshotV1, error) {
	payload := input
	if payload.Schema != SchemaRoleGrantSnapshotV1 && payload.Schema != SchemaRoleGrantSnapshotV2 && payload.Schema != SchemaRoleGrantSnapshotV3 {
		return RoleGrantSnapshotV1{}, fmt.Errorf("role grant snapshot schema must be %s, %s, or %s", SchemaRoleGrantSnapshotV1, SchemaRoleGrantSnapshotV2, SchemaRoleGrantSnapshotV3)
	}
	if payload.Schema == SchemaRoleGrantSnapshotV1 && len(payload.TaskScopes) != 0 {
		return RoleGrantSnapshotV1{}, fmt.Errorf("task_scopes require %s", SchemaRoleGrantSnapshotV2)
	}
	anchorRepository, err := TeamAnchorRepository(payload.Team)
	if err != nil {
		return RoleGrantSnapshotV1{}, fmt.Errorf("team: %w", err)
	}
	if !lowerHexID(payload.Principal) {
		return RoleGrantSnapshotV1{}, fmt.Errorf("principal must be a lowercase public key")
	}
	if !lowerHexID(payload.GrantID) {
		return RoleGrantSnapshotV1{}, fmt.Errorf("grant_id must be the lowercase event ID of the security/grant that created it")
	}
	if !payload.State.Valid() {
		return RoleGrantSnapshotV1{}, fmt.Errorf("state must be %q or %q", RoleGrantActive, RoleGrantRevoked)
	}
	roles, err := canonicalGrantRoles(payload.Roles)
	if err != nil {
		return RoleGrantSnapshotV1{}, err
	}
	payload.Roles = roles

	scopes, err := canonicalGrantScopes(grantScopeInput{
		repositoryScopes: payload.RepositoryScopes,
		projectScopes:    payload.ProjectScopes,
		taskScopes:       payload.TaskScopes,
		methodScopes:     payload.MethodScopes,
		workerIdentity:   payload.WorkerIdentity,
		reviewerIdentity: payload.ReviewerIdentity,
		delegatedKey:     payload.DelegatedKey,
		expiresAt:        payload.ExpiresAt,
	})
	if err != nil {
		return RoleGrantSnapshotV1{}, err
	}
	payload.RepositoryScopes = scopes.repositoryScopes
	payload.ProjectScopes = scopes.projectScopes
	payload.TaskScopes = scopes.taskScopes
	payload.MethodScopes = scopes.methodScopes

	if err := validateGrantAppInstallation(payload.Schema == SchemaRoleGrantSnapshotV3, payload.App, payload.Roles, payload.MethodScopes, payload.ParentGrantID, "role grant snapshot"); err != nil {
		return RoleGrantSnapshotV1{}, err
	}
	if payload.App != nil {
		app, appErr := CanonicalGrantAppInstallationV1(*payload.App)
		if appErr != nil {
			return RoleGrantSnapshotV1{}, fmt.Errorf("role grant snapshot app: %w", appErr)
		}
		if app.InstallerPubKey == payload.Principal {
			return RoleGrantSnapshotV1{}, fmt.Errorf("role grant snapshot app installer must differ from the installed principal")
		}
		payload.App = &app
	}
	if payload.ParentGrantID != "" {
		if !lowerHexID(payload.ParentGrantID) {
			return RoleGrantSnapshotV1{}, fmt.Errorf("parent_grant_id must be a lowercase event ID")
		}
		if payload.ParentGrantID == payload.GrantID {
			return RoleGrantSnapshotV1{}, fmt.Errorf("parent_grant_id must differ from grant_id")
		}
	}
	if err := validatePolicyCoordinate(payload.Policy, anchorRepository); err != nil {
		return RoleGrantSnapshotV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return RoleGrantSnapshotV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	frontier, err := canonicalEventIDSet("grant_operation_frontier", payload.GrantOperationFrontier, MaxGrantOperationFrontier)
	if err != nil {
		return RoleGrantSnapshotV1{}, err
	}
	if len(frontier) == 0 {
		return RoleGrantSnapshotV1{}, fmt.Errorf("grant_operation_frontier must not be empty")
	}
	payload.GrantOperationFrontier = frontier
	return payload, nil
}

// BuildRoleGrantSnapshotEntity constructs the kind-30910 grant entity. Its
// generic scope is the team coordinate and its generic ID is the principal, so
// d is grant:<encoded-team-coordinate>:<principal-pubkey>.
func BuildRoleGrantSnapshotEntity(payload RoleGrantSnapshotV1) (CollaborationEntity, error) {
	if len(payload.TaskScopes) != 0 && payload.Schema == SchemaRoleGrantSnapshotV1 {
		payload.Schema = SchemaRoleGrantSnapshotV2
	}
	canonical, err := CanonicalRoleGrantSnapshotV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityRoleGrantSnapshot, canonical.Team, canonical.Principal, canonical)
}

// DecodeRoleGrantSnapshot strictly decodes a role-grant snapshot entity and
// proves that its generic identity agrees with its typed payload.
func DecodeRoleGrantSnapshot(entity CollaborationEntity) (RoleGrantSnapshotV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return RoleGrantSnapshotV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityRoleGrantSnapshot {
		return RoleGrantSnapshotV1{}, fmt.Errorf("entity is not a role grant snapshot")
	}
	var payload RoleGrantSnapshotV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return RoleGrantSnapshotV1{}, fmt.Errorf("decode role grant snapshot: %w", err)
	}
	if payload.Schema == SchemaRoleGrantSnapshotV1 && rawJSONHasField(entity.Data, "task_scopes") {
		return RoleGrantSnapshotV1{}, fmt.Errorf("task_scopes require %s", SchemaRoleGrantSnapshotV2)
	}
	canonical, err := CanonicalRoleGrantSnapshotV1(payload)
	if err != nil {
		return RoleGrantSnapshotV1{}, err
	}
	if entity.Scope != canonical.Team || entity.ID != canonical.Principal {
		return RoleGrantSnapshotV1{}, fmt.Errorf("role grant snapshot entity identity does not match data")
	}
	return canonical, nil
}

// DecodeSecurityOperation strictly decodes the typed value of a security-domain
// operation. createdAt is the outer event's signed instant; it is required
// because a delegated key's lifetime and a distribution's replay window are
// defined relative to their issuing event.
func DecodeSecurityOperation(operation Operation, createdAt int64) (SecurityOperationPayload, error) {
	local := operation
	payload, _, err := CanonicalSecurityOperationPayload(&local, createdAt)
	return payload, err
}

// CanonicalSecurityOperationPayload validates a security-domain operation
// envelope together with its typed value and returns the canonical value bytes.
func CanonicalSecurityOperationPayload(operation *Operation, createdAt int64) (SecurityOperationPayload, json.RawMessage, error) {
	if operation == nil {
		return nil, nil, fmt.Errorf("operation is nil")
	}
	if operation.Domain != DomainSecurity {
		return nil, nil, fmt.Errorf("operation %q is not a security operation", operation.Op)
	}
	if createdAt <= 0 {
		return nil, nil, fmt.Errorf("security operations require a positive created_at")
	}
	if operation.TaskID != "" || operation.BaseCheckpoint != "" || operation.Field != "" ||
		operation.ElementID != "" || len(operation.ObservedAdds) != 0 || operation.EdgeID != "" ||
		operation.Edge != nil {
		return nil, nil, fmt.Errorf("security operations forbid task-only selectors")
	}
	if operation.Import != nil {
		return nil, nil, fmt.Errorf("security operations forbid import metadata")
	}
	if len(operation.Parents) > MaxParents || !sortedUniqueHexIDs(operation.Parents) {
		return nil, nil, fmt.Errorf("security operation parents must be at most %d sorted unique event IDs", MaxParents)
	}
	if len(operation.Targets) != 1 {
		return nil, nil, fmt.Errorf("security operations require exactly one team target")
	}
	team := operation.Targets[0]
	anchorRepository, err := TeamAnchorRepository(team)
	if err != nil {
		return nil, nil, fmt.Errorf("security target: %w", err)
	}
	if operation.Repository != anchorRepository {
		return nil, nil, fmt.Errorf("security operation repository must be the team's anchor repository")
	}
	if operation.Grant != "" && !containsString(operation.Parents, operation.Grant) {
		return nil, nil, fmt.Errorf("security operation grant reference must also be a causal parent")
	}

	var payload SecurityOperationPayload
	switch operation.Op {
	case OpSecurityGrant:
		payload, err = canonicalSecurityGrant(operation, team, createdAt)
	case OpSecurityRevoke:
		payload, err = canonicalSecurityRevoke(operation, team)
	case OpSecurityDelegate:
		payload, err = canonicalSecurityDelegate(operation, team, createdAt)
	case OpSecurityKeyRotate:
		payload, err = canonicalTeamKeyRotation(operation, team)
	case OpSecurityKeyDistribute:
		payload, err = canonicalTeamKeyDistribution(operation, team, createdAt)
	default:
		return nil, nil, fmt.Errorf("unknown security operation %q", operation.Op)
	}
	if err != nil {
		return nil, nil, err
	}
	canonical, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("encode security operation value: %w", err)
	}
	return payload, canonical, nil
}

func canonicalSecurityGrant(operation *Operation, team string, createdAt int64) (SecurityOperationPayload, error) {
	var payload SecurityGrantOperationV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return nil, fmt.Errorf("decode security/grant value: %w", err)
	}
	if payload.Schema != SchemaSecurityGrantV1 && payload.Schema != SchemaSecurityGrantV2 && payload.Schema != SchemaSecurityGrantV3 {
		return nil, fmt.Errorf("security/grant schema must be %s, %s, or %s", SchemaSecurityGrantV1, SchemaSecurityGrantV2, SchemaSecurityGrantV3)
	}
	if payload.Schema == SchemaSecurityGrantV1 && rawJSONHasField(operation.Value, "task_scopes") {
		return nil, fmt.Errorf("security/grant task_scopes require %s", SchemaSecurityGrantV2)
	}
	if payload.Schema != SchemaSecurityGrantV3 && rawJSONHasField(operation.Value, "app") {
		return nil, fmt.Errorf("security/grant app installations require %s", SchemaSecurityGrantV3)
	}
	if payload.Team != team {
		return nil, fmt.Errorf("security/grant team must equal the operation target")
	}
	if !lowerHexID(payload.Principal) {
		return nil, fmt.Errorf("security/grant principal must be a lowercase public key")
	}
	roles, err := canonicalGrantRoles(payload.Roles)
	if err != nil {
		return nil, err
	}
	payload.Roles = roles
	scopes, err := canonicalGrantScopes(grantScopeInput{
		repositoryScopes: payload.RepositoryScopes,
		projectScopes:    payload.ProjectScopes,
		taskScopes:       payload.TaskScopes,
		methodScopes:     payload.MethodScopes,
		workerIdentity:   payload.WorkerIdentity,
		reviewerIdentity: payload.ReviewerIdentity,
		delegatedKey:     payload.DelegatedKey,
		expiresAt:        payload.ExpiresAt,
	})
	if err != nil {
		return nil, err
	}
	payload.RepositoryScopes = scopes.repositoryScopes
	payload.ProjectScopes = scopes.projectScopes
	payload.TaskScopes = scopes.taskScopes
	payload.MethodScopes = scopes.methodScopes
	if err := validateDelegatedKeyLifetime(payload.DelegatedKey, payload.ExpiresAt, createdAt); err != nil {
		return nil, fmt.Errorf("security/grant: %w", err)
	}
	if (payload.ParentGrantID == "") != (payload.DelegateEventID == "") {
		return nil, fmt.Errorf("security/grant requires parent_grant_id and delegate_event_id together")
	}
	if payload.ParentGrantID != "" {
		if !lowerHexID(payload.ParentGrantID) || !lowerHexID(payload.DelegateEventID) {
			return nil, fmt.Errorf("security/grant parent_grant_id and delegate_event_id must be lowercase event IDs")
		}
		if payload.ParentGrantID == payload.DelegateEventID {
			return nil, fmt.Errorf("security/grant parent_grant_id must differ from delegate_event_id")
		}
		for _, reference := range []struct{ name, id string }{
			{"parent_grant_id", payload.ParentGrantID},
			{"delegate_event_id", payload.DelegateEventID},
		} {
			if !containsString(operation.Parents, reference.id) {
				return nil, fmt.Errorf("security/grant %s must also be a causal parent", reference.name)
			}
		}
	}
	if err := validateGrantAppInstallation(payload.Schema == SchemaSecurityGrantV3, payload.App, payload.Roles, payload.MethodScopes, payload.ParentGrantID, "security/grant"); err != nil {
		return nil, err
	}
	if payload.App != nil {
		app, appErr := CanonicalGrantAppInstallationV1(*payload.App)
		if appErr != nil {
			return nil, fmt.Errorf("security/grant app: %w", appErr)
		}
		if app.InstallerPubKey == payload.Principal {
			return nil, fmt.Errorf("security/grant app installer must differ from the installed principal")
		}
		payload.App = &app
	}
	return payload, nil
}

func canonicalSecurityRevoke(operation *Operation, team string) (SecurityOperationPayload, error) {
	var payload SecurityRevokeOperationV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return nil, fmt.Errorf("decode security/revoke value: %w", err)
	}
	if payload.Schema != SchemaSecurityRevokeV1 {
		return nil, fmt.Errorf("security/revoke schema must be %s", SchemaSecurityRevokeV1)
	}
	if payload.Team != team {
		return nil, fmt.Errorf("security/revoke team must equal the operation target")
	}
	if !lowerHexID(payload.GrantID) {
		return nil, fmt.Errorf("security/revoke grant_id must be a lowercase event ID")
	}
	if !containsString(operation.Parents, payload.GrantID) {
		return nil, fmt.Errorf("security/revoke grant_id must also be a causal parent")
	}
	if !boundedReason(payload.Reason) {
		return nil, fmt.Errorf("security/revoke reason must be canonical UTF-8 no longer than %d bytes", MaxSecurityReasonBytes)
	}
	return payload, nil
}

func canonicalSecurityDelegate(operation *Operation, team string, createdAt int64) (SecurityOperationPayload, error) {
	var payload SecurityDelegateOperationV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return nil, fmt.Errorf("decode security/delegate value: %w", err)
	}
	if payload.Schema != SchemaSecurityDelegateV1 && payload.Schema != SchemaSecurityDelegateV2 {
		return nil, fmt.Errorf("security/delegate schema must be %s or %s", SchemaSecurityDelegateV1, SchemaSecurityDelegateV2)
	}
	if payload.Schema == SchemaSecurityDelegateV1 && rawJSONHasField(operation.Value, "task_scopes") {
		return nil, fmt.Errorf("security/delegate task_scopes require %s", SchemaSecurityDelegateV2)
	}
	if payload.Team != team {
		return nil, fmt.Errorf("security/delegate team must equal the operation target")
	}
	if !lowerHexID(payload.ParentGrantID) {
		return nil, fmt.Errorf("security/delegate parent_grant_id must be a lowercase event ID")
	}
	if !containsString(operation.Parents, payload.ParentGrantID) {
		return nil, fmt.Errorf("security/delegate parent_grant_id must also be a causal parent")
	}
	if !lowerHexID(payload.Principal) {
		return nil, fmt.Errorf("security/delegate principal must be a lowercase public key")
	}
	roles, err := canonicalGrantRoles(payload.Roles)
	if err != nil {
		return nil, err
	}
	payload.Roles = roles
	scopes, err := canonicalGrantScopes(grantScopeInput{
		repositoryScopes: payload.RepositoryScopes,
		projectScopes:    payload.ProjectScopes,
		taskScopes:       payload.TaskScopes,
		methodScopes:     payload.MethodScopes,
		workerIdentity:   payload.WorkerIdentity,
		reviewerIdentity: payload.ReviewerIdentity,
		delegatedKey:     payload.DelegatedKey,
		expiresAt:        payload.ExpiresAt,
	})
	if err != nil {
		return nil, err
	}
	payload.RepositoryScopes = scopes.repositoryScopes
	payload.ProjectScopes = scopes.projectScopes
	payload.TaskScopes = scopes.taskScopes
	payload.MethodScopes = scopes.methodScopes
	if err := validateDelegatedKeyLifetime(payload.DelegatedKey, payload.ExpiresAt, createdAt); err != nil {
		return nil, fmt.Errorf("security/delegate: %w", err)
	}
	return payload, nil
}

func canonicalTeamKeyRotation(operation *Operation, team string) (SecurityOperationPayload, error) {
	var payload TeamKeyRotationV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return nil, fmt.Errorf("decode security/key-rotate value: %w", err)
	}
	if payload.Schema != SchemaTeamKeyRotationV1 {
		return nil, fmt.Errorf("security/key-rotate schema must be %s", SchemaTeamKeyRotationV1)
	}
	if payload.Team != team {
		return nil, fmt.Errorf("security/key-rotate team must equal the operation target")
	}
	if payload.Epoch == 0 {
		return nil, fmt.Errorf("security/key-rotate epoch must be positive")
	}
	if (payload.Epoch == 1) != (payload.PreviousRotationEventID == "") {
		return nil, fmt.Errorf("security/key-rotate epoch 1 forbids previous_rotation_event_id and every later epoch requires it")
	}
	if payload.PreviousRotationEventID != "" {
		if !lowerHexID(payload.PreviousRotationEventID) {
			return nil, fmt.Errorf("security/key-rotate previous_rotation_event_id must be a lowercase event ID")
		}
		if !containsString(operation.Parents, payload.PreviousRotationEventID) {
			return nil, fmt.Errorf("security/key-rotate previous_rotation_event_id must also be a causal parent")
		}
	}
	if !payload.Reason.Valid() {
		return nil, fmt.Errorf("security/key-rotate reason %q is unknown", payload.Reason)
	}
	if !lowerHexID(payload.RecipientDigest) {
		return nil, fmt.Errorf("security/key-rotate recipient_digest must be a lowercase SHA-256 digest")
	}
	if payload.RecipientCount == 0 || payload.RecipientCount > MaxTeamKeyRecipients {
		return nil, fmt.Errorf("security/key-rotate recipient_count must be 1..%d", MaxTeamKeyRecipients)
	}
	return payload, nil
}

func canonicalTeamKeyDistribution(operation *Operation, team string, createdAt int64) (SecurityOperationPayload, error) {
	var payload TeamKeyDistributionV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return nil, fmt.Errorf("decode security/key-distribute value: %w", err)
	}
	if payload.Schema != SchemaTeamKeyDistributionV1 {
		return nil, fmt.Errorf("security/key-distribute schema must be %s", SchemaTeamKeyDistributionV1)
	}
	if payload.Team != team {
		return nil, fmt.Errorf("security/key-distribute team must equal the operation target")
	}
	if payload.Epoch == 0 {
		return nil, fmt.Errorf("security/key-distribute epoch must be positive")
	}
	if !lowerHexID(payload.RotationEventID) {
		return nil, fmt.Errorf("security/key-distribute rotation_event_id must be a lowercase event ID")
	}
	if !containsString(operation.Parents, payload.RotationEventID) {
		return nil, fmt.Errorf("security/key-distribute rotation_event_id must also be a causal parent")
	}
	if !lowerHexID(payload.Recipient) {
		return nil, fmt.Errorf("security/key-distribute recipient must be a lowercase public key")
	}
	if !validNIP44Payload(payload.KeyCiphertext) {
		return nil, fmt.Errorf("security/key-distribute key_ciphertext must be a NIP-44 v2 payload; plaintext key material is forbidden")
	}
	if payload.NotAfter <= createdAt || payload.NotAfter > createdAt+MaxTeamKeyDistributionLifetimeSeconds {
		return nil, fmt.Errorf("security/key-distribute not_after must be after created_at and within %d seconds of it", MaxTeamKeyDistributionLifetimeSeconds)
	}
	return payload, nil
}

type grantScopeInput struct {
	repositoryScopes []string
	projectScopes    []string
	taskScopes       []string
	methodScopes     []string
	workerIdentity   string
	reviewerIdentity string
	delegatedKey     string
	expiresAt        *int64
}

type grantScopeOutput struct {
	repositoryScopes []string
	projectScopes    []string
	taskScopes       []string
	methodScopes     []string
}

func canonicalGrantScopes(input grantScopeInput) (grantScopeOutput, error) {
	repositoryScopes, err := canonicalCoordinateSet("repository_scopes", input.repositoryScopes, MaxGrantRepositoryScopes, KindRepositoryAnnouncement)
	if err != nil {
		return grantScopeOutput{}, err
	}
	if len(repositoryScopes) == 0 {
		return grantScopeOutput{}, fmt.Errorf("repository_scopes must not be empty")
	}
	projectScopes, err := canonicalCoordinateSet("project_scopes", input.projectScopes, MaxGrantProjectScopes, KindCollaborationEntity)
	if err != nil {
		return grantScopeOutput{}, err
	}
	for _, scope := range projectScopes {
		if _, _, _, err := parseEntityCoordinate(scope, EntityProject); err != nil {
			return grantScopeOutput{}, fmt.Errorf("project_scopes: %w", err)
		}
	}
	taskScopes, err := canonicalTaskScopes(input.taskScopes)
	if err != nil {
		return grantScopeOutput{}, err
	}
	methodScopes, err := canonicalMethodScopes(input.methodScopes)
	if err != nil {
		return grantScopeOutput{}, err
	}
	if input.workerIdentity != "" && !teamPolicyIdentity(input.workerIdentity) {
		return grantScopeOutput{}, fmt.Errorf("worker_identity must be a canonical bounded identity")
	}
	if input.reviewerIdentity != "" && !teamPolicyIdentity(input.reviewerIdentity) {
		return grantScopeOutput{}, fmt.Errorf("reviewer_identity must be a canonical bounded identity")
	}
	if input.delegatedKey != "" && !lowerHexID(input.delegatedKey) {
		return grantScopeOutput{}, fmt.Errorf("delegated_key must be a lowercase public key")
	}
	if input.expiresAt != nil && *input.expiresAt <= 0 {
		return grantScopeOutput{}, fmt.Errorf("expires_at must be positive")
	}
	if input.delegatedKey != "" && input.expiresAt == nil {
		return grantScopeOutput{}, fmt.Errorf("delegated_key requires expires_at")
	}
	return grantScopeOutput{repositoryScopes: repositoryScopes, projectScopes: projectScopes, taskScopes: taskScopes, methodScopes: methodScopes}, nil
}

func validateDelegatedKeyLifetime(delegatedKey string, expiresAt *int64, createdAt int64) error {
	if delegatedKey == "" {
		return nil
	}
	if expiresAt == nil {
		return fmt.Errorf("delegated_key requires expires_at")
	}
	if *expiresAt <= createdAt {
		return fmt.Errorf("delegated_key expires_at must be strictly after the issuing event")
	}
	if *expiresAt > createdAt+MaxDelegatedKeyLifetimeSeconds {
		return fmt.Errorf("delegated_key expires_at must be within %d seconds of the issuing event", MaxDelegatedKeyLifetimeSeconds)
	}
	return nil
}

func canonicalGrantRoles(input []GrantRole) ([]GrantRole, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("roles must not be empty")
	}
	if len(input) > MaxGrantRoles {
		return nil, fmt.Errorf("roles must contain at most %d values", MaxGrantRoles)
	}
	roles := append([]GrantRole(nil), input...)
	sort.Slice(roles, func(i, j int) bool { return roles[i] < roles[j] })
	for index, role := range roles {
		if !role.Valid() {
			return nil, fmt.Errorf("unknown role %q", role)
		}
		if !role.Grantable() {
			return nil, fmt.Errorf("role %q is implicit repository-owner authority and cannot be granted", role)
		}
		if index > 0 && roles[index-1] == role {
			return nil, fmt.Errorf("duplicate role %q", role)
		}
	}
	return roles, nil
}

// canonicalSet returns values sorted ascending and de-duplicated, rejecting the
// collection when it holds more than max entries or when valid rejects an
// element. An empty input canonicalizes to nil. This is the one bounded
// sorted-unique set normalizer; only the field name, the bound, and the
// per-element rule vary between the sets that use it.
func canonicalSet(field string, values []string, max int, valid func(string) error) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > max {
		return nil, fmt.Errorf("%s must contain at most %d values", field, max)
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	for index, value := range out {
		if err := valid(value); err != nil {
			return nil, err
		}
		if index > 0 && out[index-1] == value {
			return nil, fmt.Errorf("%s contains a duplicate value %q", field, value)
		}
	}
	return out, nil
}

func canonicalCoordinateSet(field string, values []string, max, requiredKind int) ([]string, error) {
	return canonicalSet(field, values, max, func(value string) error {
		kind, err := coordinateKind(value)
		if err != nil {
			return fmt.Errorf("%s contains an invalid coordinate", field)
		}
		if kind != requiredKind {
			return fmt.Errorf("%s must contain kind-%d coordinates", field, requiredKind)
		}
		return nil
	})
}

func canonicalEventIDSet(field string, values []string, max int) ([]string, error) {
	return canonicalSet(field, values, max, func(value string) error {
		if !lowerHexID(value) {
			return fmt.Errorf("%s must contain lowercase event IDs", field)
		}
		return nil
	})
}

func canonicalTaskScopes(values []string) ([]string, error) {
	return canonicalSet("task_scopes", values, MaxGrantTaskScopes, func(value string) error {
		if !validIdentifier(value) {
			return fmt.Errorf("task_scopes contains an invalid task id")
		}
		return nil
	})
}

// canonicalMethodScopes normalizes registry method names. Aliases are not
// canonical names; refusing anything that is not a canonical `family/name`
// token here keeps this wire contract free of a service-registry import, and
// the registry itself rejects alias values at publication time.
func canonicalMethodScopes(values []string) ([]string, error) {
	return canonicalSet("method_scopes", values, MaxGrantMethodScopes, func(value string) error {
		if !canonicalMethodName(value) {
			return fmt.Errorf("method_scopes contains a non-canonical method name %q", value)
		}
		return nil
	})
}

func canonicalMethodName(value string) bool {
	family, name, found := strings.Cut(value, "/")
	if !found || strings.Contains(name, "/") {
		return false
	}
	return canonicalMethodToken(family) && canonicalMethodToken(name)
}

func canonicalMethodToken(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
			if index == 0 {
				return false
			}
		case c == '-':
			if index == 0 || index == len(value)-1 || value[index-1] == '-' {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func buildTeamPolicyEntity(entityType EntityType, scope, id string, payload any) (CollaborationEntity, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return CollaborationEntity{}, fmt.Errorf("encode %s entity: %w", entityType, err)
	}
	if len(raw) > MaxEntityDataBytes {
		return CollaborationEntity{}, fmt.Errorf("%s data exceeds %d bytes", entityType, MaxEntityDataBytes)
	}
	if _, err := EntityDValue(entityType, scope, id); err != nil {
		return CollaborationEntity{}, fmt.Errorf("%s entity d value: %w", entityType, err)
	}
	return CollaborationEntity{Schema: SchemaCollaborationEntityV1, Type: entityType, Scope: scope, ID: id, Data: raw}, nil
}

func teamPolicyIdentifier(value string) bool {
	if value == "" || len(value) > MaxTeamPolicyIdentifierBytes {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '.' || c == '_':
			if index == 0 || index == len(value)-1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func teamPolicyDisplayName(value string) bool {
	if value == "" || len(value) > MaxTeamPolicyDisplayNameBytes {
		return false
	}
	if value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsAny(value, "\x00\r\n\t")
}

func teamPolicyIdentity(value string) bool {
	if value == "" || len(value) > MaxTeamPolicyIdentifierBytes {
		return false
	}
	if value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsAny(value, "\x00\r\n\t")
}

func boundedReason(value string) bool {
	if value == "" {
		return true
	}
	if len(value) > MaxSecurityReasonBytes || value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsAny(value, "\x00")
}

// validNIP44Payload reports whether value is a base64 NIP-44 version-2 payload.
// It is the structural guard that keeps a raw group key out of the wire format.
func validNIP44Payload(value string) bool {
	if value == "" || len(value) > MaxTeamKeyCiphertextBytes {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return false
	}
	if len(raw) < 99 || len(raw) > 65603 {
		return false
	}
	return raw[0] == 2
}
