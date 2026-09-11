package notificationauthority

import "github.com/chebizarro/nostrig/internal/teampolicy"

func (a *GrantBacked) resolveReadAtSource(read projectionRead, principal, team string, sourceCreatedAt int64) teampolicy.PermissionDecision {
	return a.resolvePermission(read, teampolicy.PermissionRequest{
		Repository: read.snapshot.Repository,
		Signer:     principal,
		CommandAt:  sourceCreatedAt,
		Check:      teampolicy.AuthorityCheckIngestHistorical,
		Team:       team,
	})
}
