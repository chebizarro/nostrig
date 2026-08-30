package protocol

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

func TestDecodeRepositoryPolicyValid(t *testing.T) {
	keys := policyTestKeys(3)
	data := map[string]any{
		"schema":                SchemaRepositoryPolicyV1,
		"writers":               []string{keys[0]},
		"checkpoint_publishers": []string{keys[1]},
		"coordination": map[string]any{
			"mode": CoordinationCoordinated, "authorities": []string{keys[2]},
			"default_lease_seconds": int64(300), "max_lease_seconds": int64(3600),
		},
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := DecodeRepositoryPolicy(policyEntity(encoded, keys[0]))
	if err != nil {
		t.Fatal(err)
	}
	if policy.Coordination.Mode != CoordinationCoordinated || policy.Coordination.Authorities[0] != keys[2] {
		t.Fatalf("decoded policy = %#v", policy)
	}
}

func TestDecodeRepositoryPolicyRejectsUnknownAndDuplicateFields(t *testing.T) {
	key := policyTestKeys(1)[0]
	validCoordination := `"coordination":{"mode":"coordinated","authorities":["` + key + `"],"default_lease_seconds":300,"max_lease_seconds":3600}`
	for name, raw := range map[string]string{
		"unknown top field":      `{"schema":"manifest.repository-policy.v1","writers":[],"checkpoint_publishers":[],` + validCoordination + `,"future":true}`,
		"duplicate top field":    `{"schema":"manifest.repository-policy.v1","writers":[],"writers":[],"checkpoint_publishers":[],` + validCoordination + `}`,
		"unknown nested field":   `{"schema":"manifest.repository-policy.v1","writers":[],"checkpoint_publishers":[],"coordination":{"mode":"coordinated","authorities":["` + key + `"],"default_lease_seconds":300,"max_lease_seconds":3600,"threshold":1}}`,
		"duplicate nested field": `{"schema":"manifest.repository-policy.v1","writers":[],"checkpoint_publishers":[],"coordination":{"mode":"coordinated","mode":"eventual","authorities":[],"default_lease_seconds":300,"max_lease_seconds":3600}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeRepositoryPolicy(policyEntity([]byte(raw), key)); err == nil {
				t.Fatal("malformed policy was accepted")
			}
		})
	}
}

func TestValidateRepositoryPolicyPubKeyCanonicalization(t *testing.T) {
	keys := policyTestKeys(2)
	base := validRepositoryPolicy(keys[0])
	for name, mutate := range map[string]func(*RepositoryPolicy){
		"unsorted":                      func(policy *RepositoryPolicy) { policy.Writers = []string{keys[1], keys[0]} },
		"duplicate":                     func(policy *RepositoryPolicy) { policy.Writers = []string{keys[0], keys[0]} },
		"invalid":                       func(policy *RepositoryPolicy) { policy.Writers = []string{"not-a-pubkey"} },
		"uppercase":                     func(policy *RepositoryPolicy) { policy.Writers = []string{strings.ToUpper(keys[0])} },
		"missing writers":               func(policy *RepositoryPolicy) { policy.Writers = nil },
		"missing checkpoint publishers": func(policy *RepositoryPolicy) { policy.CheckpointPublishers = nil },
		"missing authorities":           func(policy *RepositoryPolicy) { policy.Coordination.Authorities = nil },
	} {
		t.Run(name, func(t *testing.T) {
			policy := base
			mutate(&policy)
			if err := ValidateRepositoryPolicy(policy); err == nil {
				t.Fatal("invalid pubkey list was accepted")
			}
		})
	}
}

func TestValidateRepositoryPolicyCoordinationInvariants(t *testing.T) {
	key := policyTestKeys(1)[0]
	for name, policy := range map[string]RepositoryPolicy{
		"coordinated without authority": {
			Schema: SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: RepositoryCoordinationPolicy{Mode: CoordinationCoordinated, Authorities: []string{}, DefaultLeaseSeconds: 1, MaxLeaseSeconds: 2},
		},
		"eventual with authority": {
			Schema: SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: RepositoryCoordinationPolicy{Mode: CoordinationEventual, Authorities: []string{key}, DefaultLeaseSeconds: 1, MaxLeaseSeconds: 2},
		},
		"unknown mode": {
			Schema: SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: RepositoryCoordinationPolicy{Mode: "threshold", Authorities: []string{}, DefaultLeaseSeconds: 1, MaxLeaseSeconds: 2},
		},
		"zero default": {
			Schema: SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: RepositoryCoordinationPolicy{Mode: CoordinationEventual, Authorities: []string{}, MaxLeaseSeconds: 2},
		},
		"default exceeds max": {
			Schema: SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: RepositoryCoordinationPolicy{Mode: CoordinationEventual, Authorities: []string{}, DefaultLeaseSeconds: 3, MaxLeaseSeconds: 2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateRepositoryPolicy(policy); err == nil {
				t.Fatal("invalid coordination policy was accepted")
			}
		})
	}
}

func policyTestKeys(count int) []string {
	keys := make([]string, count)
	for index := range keys {
		keys[index] = gonostr.Generate().Public().Hex()
	}
	sort.Strings(keys)
	return keys
}

func policyEntity(data []byte, owner string) CollaborationEntity {
	return CollaborationEntity{
		Schema: SchemaCollaborationEntityV1,
		Type:   EntityPolicy,
		Scope:  "30617:" + owner + ":repo",
		ID:     "current",
		Data:   data,
	}
}

func validRepositoryPolicy(authority string) RepositoryPolicy {
	return RepositoryPolicy{
		Schema:               SchemaRepositoryPolicyV1,
		Writers:              []string{},
		CheckpointPublishers: []string{},
		Coordination: RepositoryCoordinationPolicy{
			Mode: CoordinationCoordinated, Authorities: []string{authority},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
}
