package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// AppRegistrationKey is one app's logical identity inside a repository. The
// author is deliberately not part of it: an app id is a repository-wide name,
// so two roots claiming it are a conflict to be reported rather than two apps.
type AppRegistrationKey struct {
	Repository string `json:"repository"`
	ID         string `json:"id"`
}

func AppRegistrationKeyForCoordinate(coordinate string) (AppRegistrationKey, error) {
	_, repository, id, err := protocol.ParseAppRegistrationCoordinate(coordinate)
	if err != nil {
		return AppRegistrationKey{}, err
	}
	return AppRegistrationKey{Repository: repository, ID: id}, nil
}

type AppRegistrationRecord struct {
	Key                             AppRegistrationKey         `json:"key"`
	Coordinate                      string                     `json:"coordinate"`
	ProjectionGeneration            string                     `json:"projection_generation"`
	App                             protocol.AppRegistrationV1 `json:"app"`
	AppJSON                         json.RawMessage            `json:"app_json"`
	EventID                         string                     `json:"event_id"`
	PreviousEventID                 string                     `json:"previous_event_id,omitempty"`
	Author                          string                     `json:"author"`
	CreatedAt                       int64                      `json:"created_at"`
	Policy                          string                     `json:"policy"`
	PolicyEventID                   string                     `json:"policy_event_id"`
	OriginsEventID                  string                     `json:"origins_event_id"`
	CanonicalDataDigest             string                     `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                     `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness               `json:"completeness"`
	Reason                          ReasonCode                 `json:"reason,omitempty"`
	ProjectionDigest                string                     `json:"projection_digest"`
	RowRevision                     uint64                     `json:"row_revision"`
}

// Revoked reports whether the projected revision is the lineage's tombstone.
func (r AppRegistrationRecord) Revoked() bool { return r.App.Revoked() }

type AppRegistrationQuery struct {
	Repository     string `json:"repository"`
	Coordinate     string `json:"coordinate,omitempty"`
	ID             string `json:"id,omitempty"`
	EventID        string `json:"event_id,omitempty"`
	IncludeRevoked bool   `json:"include_revoked,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

func CanonicalAppRegistrationRecord(input AppRegistrationRecord) (AppRegistrationRecord, error) {
	out := input
	canonical, err := protocol.CanonicalAppRegistrationV1(input.App)
	if err != nil {
		return AppRegistrationRecord{}, err
	}
	key, err := AppRegistrationKeyForCoordinate(canonical.AppCoordinate)
	if err != nil {
		return AppRegistrationRecord{}, err
	}
	if key != input.Key {
		return AppRegistrationRecord{}, fmt.Errorf("app registration identity does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != canonical.AppCoordinate {
		return AppRegistrationRecord{}, fmt.Errorf("app registration coordinate disagrees with its payload")
	}
	out.Coordinate = canonical.AppCoordinate
	if !lowerHexEventID(input.EventID) {
		return AppRegistrationRecord{}, fmt.Errorf("app registration event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return AppRegistrationRecord{}, fmt.Errorf("app registration previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return AppRegistrationRecord{}, fmt.Errorf("app registration policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return AppRegistrationRecord{}, fmt.Errorf("app registration policy revision disagrees with its payload")
	}
	if input.OriginsEventID != "" && input.OriginsEventID != canonical.OriginsEventID {
		return AppRegistrationRecord{}, fmt.Errorf("app registration origins pin disagrees with its payload")
	}
	out.Policy, out.PolicyEventID, out.OriginsEventID = canonical.Policy, canonical.PolicyEventID, canonical.OriginsEventID
	out.App = canonical
	if out.AppJSON, err = canonicalPayloadJSON(canonical, input.AppJSON, "app registration"); err != nil {
		return AppRegistrationRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.AppJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("app-registration", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
			"origins=" + out.OriginsEventID,
		})
	return out, nil
}

func (r AppRegistrationRecord) Clone() AppRegistrationRecord {
	out := r
	out.AppJSON = append(json.RawMessage(nil), r.AppJSON...)
	out.App.RedirectURIPatterns = append([]string(nil), r.App.RedirectURIPatterns...)
	out.App.ScopeProfiles = append([]protocol.AppScopeProfile(nil), r.App.ScopeProfiles...)
	if r.App.RevokedAt != nil {
		revoked := *r.App.RevokedAt
		out.App.RevokedAt = &revoked
	}
	return out
}
