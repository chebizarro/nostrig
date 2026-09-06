package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

// An app registration is signed state describing one third-party integration:
// its display name, the homepage a consent screen shows, the redirect URI
// patterns an installation may return to, the public key its operator answers
// on, and the closed scope profiles it may ever ask for.
//
// It carries NO client secret, and there is no field it could be smuggled
// into: signed state is public to everyone who can read the entity, so a
// secret in it would be a secret published to every relay that carries the
// repository. The identity-authority precedent applies verbatim — secrets stay
// local to the operator that holds them, and what is signed is the public
// identity they authenticate against.
//
// This entity is the registration, never the installation. Nothing here grants
// an app anything: an app acquires authority only when a principal signs an
// installation grant referencing one of these scope profiles, and that grant is
// bounded by the granting principal's own authority (see
// docs/designs/api-ecosystem-rollout.md).
const SchemaAppRegistrationV1 = "manifest.app-registration.v1"

// Frozen app-registration bounds. Every one is a fail-closed ceiling: an
// oversized registration is refused at validation, never truncated, because a
// truncated redirect list is a different app with the same name.
const (
	// MaxAppRegistrationIdentifierBytes reuses the team-policy identifier rule
	// so the app vocabulary agrees with every adjacent entity family about what
	// a canonical identifier is.
	MaxAppRegistrationIdentifierBytes = MaxTeamPolicyIdentifierBytes
	// MaxAppRegistrationNameBytes bounds the display label a consent screen
	// shows.
	MaxAppRegistrationNameBytes = MaxTeamPolicyDisplayNameBytes
	// MaxAppHomepageURLBytes bounds the homepage URL.
	MaxAppHomepageURLBytes = 512
	// MaxAppRedirectURIPatterns bounds how many return targets one app may
	// declare. Sixteen covers a production, a staging, and a development host
	// with room to spare; a longer list is an app that has not decided where it
	// lives.
	MaxAppRedirectURIPatterns = 16
	// MaxAppRedirectURIPatternBytes bounds one redirect pattern.
	MaxAppRedirectURIPatternBytes = 512
)

// AppRegistrationAction is the closed vocabulary of what a revision does.
type AppRegistrationAction string

const (
	// AppRegistrationRegister opens a lineage.
	AppRegistrationRegister AppRegistrationAction = "register"
	// AppRegistrationUpdate revises an active registration.
	AppRegistrationUpdate AppRegistrationAction = "update"
	// AppRegistrationRevoke is the terminal signed tombstone. Nothing is
	// erased: the revision history stays readable, and the identity is spent,
	// so a revoked app id can never be re-registered into a new app that
	// inherits the old one's installations.
	AppRegistrationRevoke AppRegistrationAction = "revoke"
)

func (a AppRegistrationAction) Valid() bool {
	switch a {
	case AppRegistrationRegister, AppRegistrationUpdate, AppRegistrationRevoke:
		return true
	default:
		return false
	}
}

// Root reports whether this action opens a lineage.
func (a AppRegistrationAction) Root() bool { return a == AppRegistrationRegister }

// Terminal reports whether this action ends a lineage.
func (a AppRegistrationAction) Terminal() bool { return a == AppRegistrationRevoke }

// AppRegistrationActions returns the complete sorted vocabulary.
func AppRegistrationActions() []AppRegistrationAction {
	return []AppRegistrationAction{AppRegistrationRegister, AppRegistrationRevoke, AppRegistrationUpdate}
}

// AppScopeProfile is the CLOSED v1 scope-profile vocabulary. A profile is a
// name for an exact set of registry methods, and the set is frozen here.
//
// It is closed in the strong sense: an extension is a NEW SCHEMA NAME (for
// example manifest.app-registration-v2.v1), never a new member of this list and
// never a new method inside an existing profile. Two deployments holding the
// same profile name must admit the same methods, or an installation approved
// against one meaning would execute under another — which is precisely the
// failure the Phase 3 criterion "API applications cannot exceed their
// referenced grant scopes" exists to prevent.
type AppScopeProfile string

const (
	AppScopeTaskRead         AppScopeProfile = "task:read"
	AppScopeTaskWrite        AppScopeProfile = "task:write"
	AppScopeProjectRead      AppScopeProfile = "project:read"
	AppScopeProjectWrite     AppScopeProfile = "project:write"
	AppScopeCommentWrite     AppScopeProfile = "comment:write"
	AppScopeNotificationRead AppScopeProfile = "notification:read"
)

// appScopeProfileMethods is the frozen profile -> method table. Every value is
// a canonical registry method name; internal/taskfabric asserts that against
// the registry itself, because this package cannot import the registry and a
// table that named a method nobody serves would admit nothing while looking
// like it admitted something.
//
// The exclusions are deliberate and documented in the rollout design:
//   - task:write excludes task/delete, task/purge, and task/restore. Deletion is
//     not "writing a task"; an integration that can erase work is a different
//     grant, and folding it in would mean every app that files bugs could also
//     destroy them.
//   - comment:write excludes task/comment-edit and task/comment-delete. Adding
//     a comment is speech; rewriting or removing one is moderation.
//   - profiles are NOT hierarchical: task:write does not imply task:read. An
//     app that needs both references both, so a consent screen names both.
var appScopeProfileMethods = map[AppScopeProfile][]string{
	AppScopeTaskRead: {
		"task/get", "task/graph", "task/history", "task/list", "task/search",
	},
	AppScopeTaskWrite: {
		"task/archive", "task/assign", "task/claim", "task/close", "task/create",
		"task/defer", "task/duplicate", "task/duplicate-merge", "task/hook",
		"task/pin", "task/release", "task/reopen", "task/supersede",
		"task/unarchive", "task/undefer", "task/unhook", "task/unpin", "task/update",
	},
	AppScopeProjectRead: {
		"initiative/list", "project/get", "project/health-list", "project/list",
		"project/rollup", "roadmap/list",
	},
	AppScopeProjectWrite: {
		"initiative/create", "initiative/update", "project/add-task",
		"project/archive", "project/create", "project/health-add",
		"project/remove-task", "project/update",
	},
	AppScopeCommentWrite: {
		"task/comment-add", "task/note-add",
	},
	AppScopeNotificationRead: {
		"inbox/list", "notify-prefs/get",
	},
}

func (p AppScopeProfile) Valid() bool {
	_, ok := appScopeProfileMethods[p]
	return ok
}

// AppScopeProfiles returns the complete sorted v1 vocabulary.
func AppScopeProfiles() []AppScopeProfile {
	out := make([]AppScopeProfile, 0, len(appScopeProfileMethods))
	for profile := range appScopeProfileMethods {
		out = append(out, profile)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// AppScopeProfileNames returns the complete sorted vocabulary as strings, so a
// refusal can list every accepted name rather than telling a caller only that
// the one they sent was wrong.
func AppScopeProfileNames() []string {
	profiles := AppScopeProfiles()
	out := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, string(profile))
	}
	return out
}

// AppScopeProfileMethods returns the exact sorted method set a profile admits.
// The returned slice is a copy: a caller that mutated the table would change
// what every future installation means.
func AppScopeProfileMethods(profile AppScopeProfile) ([]string, bool) {
	methods, ok := appScopeProfileMethods[profile]
	if !ok {
		return nil, false
	}
	return append([]string(nil), methods...), true
}

// AppScopeProfileSetMethods returns the sorted union of every named profile's
// methods. An unknown profile is refused by name rather than skipped, because
// silently dropping a profile would make a wider request look narrower.
func AppScopeProfileSetMethods(profiles []AppScopeProfile) ([]string, error) {
	seen := map[string]struct{}{}
	for _, profile := range profiles {
		methods, ok := AppScopeProfileMethods(profile)
		if !ok {
			return nil, fmt.Errorf("scope profile %q is not one of %s", string(profile), strings.Join(AppScopeProfileNames(), ", "))
		}
		for _, method := range methods {
			seen[method] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for method := range seen {
		out = append(out, method)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// AppRegistrationV1 is one repository-scoped app registration revision.
//
// OriginsEventID pins the exact conversation-origins revision the homepage and
// redirect patterns were validated against, exactly as a conversation link pins
// the allowlist it was admitted under. Without the pin, a registration accepted
// today would be re-derived tomorrow against a different allowlist and replay
// would disagree with live ingestion about the same signed bytes.
type AppRegistrationV1 struct {
	Schema          string                `json:"schema"`
	ID              string                `json:"id"`
	AppCoordinate   string                `json:"app_coordinate"`
	Repository      string                `json:"repository"`
	Policy          string                `json:"policy"`
	PolicyEventID   string                `json:"policy_event_id"`
	PreviousEventID string                `json:"previous_event_id,omitempty"`
	Action          AppRegistrationAction `json:"action"`

	Name                string            `json:"name"`
	HomepageURL         string            `json:"homepage_url"`
	RedirectURIPatterns []string          `json:"redirect_uri_patterns"`
	ContactPubKey       string            `json:"contact_pubkey"`
	ScopeProfiles       []AppScopeProfile `json:"scope_profiles"`
	OriginsEventID      string            `json:"origins_event_id"`
	RevokedAt           *int64            `json:"revoked_at,omitempty"`
}

// Revoked reports whether this revision is the lineage's tombstone.
func (a AppRegistrationV1) Revoked() bool { return a.RevokedAt != nil }

// AppRegistrationDValue builds app:<encoded-repository>:<app-id>.
func AppRegistrationDValue(repository, id string) (string, error) {
	return EntityDValue(EntityAppRegistration, repository, id)
}

// AppRegistrationCoordinate builds the addressable coordinate one app lineage
// lives at. The author is part of the coordinate, so opening a lineage is a
// claim by an identified signer rather than a squat on a shared name.
func AppRegistrationCoordinate(author, repository, id string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("app repository: %w", err)
	}
	if !teamPolicyIdentifier(id) {
		return "", fmt.Errorf("app id must be a canonical lowercase identifier no longer than %d bytes", MaxAppRegistrationIdentifierBytes)
	}
	return EntityCoordinate(EntityAppRegistration, author, repository, id)
}

func ParseAppRegistrationCoordinate(coordinate string) (author, repository, id string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, id, err = parseEntityCoordinate(coordinate, EntityAppRegistration)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid app registration coordinate: %w", err)
	}
	if len(parts) != 3 || !lowerHexID(parts[1]) || !teamPolicyIdentifier(id) {
		return "", "", "", fmt.Errorf("invalid app registration coordinate")
	}
	return parts[1], repository, id, nil
}

// AppRegistrationCoordinateRepository reports the repository an app coordinate
// is anchored in.
func AppRegistrationCoordinateRepository(coordinate string) (string, error) {
	_, repository, _, err := ParseAppRegistrationCoordinate(coordinate)
	return repository, err
}

// CanonicalAppHomepageURL returns the canonical form of an app homepage URL,
// refusing anything that is not a bounded absolute HTTPS URL. It performs no
// DNS resolution and no outbound request: this is syntax, and the origin
// allowlist is what decides trust.
func CanonicalAppHomepageURL(raw string) (string, error) {
	if len(raw) > MaxAppHomepageURLBytes {
		return "", fmt.Errorf("homepage_url exceeds %d bytes", MaxAppHomepageURLBytes)
	}
	normalized, err := NormalizeConversationURL(raw)
	if err != nil {
		return "", fmt.Errorf("homepage_url must be a canonical absolute HTTPS URL")
	}
	if normalized != raw {
		return "", fmt.Errorf("homepage_url is not in canonical form")
	}
	return normalized, nil
}

// AppHomepageOrigin returns the HTTPS origin a homepage URL belongs to, in the
// exact spelling a conversation-origins allowlist entry uses.
func AppHomepageOrigin(raw string) (string, error) { return ConversationURLOrigin(raw) }

// CanonicalAppRedirectURIPattern validates one redirect target pattern.
//
// The grammar is deliberately tiny: `https://host[:port]/path` exactly, or the
// same with a single trailing `/*` that matches any suffix under that path. The
// host is never a wildcard, because a wildcard host is a redirect to whatever
// an attacker can register under the domain, and query strings and fragments
// are refused because a pattern that constrained them would invite matching
// rules nobody agrees on.
func CanonicalAppRedirectURIPattern(raw string) (string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > MaxAppRedirectURIPatternBytes ||
		!utf8.ValidString(raw) || strings.ContainsAny(raw, "\x00\r\n\t \\") {
		return "", fmt.Errorf("redirect_uri_patterns entries must be bounded canonical text")
	}
	body := raw
	wildcard := false
	if strings.HasSuffix(body, "/*") {
		wildcard = true
		body = strings.TrimSuffix(body, "*")
	}
	if strings.Contains(body, "*") {
		return "", fmt.Errorf("a redirect pattern may contain at most one trailing /* wildcard")
	}
	parsed, err := url.Parse(body)
	if err != nil || !parsed.IsAbs() || parsed.Opaque != "" || parsed.Host == "" {
		return "", fmt.Errorf("redirect_uri_patterns entries must be absolute HTTPS URLs")
	}
	if parsed.Scheme != "https" {
		return "", fmt.Errorf("redirect_uri_patterns entries must use HTTPS")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("redirect_uri_patterns entries must not contain credentials")
	}
	if parsed.Fragment != "" || parsed.RawQuery != "" || strings.Contains(body, "?") || strings.Contains(body, "#") {
		return "", fmt.Errorf("redirect_uri_patterns entries must not contain a query or fragment")
	}
	if parsed.Host != strings.ToLower(parsed.Host) || strings.HasSuffix(parsed.Hostname(), ".") {
		return "", fmt.Errorf("redirect_uri_patterns host is not canonical")
	}
	if parsed.Port() == "443" {
		return "", fmt.Errorf("redirect_uri_patterns must omit the default HTTPS port")
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") {
		return "", fmt.Errorf("redirect_uri_patterns path is not canonical")
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return "", fmt.Errorf("redirect_uri_patterns path must not contain relative segments")
		}
	}
	if wildcard && !strings.HasSuffix(path, "/") {
		return "", fmt.Errorf("a redirect wildcard must follow a path separator")
	}
	canonical := "https://" + parsed.Host + path
	if wildcard {
		canonical += "*"
	}
	if canonical != raw {
		return "", fmt.Errorf("redirect_uri_patterns entry is not in canonical form")
	}
	return canonical, nil
}

// AppRedirectURIAllowed reports whether a concrete return URL is admitted by a
// canonical pattern list. A wildcard pattern matches its prefix; every other
// pattern matches only itself, ignoring query and fragment, which an
// installation may carry and a pattern may not describe.
func AppRedirectURIAllowed(patterns []string, rawURL string) bool {
	normalized, err := NormalizeConversationURL(rawURL)
	if err != nil {
		return false
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return false
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	candidate := "https://" + parsed.Host + path
	for _, pattern := range patterns {
		if strings.HasSuffix(pattern, "/*") {
			if strings.HasPrefix(candidate, strings.TrimSuffix(pattern, "*")) {
				return true
			}
			continue
		}
		if candidate == pattern {
			return true
		}
	}
	return false
}

// AppRegistrationOrigins returns every distinct HTTPS origin a registration
// commits to — the homepage's and each redirect pattern's — sorted, so one
// allowlist check covers the whole record and nothing is checked twice or
// missed.
func AppRegistrationOrigins(payload AppRegistrationV1) ([]string, error) {
	seen := map[string]struct{}{}
	origin, err := AppHomepageOrigin(payload.HomepageURL)
	if err != nil {
		return nil, fmt.Errorf("homepage_url origin is invalid")
	}
	seen[origin] = struct{}{}
	for _, pattern := range payload.RedirectURIPatterns {
		body := strings.TrimSuffix(pattern, "*")
		parsed, parseErr := url.Parse(body)
		if parseErr != nil || parsed.Host == "" {
			return nil, fmt.Errorf("redirect_uri_patterns entry has no resolvable origin")
		}
		seen["https://"+parsed.Host] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for value := range seen {
		out = append(out, value)
	}
	sort.Strings(out)
	return out, nil
}

// AppRegistrationOriginsAllowed reports whether every origin a registration
// commits to appears in the signed allowlist, and names the first one that does
// not. The failure names the origin because "an origin is not allowlisted" that
// does not say which one is an error an operator cannot act on.
func AppRegistrationOriginsAllowed(allowlist ConversationOriginsV1, payload AppRegistrationV1) (string, bool) {
	origins, err := AppRegistrationOrigins(payload)
	if err != nil {
		return "", false
	}
	for _, origin := range origins {
		if !ConversationOriginAllowed(allowlist, origin) {
			return origin, false
		}
	}
	return "", true
}

func CanonicalAppRegistrationV1(input AppRegistrationV1) (AppRegistrationV1, error) {
	out := input
	if out.Schema != SchemaAppRegistrationV1 {
		return AppRegistrationV1{}, fmt.Errorf("app registration schema must be %s", SchemaAppRegistrationV1)
	}
	if !teamPolicyIdentifier(out.ID) {
		return AppRegistrationV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxAppRegistrationIdentifierBytes)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return AppRegistrationV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return AppRegistrationV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return AppRegistrationV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(out.OriginsEventID) {
		return AppRegistrationV1{}, fmt.Errorf("origins_event_id must be a lowercase event ID")
	}
	if out.PreviousEventID != "" && !lowerHexID(out.PreviousEventID) {
		return AppRegistrationV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	if !out.Action.Valid() {
		return AppRegistrationV1{}, fmt.Errorf("action must be register, update, or revoke")
	}
	if (out.PreviousEventID == "") != out.Action.Root() {
		return AppRegistrationV1{}, fmt.Errorf("only a root revision may use action register")
	}
	_, repository, id, err := ParseAppRegistrationCoordinate(out.AppCoordinate)
	if err != nil {
		return AppRegistrationV1{}, fmt.Errorf("app_coordinate: %w", err)
	}
	if repository != out.Repository || id != out.ID {
		return AppRegistrationV1{}, fmt.Errorf("app_coordinate does not match the app repository and id")
	}
	if !teamPolicyDisplayName(out.Name) {
		return AppRegistrationV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxAppRegistrationNameBytes)
	}
	if out.HomepageURL, err = CanonicalAppHomepageURL(out.HomepageURL); err != nil {
		return AppRegistrationV1{}, err
	}
	if !lowerHexID(out.ContactPubKey) {
		return AppRegistrationV1{}, fmt.Errorf("contact_pubkey must be a lowercase public key")
	}
	if out.RedirectURIPatterns, err = canonicalAppRedirectPatterns(out.RedirectURIPatterns); err != nil {
		return AppRegistrationV1{}, err
	}
	if out.ScopeProfiles, err = canonicalAppScopeProfiles(out.ScopeProfiles); err != nil {
		return AppRegistrationV1{}, err
	}
	if out.RevokedAt != nil && *out.RevokedAt <= 0 {
		return AppRegistrationV1{}, fmt.Errorf("revoked_at must be a positive Unix timestamp")
	}
	if out.Action.Terminal() != out.Revoked() {
		return AppRegistrationV1{}, fmt.Errorf("revoked_at is set exactly on an action revoke revision")
	}
	return out, nil
}

func canonicalAppRedirectPatterns(input []string) ([]string, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("redirect_uri_patterns must contain at least one HTTPS pattern")
	}
	if len(input) > MaxAppRedirectURIPatterns {
		return nil, fmt.Errorf("redirect_uri_patterns must contain at most %d entries", MaxAppRedirectURIPatterns)
	}
	out := make([]string, 0, len(input))
	for _, raw := range input {
		pattern, err := CanonicalAppRedirectURIPattern(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, pattern)
	}
	sort.Strings(out)
	for index := 1; index < len(out); index++ {
		if out[index] == out[index-1] {
			return nil, fmt.Errorf("redirect_uri_patterns contains a duplicate")
		}
	}
	return out, nil
}

func canonicalAppScopeProfiles(input []AppScopeProfile) ([]AppScopeProfile, error) {
	if len(input) == 0 {
		return nil, fmt.Errorf("scope_profiles must name at least one of %s", strings.Join(AppScopeProfileNames(), ", "))
	}
	if len(input) > len(appScopeProfileMethods) {
		return nil, fmt.Errorf("scope_profiles must contain at most %d entries", len(appScopeProfileMethods))
	}
	out := append([]AppScopeProfile(nil), input...)
	for _, profile := range out {
		if !profile.Valid() {
			return nil, fmt.Errorf("scope profile %q is not one of %s", string(profile), strings.Join(AppScopeProfileNames(), ", "))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	for index := 1; index < len(out); index++ {
		if out[index] == out[index-1] {
			return nil, fmt.Errorf("scope_profiles contains a duplicate")
		}
	}
	return out, nil
}

func ValidateAppRegistration(payload AppRegistrationV1) error {
	canonical, err := CanonicalAppRegistrationV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("app registration is not canonically ordered")
	}
	return nil
}

// ValidateAppRegistrationSigner enforces the owner rule the whole family rests
// on: an app registration is repository-wide state about who may integrate, so
// only the repository owner signs one.
func ValidateAppRegistrationSigner(payload AppRegistrationV1, signer string) error {
	owner, err := RepositoryCoordinateOwner(payload.Repository)
	if err != nil {
		return err
	}
	if strings.ToLower(strings.TrimSpace(signer)) != owner {
		return fmt.Errorf("app registration signer is not repository owner")
	}
	return nil
}

// ValidateAppRegistrationSuccession enforces what a successor may change.
func ValidateAppRegistrationSuccession(previous, next AppRegistrationV1) error {
	if previous.AppCoordinate != next.AppCoordinate || previous.ID != next.ID || previous.Repository != next.Repository {
		return fmt.Errorf("app registration revision changes its identity")
	}
	if previous.Revoked() {
		return fmt.Errorf("app registration is revoked and accepts no further revisions")
	}
	if next.Action.Root() {
		return fmt.Errorf("a successor may not use action register")
	}
	if next.Action.Terminal() {
		// A tombstone states one fact: this app is spent. Letting it also widen
		// the scope profiles or move the redirect targets would make revocation
		// a way to publish a final unreviewed registration. It inherits its
		// predecessor's origins pin unchanged, which is also why a revocation
		// can never be blocked by an origin that has since left the allowlist:
		// there is nothing new to admit.
		before, after := previous, next
		before.PreviousEventID, after.PreviousEventID = "", ""
		before.Action, after.Action = "", ""
		before.RevokedAt, after.RevokedAt = nil, nil
		if !reflect.DeepEqual(before, after) {
			return fmt.Errorf("app registration revoke may change only revoked_at")
		}
	}
	return nil
}

func BuildAppRegistrationEntity(payload AppRegistrationV1) (CollaborationEntity, error) {
	canonical, err := CanonicalAppRegistrationV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityAppRegistration, canonical.Repository, canonical.ID, canonical)
}

func DecodeAppRegistration(entity CollaborationEntity) (AppRegistrationV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityAppRegistration {
		return AppRegistrationV1{}, fmt.Errorf("entity is not an app registration")
	}
	var payload AppRegistrationV1
	// Strict decoding is what keeps a client secret out of signed state: a
	// document carrying `client_secret` names a field this schema does not
	// have, and is refused rather than published and ignored.
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return AppRegistrationV1{}, fmt.Errorf("decode app registration: %w", err)
	}
	if err := ValidateAppRegistration(payload); err != nil {
		return AppRegistrationV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != payload.ID {
		return AppRegistrationV1{}, fmt.Errorf("app registration entity identity does not match data")
	}
	return payload, nil
}

func AppRegistrationDigest(payload AppRegistrationV1) (string, error) {
	canonical, err := CanonicalAppRegistrationV1(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

// AppScopeProfileList renders a canonical profile set for a message or a
// digest section. One spelling, so a refusal, a consent screen, and a
// commitment never disagree about how a set is written down.
func AppScopeProfileList(profiles []AppScopeProfile) string {
	out := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, string(profile))
	}
	return strings.Join(out, ",")
}
