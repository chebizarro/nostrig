package protocol

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
)

// An app installation is an ordinary signed grant that carries one extra block
// naming the app it was issued for. It is NOT a new authorization vocabulary:
// grants are already how this protocol says who may do what, and inventing a
// parallel "app token" would mean two things to revoke, two things to expire,
// and two things to audit.
//
// The installation block is what makes three otherwise impossible statements
// possible:
//
//   - Which app holds this authority, so revoking the app registration renders
//     every installation of it inert without touching a single grant.
//   - Which scope profile the installer consented to, so admission is decided
//     by the frozen profile table rather than by a method list that could drift
//     from what a consent screen displayed.
//   - Which app-registration revision the installer saw, so a later update to
//     the app cannot widen what was already consented to.
const (
	// SchemaAppInstallChallengeV1 is the consent challenge a delegating
	// principal signs. It is carried by KindAppInstallChallenge and is NEVER
	// manifest state: it is not ingested, not projected, and confers nothing.
	SchemaAppInstallChallengeV1 = "manifest.app-install-challenge.v1"

	// MaxAppInstallChallengeTTLSeconds bounds how long a consent challenge may
	// claim to be valid. Ten minutes is generous for a human confirming an
	// installation and short enough that a leaked challenge is not a standing
	// authorization.
	MaxAppInstallChallengeTTLSeconds = int64(600)

	// AppInstallChallengeNonceBytes is the required nonce length. The nonce is
	// what makes one challenge one use.
	AppInstallChallengeNonceBytes = 32
)

// AppInstallChallengeV1 binds one consent to one exact installation.
//
// Every field is part of the binding, and the coordinator refuses an install
// whose grant disagrees with any of them. Team is included even though it is
// not strictly an app property: without it, a challenge consented for one team
// could be replayed into another team in the same repository, which is a
// widening the installer never saw.
type AppInstallChallengeV1 struct {
	Schema        string `json:"schema"`
	Repository    string `json:"repository"`
	Team          string `json:"team"`
	AppCoordinate string `json:"app_coordinate"`
	// AppEventID is the scope-profile revision pin: a profile's method set is
	// frozen by the schema name, and WHICH profiles this app may request is
	// fixed by this exact registration revision.
	AppEventID string `json:"app_event_id"`
	// ScopeProfiles is a SET because a principal holds at most one live grant
	// per team: an app needing to read tasks and write comments holds one
	// installation naming both profiles, not two installations that would
	// supersede each other.
	ScopeProfiles   []AppScopeProfile `json:"scope_profiles"`
	InstallerPubKey string            `json:"installer_pubkey"`
	TargetPubKey    string            `json:"target_pubkey"`
	Nonce           string            `json:"nonce"`
	IssuedAt        int64             `json:"issued_at"`
	ExpiresAt       int64             `json:"expires_at"`
}

// GrantAppInstallationV1 is the block a security/grant carries when it installs
// an app. Its presence is what makes the grant an installation, and it requires
// the v3 grant schema: a v1 or v2 reader that silently ignored it would admit
// an app-scoped grant as an ordinary one.
type GrantAppInstallationV1 struct {
	AppCoordinate    string            `json:"app_coordinate"`
	AppEventID       string            `json:"app_event_id"`
	ScopeProfiles    []AppScopeProfile `json:"scope_profiles"`
	ChallengeEventID string            `json:"challenge_event_id"`
	InstallerPubKey  string            `json:"installer_pubkey"`
}

func CanonicalAppInstallChallengeV1(input AppInstallChallengeV1) (AppInstallChallengeV1, error) {
	out := input
	if out.Schema != SchemaAppInstallChallengeV1 {
		return AppInstallChallengeV1{}, fmt.Errorf("app install challenge schema must be %s", SchemaAppInstallChallengeV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return AppInstallChallengeV1{}, fmt.Errorf("repository: %w", err)
	}
	anchor, err := TeamAnchorRepository(out.Team)
	if err != nil {
		return AppInstallChallengeV1{}, fmt.Errorf("team: %w", err)
	}
	if anchor != out.Repository {
		return AppInstallChallengeV1{}, fmt.Errorf("team is not anchored in the challenge repository")
	}
	_, repository, _, err := ParseAppRegistrationCoordinate(out.AppCoordinate)
	if err != nil {
		return AppInstallChallengeV1{}, fmt.Errorf("app_coordinate: %w", err)
	}
	if repository != out.Repository {
		return AppInstallChallengeV1{}, fmt.Errorf("app_coordinate is not anchored in the challenge repository")
	}
	if !lowerHexID(out.AppEventID) {
		return AppInstallChallengeV1{}, fmt.Errorf("app_event_id must be a lowercase event ID")
	}
	profiles, err := canonicalAppScopeProfiles(out.ScopeProfiles)
	if err != nil {
		return AppInstallChallengeV1{}, err
	}
	out.ScopeProfiles = profiles
	if !lowerHexID(out.InstallerPubKey) || !lowerHexID(out.TargetPubKey) {
		return AppInstallChallengeV1{}, fmt.Errorf("installer_pubkey and target_pubkey must be lowercase public keys")
	}
	if out.InstallerPubKey == out.TargetPubKey {
		// Installing an app onto the installer's own key would give the app the
		// installer's whole identity rather than a bounded delegation.
		return AppInstallChallengeV1{}, fmt.Errorf("target_pubkey must differ from installer_pubkey")
	}
	if len(out.Nonce) != AppInstallChallengeNonceBytes*2 || !lowerHexID(out.Nonce) {
		return AppInstallChallengeV1{}, fmt.Errorf("nonce must be %d bytes of lowercase hex", AppInstallChallengeNonceBytes)
	}
	if out.IssuedAt <= 0 || out.ExpiresAt <= out.IssuedAt {
		return AppInstallChallengeV1{}, fmt.Errorf("expires_at must be after a positive issued_at")
	}
	if out.ExpiresAt-out.IssuedAt > MaxAppInstallChallengeTTLSeconds {
		return AppInstallChallengeV1{}, fmt.Errorf("app install challenge ttl must not exceed %d seconds", MaxAppInstallChallengeTTLSeconds)
	}
	return out, nil
}

func ValidateAppInstallChallenge(payload AppInstallChallengeV1) error {
	canonical, err := CanonicalAppInstallChallengeV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("app install challenge is not canonical")
	}
	return nil
}

// AppInstallChallengeFresh reports whether a challenge is live at now.
//
// Freshness is a SUBMISSION-TIME property and deliberately nothing else. A
// replay months later fails every ttl, so the challenge can never be the
// replay-time authority; the signed grant is. What the challenge proves is that
// a human said yes, once, recently, to exactly this binding — and the grant
// pins its event ID so an auditor can find that moment.
func AppInstallChallengeFresh(payload AppInstallChallengeV1, now int64) error {
	if now < payload.IssuedAt {
		return fmt.Errorf("app install challenge was issued in the future")
	}
	if now >= payload.ExpiresAt {
		return fmt.Errorf("app install challenge expired at %d", payload.ExpiresAt)
	}
	return nil
}

func CanonicalGrantAppInstallationV1(input GrantAppInstallationV1) (GrantAppInstallationV1, error) {
	out := input
	if _, _, _, err := ParseAppRegistrationCoordinate(out.AppCoordinate); err != nil {
		return GrantAppInstallationV1{}, fmt.Errorf("app_coordinate: %w", err)
	}
	if !lowerHexID(out.AppEventID) {
		return GrantAppInstallationV1{}, fmt.Errorf("app_event_id must be a lowercase event ID")
	}
	profiles, err := canonicalAppScopeProfiles(out.ScopeProfiles)
	if err != nil {
		return GrantAppInstallationV1{}, err
	}
	out.ScopeProfiles = profiles
	if !lowerHexID(out.ChallengeEventID) {
		return GrantAppInstallationV1{}, fmt.Errorf("challenge_event_id must be a lowercase event ID")
	}
	if !lowerHexID(out.InstallerPubKey) {
		return GrantAppInstallationV1{}, fmt.Errorf("installer_pubkey must be a lowercase public key")
	}
	return out, nil
}

// AppInstallationRepository reports the repository an installation's app is
// anchored in.
func AppInstallationRepository(installation GrantAppInstallationV1) (string, error) {
	_, repository, _, err := ParseAppRegistrationCoordinate(installation.AppCoordinate)
	return repository, err
}

// ValidateAppInstallationBinding proves a grant's installation block is the one
// the signed challenge consented to, in every field. A single mismatched field
// is a different installation than the one a human approved.
func ValidateAppInstallationBinding(installation GrantAppInstallationV1, challenge AppInstallChallengeV1, challengeEventID, team, targetPubKey string) error {
	if installation.ChallengeEventID != strings.ToLower(strings.TrimSpace(challengeEventID)) {
		return fmt.Errorf("installation does not pin the presented challenge")
	}
	if challenge.Team != team {
		return fmt.Errorf("challenge team does not match the installation team")
	}
	if challenge.AppCoordinate != installation.AppCoordinate {
		return fmt.Errorf("challenge app does not match the installation app")
	}
	if challenge.AppEventID != installation.AppEventID {
		return fmt.Errorf("challenge app revision does not match the installation app revision")
	}
	if !reflect.DeepEqual(challenge.ScopeProfiles, installation.ScopeProfiles) {
		return fmt.Errorf("challenge scope profiles %s do not match the installation scope profiles %s",
			AppScopeProfileList(challenge.ScopeProfiles), AppScopeProfileList(installation.ScopeProfiles))
	}
	if challenge.InstallerPubKey != installation.InstallerPubKey {
		return fmt.Errorf("challenge installer does not match the installation installer")
	}
	if challenge.TargetPubKey != strings.ToLower(strings.TrimSpace(targetPubKey)) {
		return fmt.Errorf("challenge target does not match the grant principal")
	}
	return nil
}

// validateGrantAppInstallation enforces the rules that make an installation a
// BOUNDED delegation rather than a second way to hold authority. They are
// shared by the grant operation and its snapshot so the two can never disagree
// about what an installation is.
//
// The rules, and why each one:
//
//   - v3 and the block imply each other. A v3 grant with no block is a schema
//     claiming a capability it does not carry; a block on v1/v2 is a widening a
//     deployed reader would ignore.
//   - Roles are exactly {integration-bot}. That role maps to a service role no
//     descriptor outside the v1 profile union lists, so the registry itself is
//     the app's outer ceiling. An installation carrying `admin` would be an app
//     with a human's authority.
//   - Method scopes, when present, must be a SUBSET of the profile. The profile
//     is the authority for admission; method scopes may only narrow it further.
//     Allowing a superset would create a second, drifting source of truth about
//     what the installer consented to.
//   - No delegation. An installation may not have a parent grant, and there is
//     deliberately no security-delegate v3: an app that could sub-delegate could
//     widen its own blast radius past what the installer approved.
func validateGrantAppInstallation(isV3 bool, app *GrantAppInstallationV1, roles []GrantRole, methodScopes []string, parentGrantID, subject string) error {
	if isV3 != (app != nil) {
		return fmt.Errorf("%s carries an app installation exactly when it uses the v3 schema", subject)
	}
	if app == nil {
		return nil
	}
	if parentGrantID != "" {
		return fmt.Errorf("%s app installations may not be delegated", subject)
	}
	if len(roles) != 1 || roles[0] != GrantRoleIntegrationBot {
		return fmt.Errorf("%s app installations must carry exactly the %s role", subject, GrantRoleIntegrationBot)
	}
	admitted, err := AppScopeProfileSetMethods(app.ScopeProfiles)
	if err != nil {
		return fmt.Errorf("%s: %w", subject, err)
	}
	// admitted is the profile table's own sorted union, so the binary search
	// below is searching a sorted slice by construction.
	for _, scope := range methodScopes {
		if !containsString(admitted, scope) {
			return fmt.Errorf("%s method scope %q is outside scope profiles %s", subject, scope, AppScopeProfileList(app.ScopeProfiles))
		}
	}
	return nil
}

// AppInstallationAdmittedMethods returns the exact method set an installation
// admits: the profile, narrowed by the grant's own method scopes when it has
// them. This is the one place that answers the question, so the coordinator's
// runtime check and any surface that displays an installation agree.
func AppInstallationAdmittedMethods(app GrantAppInstallationV1, methodScopes []string) ([]string, error) {
	admitted, err := AppScopeProfileSetMethods(app.ScopeProfiles)
	if err != nil {
		return nil, err
	}
	if len(methodScopes) == 0 {
		return admitted, nil
	}
	// A defensive copy is sorted before membership is tested. Canonical grant
	// scopes are already sorted, but containsString is a binary search, and a
	// membership test that silently answers "no" on unsorted input would
	// narrow an installation to nothing instead of refusing anything.
	scopes := append([]string(nil), methodScopes...)
	sort.Strings(scopes)
	out := make([]string, 0, len(admitted))
	for _, method := range admitted {
		if containsString(scopes, method) {
			out = append(out, method)
		}
	}
	return out, nil
}

// DecodeAppInstallChallengeEvent performs the signature-agnostic structural
// validation of a consent challenge event. The caller verifies the signature;
// this proves the event is the right kind carrying the right canonical schema.
func DecodeAppInstallChallengeEvent(event *gonostr.Event) (AppInstallChallengeV1, error) {
	if event == nil {
		return AppInstallChallengeV1{}, fmt.Errorf("app install challenge event is nil")
	}
	if event.Kind != KindAppInstallChallenge {
		return AppInstallChallengeV1{}, fmt.Errorf("app install challenge must use kind %d", KindAppInstallChallenge)
	}
	var payload AppInstallChallengeV1
	if err := strictFormulaDecode([]byte(event.Content), &payload); err != nil {
		return AppInstallChallengeV1{}, fmt.Errorf("decode app install challenge: %w", err)
	}
	if err := ValidateAppInstallChallenge(payload); err != nil {
		return AppInstallChallengeV1{}, err
	}
	return payload, nil
}
