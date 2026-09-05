package protocol

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestConversationReferenceAcceptedAndNormalizedWithoutFetching(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	raw := strings.Replace(server.URL, "https://", "HTTPS://", 1) + "/thread///?page=2"
	ref, err := CanonicalConversationReferenceV1(ConversationReferenceV1{Kind: ConversationKindSlack, Label: "Support thread", URL: raw})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(ref.URL, "/") || !strings.HasSuffix(ref.URL, "thread?page=2") {
		t.Fatalf("normalized URL = %q", ref.URL)
	}
	if requests.Load() != 0 {
		t.Fatalf("URL validation performed %d outbound requests", requests.Load())
	}
}

func TestConversationReferenceRefusedURLsAreRedacted(t *testing.T) {
	secrets := []string{"hunter2", "top-secret-token"}
	cases := []string{
		"https://alice:hunter2@example.com/thread",
		"https://example.com/thread?access_token=top-secret-token",
		"http://example.com/thread",
	}
	for _, raw := range cases {
		_, err := CanonicalConversationReferenceV1(ConversationReferenceV1{Kind: ConversationKindURL, Label: "Thread", URL: raw})
		if err == nil {
			t.Fatalf("accepted unsafe URL %q", raw)
		}
		for _, secret := range secrets {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error disclosed secret: %q", err)
			}
		}
		if strings.Contains(err.Error(), raw) {
			t.Fatalf("error echoed refused URL: %q", err)
		}
	}
}

func TestConversationOriginsAcceptedAndRefusedVectors(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, _ := EntityDValue(EntityPolicy, repository, "current")
	payload := ConversationOriginsV1{
		Schema: SchemaConversationOriginsV1, Repository: repository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
		Origins: []string{"https://mail.example.com", "https://support.slack.com"},
	}
	entity, err := BuildConversationOriginsEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := DecodeConversationOrigins(entity); err != nil || len(decoded.Origins) != 2 {
		t.Fatalf("decode = %+v err=%v", decoded, err)
	}
	ref := ConversationReferenceV1{Kind: ConversationKindEmail, Label: "Customer email", URL: "https://mail.example.com/messages/42"}
	if !ConversationOriginAllowed(payload, ref.URL) {
		t.Fatal("allowlisted origin was refused")
	}
	if ConversationOriginAllowed(payload, "https://evil.example/messages/42") {
		t.Fatal("unallowlisted origin was accepted")
	}
	refused := []ConversationOriginsV1{
		func() ConversationOriginsV1 { p := payload; p.Origins = []string{"http://mail.example.com"}; return p }(),
		func() ConversationOriginsV1 {
			p := payload
			p.Origins = []string{"https://user:pass@mail.example.com"}
			return p
		}(),
		func() ConversationOriginsV1 {
			p := payload
			p.Origins = []string{"https://mail.example.com/path"}
			return p
		}(),
	}
	for _, candidate := range refused {
		if _, err := CanonicalConversationOriginsV1(candidate); err == nil {
			t.Fatalf("accepted refused origins vector %+v", candidate.Origins)
		}
	}
}

func TestConversationMutationAcceptedAndRefusedVectors(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, _ := EntityDValue(EntityPolicy, repository, "current")
	origins, _ := ConversationOriginsCoordinate(repository)
	ref := ConversationReferenceV1{Kind: ConversationKindSlack, Label: "Slack", URL: "https://support.slack.com/archives/1"}
	id, _ := ConversationReferenceID(ref)
	customer, _ := CustomerCoordinate(owner, repository, "acme")
	payload := ConversationMutationV1{
		Schema: SchemaConversationMutationV1, TargetKind: ConversationTargetTask, Target: "task-1",
		ReferenceID: id, Reference: &ref, Origins: origins, OriginsEventID: strings.Repeat("b", 64),
		Customer: customer, CustomerEventID: strings.Repeat("c", 64),
		PreviousFrontierDigest: FrontierDigest(nil),
	}
	operation, err := BuildConversationOperation(OpConversationLink, repository, "30910:"+owner+":"+policyD, strings.Repeat("d", 64), nil, payload)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := DecodeConversationMutation(operation); err != nil || decoded.ReferenceID != id {
		t.Fatalf("decode = %+v err=%v", decoded, err)
	}
	bad := operation
	bad.TaskID = "other"
	if _, err := DecodeConversationMutation(bad); err == nil {
		t.Fatal("accepted mismatched task target")
	}
}
