package taskfabric

import (
	"context"
	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"strings"
	"testing"
	"time"
)

type identityStateStub struct {
	authority      indexstore.IdentityAuthorityRecord
	authorityFound bool
	binding        indexstore.IdentityBindingRecord
	bindingFound   bool
}

func (s *identityStateStub) LoadIdentityAuthority(context.Context, string) (indexstore.IdentityAuthorityRecord, bool, error) {
	return s.authority, s.authorityFound, nil
}
func (s *identityStateStub) LoadIdentityBinding(context.Context, indexstore.IdentityBindingKey) (indexstore.IdentityBindingRecord, bool, error) {
	return s.binding, s.bindingFound, nil
}
func TestIdentityBindingRequiresConfiguredAuthority(t *testing.T) {
	var ownerKey, authorityKey, outsiderKey gonostr.SecretKey
	ownerKey[31] = 41
	authorityKey[31] = 42
	outsiderKey[31] = 43
	owner := ownerKey.Public().Hex()
	authority := authorityKey.Public().Hex()
	repo := "30617:" + owner + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repo, "current")
	policy := "30910:" + owner + ":" + policyD
	authorityEventID := strings.Repeat("d", 64)
	coord, _ := protocol.IdentityAuthorityCoordinate(repo)
	payload := protocol.IdentityBindingV1{Schema: protocol.SchemaIdentityBindingV1, Repository: repo, Policy: policy, PolicyEventID: strings.Repeat("a", 64), IdentityAuthority: coord, IdentityAuthorityEventID: authorityEventID, Issuer: "https://id.example", SubjectHash: strings.Repeat("b", 64), PubKey: strings.Repeat("c", 64), Action: protocol.IdentityBindingBind}
	event, err := manifestnostr.BuildIdentityBindingEntityEvent(payload, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err = event.Sign(outsiderKey); err != nil {
		t.Fatal(err)
	}
	state := &identityStateStub{authorityFound: true, authority: indexstore.IdentityAuthorityRecord{Repository: repo, EventID: authorityEventID, Completeness: indexstore.CompletenessComplete, Authority: protocol.IdentityAuthorityV1{Repository: repo, AuthorityPubKey: authority}}}
	preparer := &IdentityMutationPreparer{State: state}
	_, err = preparer.PrepareIdentityBinding(context.Background(), IdentityPublishRequest{Repository: repo, SignedEntity: *event, CommandID: "command", CommandSigner: outsiderKey.Public().Hex()})
	if err == nil || !strings.Contains(err.Error(), "not the identity authority") {
		t.Fatalf("non-authority bind err=%v", err)
	}
	event, err = manifestnostr.BuildIdentityBindingEntityEvent(payload, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err = event.Sign(authorityKey); err != nil {
		t.Fatal(err)
	}
	bundle, err := preparer.PrepareIdentityBinding(context.Background(), IdentityPublishRequest{Repository: repo, SignedEntity: *event, CommandID: "command", CommandSigner: authority})
	if err != nil || bundle.ResourceKind != ResourceKindIdentityBinding {
		t.Fatalf("authority bind bundle=%#v err=%v", bundle, err)
	}
}
func TestIdentityRegistryParametersAreExact(t *testing.T) {
	want := map[string]string{"identity/authority-set": "repo_addr,identity_authority_event,expected_event_id", "identity/bind": "repo_addr,identity_binding_event,expected_event_id", "identity/unbind": "repo_addr,identity_binding_event,expected_event_id", "identity/rotate": "repo_addr,identity_binding_event,expected_event_id"}
	for name, expected := range want {
		d, ok := methodDescriptor(name)
		if !ok {
			t.Fatalf("%s not registered", name)
		}
		all := append(append([]string{}, d.Parameters.Required...), d.Parameters.Optional...)
		if strings.Join(all, ",") != expected {
			t.Fatalf("%s params=%v", name, all)
		}
	}
}
