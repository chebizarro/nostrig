package taskfabric

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// This file is the RUNTIME half of the Phase 3 criterion "API applications
// cannot exceed their referenced grant scopes."
//
// The install-time half (app_scope_profile.go) stops a principal handing out
// authority it does not hold. This half stops an installation being worth more
// later than it was worth when it was consented to. Both are needed: an install
// check alone would let an app keep its methods after its registration was
// revoked, and a runtime check alone would let anybody install anything.
//
// Every decision here reads PROJECTIONS, never the request. That is what makes
// revocation cascade: the app tombstone is signed state, the coordinator reads
// the current projection on every authorization, and an installation pinning a
// revoked app becomes inert without any grant being touched.

// AppInstallationScopeExceededMessage is the coordinator's exact refusal when a
// request names a method the installation's scope profile does not enumerate.
// It names what IS admitted, because an integrator told only "denied" cannot
// tell a missing profile from a typo.
func AppInstallationScopeExceededMessage(profiles []protocol.AppScopeProfile, method string, admitted []string) string {
	return fmt.Sprintf("installed app scope profiles %s do not admit %s; they admit %s",
		protocol.AppScopeProfileList(profiles), method, strings.Join(admitted, ", "))
}

// AppInstallationRevokedMessage is the exact refusal for an installation whose
// app registration is a signed tombstone.
func AppInstallationRevokedMessage(coordinate string) string {
	return fmt.Sprintf("installed app %s is revoked; every installation of it is inert", coordinate)
}

// admitInstalledApp narrows one request against the installation the resolved
// grant carries. It returns an empty reason when the request is admitted, a
// refusal reason when it is denied, and an error when the evidence needed to
// decide is not available -- which is unresolved, never allowed.
func (h *Handler) admitInstalledApp(ctx context.Context, repository, method string, installation *protocol.GrantAppInstallationV1) (string, error) {
	if installation == nil {
		return "", nil
	}
	if h == nil || h.Apps == nil {
		// "This deployment does not index app registrations" and "this app is
		// revoked" are different answers, and only one of them is a decision.
		return "", fmt.Errorf("app registration projection is unavailable")
	}
	anchor, err := protocol.AppInstallationRepository(*installation)
	if err != nil {
		return "installed app coordinate is invalid", nil
	}
	if anchor != repository {
		return fmt.Sprintf("installed app %s is not anchored in repository %s", installation.AppCoordinate, repository), nil
	}

	// The CURRENT projection decides liveness. This is the revocation cascade:
	// nothing about the grant changes when an app is retired, and every
	// installation of it stops working on the next request.
	current, found, err := h.Apps.LoadAppRegistration(ctx, repository, installation.AppCoordinate)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("installed app %s is not projected", installation.AppCoordinate)
	}
	if current.Completeness != indexstore.CompletenessComplete {
		return "", fmt.Errorf("installed app %s projection is incomplete", installation.AppCoordinate)
	}
	if current.Revoked() {
		return AppInstallationRevokedMessage(installation.AppCoordinate), nil
	}

	// The PINNED revision decides what was consented to. Deliberately not the
	// current one: the installer approved the profiles the app declared at that
	// revision, and a later update must not widen an installation retroactively.
	// A stale pin is therefore fine -- what it must not be is unknown, or a
	// revision that never declared this profile.
	pinned, found, err := h.Apps.LoadAppRegistrationRevision(ctx, repository, installation.AppEventID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("installed app revision %s is not retained", installation.AppEventID)
	}
	if pinned.Coordinate != installation.AppCoordinate {
		return "installed app revision belongs to a different app", nil
	}
	// EVERY profile the installation names must have been declared by the
	// pinned revision. Admitting a subset would silently narrow an installation
	// the installer approved as a whole, and admitting the rest would grant a
	// profile the app never asked for at that revision.
	for _, profile := range installation.ScopeProfiles {
		declared := false
		for _, candidate := range pinned.App.ScopeProfiles {
			if candidate == profile {
				declared = true
				break
			}
		}
		if !declared {
			return fmt.Sprintf("installed app revision %s never declared scope profile %q",
				installation.AppEventID, string(profile)), nil
		}
	}

	admitted, err := protocol.AppInstallationAdmittedMethods(*installation, nil)
	if err != nil {
		return "installed app scope profiles are unknown", nil
	}
	if !contains(admitted, method) {
		return AppInstallationScopeExceededMessage(installation.ScopeProfiles, method, admitted), nil
	}
	return "", nil
}
