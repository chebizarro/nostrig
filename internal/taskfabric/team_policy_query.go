package taskfabric

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// dispatchTeamPolicyQuery answers the read half of the team surface from the
// local index. Reads never publish and never sign, so they are routed directly
// rather than through durable execution.
//
// An incomplete projection is refused unless the caller explicitly accepted
// qualified evidence: a partially reduced team read as settled state would be
// indistinguishable from a team that genuinely holds no grants.
func (h *Handler) dispatchTeamPolicyQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any) (any, error) {
	if h == nil || h.TeamPolicyQueries == nil {
		return nil, fmt.Errorf("team policy index is unavailable")
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	allowIncomplete := boolParam(params, "allow_incomplete")
	service := *h.TeamPolicyQueries
	switch descriptor.Name {
	case "org/list":
		result, err := service.ListOrganizations(ctx, repository)
		if err != nil {
			return nil, err
		}
		return result, requireCompleteTeamPolicyEvidence(result.ReadEvidence, allowIncomplete)
	case "org/get":
		result, err := service.GetOrganization(ctx, repository, stringParam(params, "organization"))
		if err != nil {
			return nil, err
		}
		return result, requireCompleteTeamPolicyEvidence(result.ReadEvidence, allowIncomplete)
	case "team/list":
		result, err := service.ListTeams(ctx, repository, stringParam(params, "organization"), stringParam(params, "parent"))
		if err != nil {
			return nil, err
		}
		return result, requireCompleteTeamPolicyEvidence(result.ReadEvidence, allowIncomplete)
	case "team/get":
		result, err := service.GetTeam(ctx, repository, stringParam(params, "team"))
		if err != nil {
			return nil, err
		}
		return result, requireCompleteTeamPolicyEvidence(result.ReadEvidence, allowIncomplete)
	case "grant/list":
		query := indexstore.RoleGrantQuery{
			Repository: repository, Team: stringParam(params, "team"),
			Principal: stringParam(params, "principal"), DelegatedKey: stringParam(params, "delegated_key"),
			State: protocol.RoleGrantState(stringParam(params, "state")),
		}
		if query.State != "" && !query.State.Valid() {
			return nil, fmt.Errorf("invalid grant state %q", query.State)
		}
		result, err := service.ListGrants(ctx, repository, query)
		if err != nil {
			return nil, err
		}
		return result, requireCompleteTeamPolicyEvidence(result.ReadEvidence, allowIncomplete)
	case "grant/check":
		at := time.Now().UTC().Unix()
		if raw := stringParam(params, "at"); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed <= 0 {
				return nil, fmt.Errorf("at must be positive Unix seconds")
			}
			at = parsed
		}
		request := teampolicy.PermissionRequest{
			Repository: repository, Signer: strings.ToLower(stringParam(params, "signer")), CommandAt: at,
			// grant/check answers the dispatch question -- "would a command signed
			// at this instant be admitted right now" -- so it is checked live, and
			// an `at` outside the skew window is refused for skew exactly as the
			// dispatch it is predicting would be. It deliberately does not expose
			// the ingest-historical question: that would be a second, differently
			// answered method, and adding one is an API contract change rather
			// than a parameter (see nostrig-sx5v follow-up).
			Check: teampolicy.AuthorityCheckDispatchLive,
			Team:  stringParam(params, "team"), Project: stringParam(params, "project"),
			Method: stringParam(params, "method"), WorkerIdentity: stringParam(params, "worker_identity"),
			ReviewerIdentity: stringParam(params, "reviewer_identity"), GrantReference: stringParam(params, "grant"),
		}
		if request.Signer == "" {
			return nil, fmt.Errorf("signer is required")
		}
		result, err := service.Check(ctx, request, teampolicy.ResolverOptions{})
		if err != nil {
			return nil, err
		}
		// A check reports its own decision, including an unresolved one, so the
		// completeness gate applies only to the evidence behind it.
		if !allowIncomplete && result.Decision.Resolution == indexstore.AuthorizationUnresolved {
			return result, fmt.Errorf("team policy evidence is incomplete: %s", result.Decision.Reason)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported team policy query %q", descriptor.Name)
	}
}

// boolParam reads an optional boolean that a ContextVM caller may send as a
// JSON bool or as its string spelling.
func boolParam(params map[string]any, key string) bool {
	switch value := params[key].(type) {
	case bool:
		return value
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		return err == nil && parsed
	default:
		return false
	}
}

func requireCompleteTeamPolicyEvidence(evidence teampolicy.ReadEvidence, allowIncomplete bool) error {
	if allowIncomplete || evidence.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("team policy evidence is %s: %s", evidence.Completeness, evidence.Reason)
}
