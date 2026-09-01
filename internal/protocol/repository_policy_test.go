package protocol

import (
	"encoding/json"
	"errors"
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

// TestTwoCoordinatorsCannotBeConfiguredForOneEpoch is the proving test for the
// Phase 1 coordinator-epoch-safety criterion: two coordinators cannot be
// configured for one coordination epoch without an explicit threshold/election
// policy, and the reserved declarations that would express one are not
// implemented in this contract revision, so every multi-coordinator policy
// fails closed at validation.
func TestTwoCoordinatorsCannotBeConfiguredForOneEpoch(t *testing.T) {
	keys := policyTestKeys(3)
	coordinated := func(epoch CoordinationEpochPolicy, authorities ...string) RepositoryPolicy {
		policy := validRepositoryPolicy(keys[0])
		policy.Coordination.Authorities = append([]string(nil), authorities...)
		policy.Coordination.EpochPolicy = epoch
		return policy
	}

	// One coordinator is the only configuration that yields coordination
	// capability, with or without the explicit single declaration.
	for name, policy := range map[string]RepositoryPolicy{
		"implicit single": coordinated("", keys[0]),
		"explicit single": coordinated(EpochPolicySingle, keys[0]),
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateRepositoryPolicy(policy); err != nil {
				t.Fatalf("single-authority policy was rejected: %v", err)
			}
			authority, err := policy.Coordination.EpochAuthority()
			if err != nil || authority != keys[0] {
				t.Fatalf("epoch authority=%q err=%v want %q", authority, err, keys[0])
			}
		})
	}

	// Every way of naming more than one coordinator for one epoch is refused.
	for name, policy := range map[string]RepositoryPolicy{
		"two undeclared":      coordinated("", keys[0], keys[1]),
		"three undeclared":    coordinated("", keys[0], keys[1], keys[2]),
		"two claiming single": coordinated(EpochPolicySingle, keys[0], keys[1]),
		"two via threshold":   coordinated(EpochPolicyThreshold, keys[0], keys[1]),
		"two via election":    coordinated(EpochPolicyElection, keys[0], keys[1]),
		"two via unknown":     coordinated("quorum", keys[0], keys[1]),
		"one via threshold":   coordinated(EpochPolicyThreshold, keys[0]),
		"one via election":    coordinated(EpochPolicyElection, keys[0]),
		"zero authorities":    coordinated(""),
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateRepositoryPolicy(policy); err == nil {
				t.Fatal("epoch-unsafe coordination policy was accepted")
			}
			if _, err := policy.Coordination.EpochAuthority(); !errors.Is(err, ErrCoordinationEpochUnsafe) {
				t.Fatalf("epoch authority error=%v want ErrCoordinationEpochUnsafe", err)
			}
		})
	}

	// The reserved declarations are additive schema, not accidental acceptance:
	// they decode, and they are refused for want of an implementation rather
	// than for being unrecognized.
	for _, epoch := range []CoordinationEpochPolicy{EpochPolicyThreshold, EpochPolicyElection} {
		policy := coordinated(epoch, keys[0], keys[1])
		_, err := policy.Coordination.EpochAuthority()
		if err == nil || !strings.Contains(err.Error(), "no implementation in this contract revision") {
			t.Fatalf("reserved epoch policy %q error=%v", epoch, err)
		}
	}

	// An eventual repository has no coordination epoch to declare.
	eventual := validRepositoryPolicy(keys[0])
	eventual.Coordination.Mode = CoordinationEventual
	eventual.Coordination.Authorities = []string{}
	eventual.Coordination.EpochPolicy = EpochPolicySingle
	if err := ValidateRepositoryPolicy(eventual); err == nil {
		t.Fatal("eventual policy declaring an epoch policy was accepted")
	}
}

// TestRepositoryPolicyEpochFieldIsAdditive pins that epoch_policy is an additive
// field: policy JSON written before it still decodes and still means "single".
func TestRepositoryPolicyEpochFieldIsAdditive(t *testing.T) {
	key := policyTestKeys(1)[0]
	legacy := `{"schema":"` + SchemaRepositoryPolicyV1 + `","writers":[],"checkpoint_publishers":[],` +
		`"coordination":{"mode":"coordinated","authorities":["` + key + `"],` +
		`"default_lease_seconds":300,"max_lease_seconds":3600}}`
	policy, err := DecodeRepositoryPolicy(policyEntity([]byte(legacy), key))
	if err != nil {
		t.Fatalf("pre-epoch policy did not decode: %v", err)
	}
	if policy.Coordination.EpochPolicy != "" {
		t.Fatalf("absent epoch_policy decoded as %q", policy.Coordination.EpochPolicy)
	}
	authority, err := policy.Coordination.EpochAuthority()
	if err != nil || authority != key {
		t.Fatalf("pre-epoch policy authority=%q err=%v want %q", authority, err, key)
	}

	// The same document naming a second coordinator is refused at decode.
	twoKeys := policyTestKeys(2)
	unsafe := `{"schema":"` + SchemaRepositoryPolicyV1 + `","writers":[],"checkpoint_publishers":[],` +
		`"coordination":{"mode":"coordinated","authorities":["` + twoKeys[0] + `","` + twoKeys[1] + `"],` +
		`"default_lease_seconds":300,"max_lease_seconds":3600}}`
	if _, err := DecodeRepositoryPolicy(policyEntity([]byte(unsafe), twoKeys[0])); err == nil {
		t.Fatal("two-coordinator policy document was decoded as usable policy evidence")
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
