package taskfabric

import (
	"context"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// An installation is an ordinary signed grant that names an app, and
// `app/install` is a separate registry method rather than a mode of
// `grant/issue`. That is a deliberate registry decision:
//
//   - Installing a third-party app is a NEW capability. A grant scoped to
//     `grant/issue` lets a principal add a teammate; it must not thereby let
//     them introduce an outside integration.
//   - Revoking, by contrast, only ever narrows, so an installation is retired
//     through the ordinary `grant/revoke`. Requiring a separate `app/uninstall`
//     would mean an administrator who can revoke grants could not retire an
//     installation, which is strictly worse for the operator and for safety.
//
// There is deliberately no refresh or rotation surface either. Rotating an
// installation is an ordinary signed revoke of the current grant followed by an
// ordinary new install. A "refresh token" would be a second credential with its
// own lifetime, its own revocation path, and its own way of outliving the grant
// it was minted from.

// AppInstallPreparingLedger is the optional preparation seam for installations.
type AppInstallPreparingLedger interface {
	PrepareAppInstall(context.Context, GrantMutationRequest) (*MutationGroup, error)
}

// PrepareAppInstall verifies the consent challenge and the installation's
// structure, then runs the ordinary grant-issue workflow. Everything an
// installation shares with a grant is prepared by the grant code, because an
// installation IS a grant.
func (p *TeamPolicyMutationPreparer) PrepareAppInstall(ctx context.Context, request GrantMutationRequest) (*MutationGroup, error) {
	if request.ChallengeEvent == nil {
		return nil, fmt.Errorf("app/install requires a signed consent challenge")
	}
	return p.prepareGrantWorkflow(ctx, request, protocol.OpSecurityGrant, MutationGroupGrantIssue)
}

// verifyAppInstallChallenge proves a submitted consent challenge is a fresh,
// correctly bound, correctly signed statement by the installing principal, and
// returns the installation block the grant carries.
//
// Freshness is checked HERE and only here. A challenge cannot be re-checked at
// replay -- a replay months later fails every ttl -- so the challenge is a
// submission-time proof that a human said yes to exactly this binding, and the
// signed grant is the replay-time authority. The grant pins the challenge event
// ID so the moment of consent stays findable in the audit.
func verifyAppInstallChallenge(request GrantMutationRequest, now time.Time) (protocol.GrantAppInstallationV1, protocol.AppInstallChallengeV1, error) {
	var zeroInstall protocol.GrantAppInstallationV1
	var zeroChallenge protocol.AppInstallChallengeV1
	if request.ChallengeEvent == nil {
		return zeroInstall, zeroChallenge, fmt.Errorf("app/install requires a signed consent challenge")
	}
	challengeEvent := *request.ChallengeEvent
	challenge, err := protocol.DecodeAppInstallChallengeEvent(&challengeEvent)
	if err != nil {
		return zeroInstall, zeroChallenge, err
	}
	if challengeEvent.ID == gonostr.ZeroID || !challengeEvent.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&challengeEvent)) {
		return zeroInstall, zeroChallenge, fmt.Errorf("app install challenge has an invalid NIP-01 identity or signature")
	}
	// The consent is the installing principal's own statement. A challenge
	// signed by anybody else is somebody else's consent.
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if challengeEvent.PubKey.Hex() != signer || challenge.InstallerPubKey != signer {
		return zeroInstall, zeroChallenge, fmt.Errorf("app install challenge must be signed by the installing principal")
	}
	if err := protocol.AppInstallChallengeFresh(challenge, now.UTC().Unix()); err != nil {
		return zeroInstall, zeroChallenge, err
	}
	if challenge.Repository != strings.TrimSpace(request.Repository) {
		return zeroInstall, zeroChallenge, fmt.Errorf("app install challenge repository does not match the command")
	}

	operation, payload, err := validateTeamSecurityEvent(request.SecurityEvent, request.Team, protocol.OpSecurityGrant)
	if err != nil {
		return zeroInstall, zeroChallenge, err
	}
	_ = operation
	grant, ok := payload.(protocol.SecurityGrantOperationV1)
	if !ok || grant.App == nil {
		return zeroInstall, zeroChallenge, fmt.Errorf("app/install requires a %s grant carrying an app installation", protocol.SchemaSecurityGrantV3)
	}
	if err := protocol.ValidateAppInstallationBinding(*grant.App, challenge, challengeEvent.ID.Hex(), request.Team, grant.Principal); err != nil {
		return zeroInstall, zeroChallenge, err
	}
	return *grant.App, challenge, nil
}

// admitInstallAgainstInstallerAuthority is the INSTALL-TIME half of the Phase 3
// criterion, wired to the helper item 1 landed.
//
// The rule is the delegation rule: a principal may hand out only authority it
// holds itself. The installer's own effective authority is read from projected
// grant state -- roles AND method scopes -- and the referenced profile is
// admitted only if every method it enumerates is one the installer could call.
// The refusal carries item 1's exact words, naming the exceeding methods.
func (h *Handler) admitInstallAgainstInstallerAuthority(ctx context.Context, repository, team, installer string, installation protocol.GrantAppInstallationV1, now time.Time) error {
	authority, err := h.installerAuthority(ctx, repository, team, installer, now)
	if err != nil {
		return err
	}
	// Every referenced profile is checked, and the first refusal is reported
	// with item 1's exact words. A partially admitted set is refused whole:
	// installing "the part they were allowed to" would create an installation
	// nobody consented to.
	if _, err := AdmitScopeProfiles(installation.ScopeProfiles, authority); err != nil {
		return err
	}
	return nil
}

// installerAuthority reads the installing principal's own ceiling.
//
// The repository owner is the implicit root authority no grant can name, so it
// short-circuits. Everyone else is resolved against signed grant state, and the
// resolution deliberately asks about `app/install`: a principal who may not
// install at all has no ceiling to delegate from.
func (h *Handler) installerAuthority(ctx context.Context, repository, team, installer string, now time.Time) (GrantingAuthority, error) {
	installer = strings.ToLower(strings.TrimSpace(installer))
	owner, err := protocol.RepositoryCoordinateOwner(repository)
	if err != nil {
		return GrantingAuthority{}, err
	}
	if installer == owner {
		return GrantingAuthority{Principal: installer, Repository: repository, RepositoryOwner: true}, nil
	}
	if h == nil || h.SignedPermissions == nil {
		// Without projected grant state there is no evidence of what this
		// principal holds, and an installation may not be admitted on a guess.
		return GrantingAuthority{}, fmt.Errorf("installer authority is unresolved: no signed permission resolver is configured")
	}
	decision, err := h.SignedPermissions.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: repository, Signer: installer, CommandAt: now.UTC().Unix(),
		// Installing an app is a mutation being performed now: the installer's
		// ceiling must be live at this instant, not merely have existed once.
		Check: teampolicy.AuthorityCheckDispatchLive,
		Team:  team, Method: AppInstallMethod,
	})
	if err != nil {
		return GrantingAuthority{}, err
	}
	if decision.Resolution != indexstore.AuthorizationAllowed {
		return GrantingAuthority{}, fmt.Errorf("installer holds no active grant admitting %s: %s", AppInstallMethod, decision.Detail)
	}
	// An installation may never be issued by another installation: an app that
	// could install apps would be an app that widens its own reach.
	if decision.AppInstallation != nil {
		return GrantingAuthority{}, fmt.Errorf("an installed app may not install another app")
	}
	return GrantingAuthorityFromDecision(repository, decision, false), nil
}

// AppInstallMethod is the canonical registry method one installation is issued
// under.
const AppInstallMethod = "app/install"

// VerifyAppInstallConsent verifies one installation's consent challenge and
// returns the installation block the grant carries.
//
// It is exported because the check is useful outside the coordinator: an
// operator tool, a consent surface, or an acceptance harness needs to know
// whether a challenge and a grant agree WITHOUT running a coordinator, and
// re-implementing the binding rules elsewhere is exactly how two copies of one
// rule come to disagree. It is the same function the install path calls, so
// there is one implementation and no second opinion.
//
// It is a check, not an authorization: admitting here means the consent is
// well-formed and fresh, and says nothing about whether the installer holds the
// authority to delegate. That is AdmitScopeProfiles' question.
func VerifyAppInstallConsent(request GrantMutationRequest, now time.Time) (protocol.GrantAppInstallationV1, protocol.AppInstallChallengeV1, error) {
	return verifyAppInstallChallenge(request, now)
}
