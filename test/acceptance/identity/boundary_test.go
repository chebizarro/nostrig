package identity

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/identitydaemon"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The declared boundary of this journey, pinned so it cannot grow quietly.
//
// # What changed, and why this test is now executable
//
// This used to be a SOURCE-LEVEL comparison. The shipped adapters lived in
// cmd/manifest, which is package main and cannot be imported, so this harness
// supplied its own and the two were held together by parsing both files and
// comparing the Build* function names each one called. That check was chosen
// deliberately over no check at all, and its weakness was stated in the same
// breath: a function name appearing in a file says nothing about the parents it
// named, the epoch it committed to, or whether it was signed at all.
//
// The adapters were extracted into internal/identityadapter (nostrig-7lvd), so
// this journey now drives the code cmd/manifest runs. The question therefore
// changes from "do two implementations look alike" to "did the one
// implementation actually emit every family it can emit", and that is a
// question about artifacts rather than about source.
//
// # The boundary that remains
//
// One seam is substituted: the relay hop. journeyTransport stands in for
// identityadapter.RelayTransport, because a hermetic journey has no relay and
// no live coordinator. Everything above that line -- evidence loading, causal
// parents, epoch derivation, signing through the NIP-46 authority seam,
// BuildMutationCommand, the NIP-59 gift wrap, and the acknowledgement contract
// -- is production code and is exercised below.
//
// THERE ARE NO DECLARED BUILDER EXCEPTIONS. BuildMutationCommand used to be the
// single enumerated one, because the harness ingested operations directly and
// never built the ContextVM envelope. It now does, through the shipped adapter,
// and the assertion below fails if it stops.
func TestTheAdapterBoundaryIsNoWiderThanDeclared(t *testing.T) {
	f := newFixture(t)
	f.publishFoundation()
	f.grantRetainedMember()
	f.sealTeamAsPrivate()
	f.startDaemon()

	// One whole membership lifecycle, so every family the shipped adapters can
	// emit has an occasion to be emitted: a binding, a grant, the rotation and
	// sealed deliveries a private team requires, and a revocation.
	userID := f.provisionUser("boundary@example.com", "employee-42")
	f.provisionGroup(userID)
	f.bindUser(t, userID)
	f.reconcileUntilSettled(t, "boundary provisioning")
	if response := f.deactivateUser(userID); response.code != http.StatusAccepted && response.code != http.StatusOK {
		t.Fatalf("boundary deprovisioning: SCIM deactivate = %d %s", response.code, response.body)
	}
	f.reconcileUntilSettled(t, "boundary deprovisioning")

	emitted := map[string]bool{}
	artifacts := append(append([]identitydaemon.Artifact(nil), f.bindings.published...), f.provisioner.published...)
	if len(artifacts) == 0 {
		t.Fatal("the journey published nothing; this comparison would prove nothing")
	}
	for _, artifact := range artifacts {
		if len(artifact.GiftWrapEventJSON) != 0 {
			wrap := decodeEvent(t, artifact.GiftWrapEventJSON)
			// A wrap that is not a sealed NIP-59 envelope addressed to the
			// coordinator would mean the transport step was skipped rather
			// than exercised.
			if recipient, ok := nip34.TagFirst(wrap, "p"); ok && recipient == f.coordinator && wrap.Content != "" {
				emitted["contextvm/gift-wrap"] = true
			}
		}
		inner := decodeEvent(t, artifact.InnerEventJSON)
		// The ContextVM command envelope, which is what BuildMutationCommand
		// produces: the intent kind, the resolved registry method, and the
		// recipient the wrap was addressed to.
		if inner.Kind == gonostr.Kind(nip34.KindContextVMIntent) {
			if method, ok := nip34.TagFirst(inner, "method"); ok && strings.TrimSpace(method) != "" {
				emitted["contextvm/command"] = true
			}
		}
		for name, raw := range artifactParams(t, artifact) {
			switch name {
			case "identity_binding_event":
				emitted["identity/binding-entity"] = true
			case "rotation_event":
				emitted[securityFamily(t, raw)] = true
			case "security_event":
				emitted[securityFamily(t, raw)] = true
			case "distribution_events":
				var wraps []*gonostr.Event
				if json.Unmarshal(raw, &wraps) == nil && len(wraps) != 0 {
					emitted["security/key-distribute"] = true
				}
			}
		}
	}

	// Every family the shipped adapters build. A family that stopped being
	// emitted -- because a code path was lost, or because this journey stopped
	// reaching it -- fails here rather than passing while covering less.
	required := []string{
		"contextvm/command",
		"contextvm/gift-wrap",
		"identity/binding-entity",
		"security/grant",
		"security/key-distribute",
		"security/key-rotate",
		"security/revoke",
	}
	missing := []string{}
	for _, family := range required {
		if !emitted[family] {
			missing = append(missing, family)
		}
	}
	if len(missing) != 0 {
		sort.Strings(missing)
		t.Fatalf("the journey drove the shipped adapters but never emitted %v.\n"+
			"Either the adapter stopped building them, or this journey stopped reaching the path that does.", missing)
	}

	// The other direction: this harness must not reacquire builders of its own.
	// If it does, the two implementations are back, and this test would keep
	// passing on the harness's copy while the shipped adapter rotted.
	if built := builderCalls(t, filepath.Join(repositoryRoot(t), "test", "acceptance", "identity", "adapters_test.go")); len(built) != 0 {
		t.Fatalf("the harness adapters build %v of their own.\n"+
			"The adapters here must delegate to internal/identityadapter; a signed event constructed in this\n"+
			"file is a second implementation that this journey can no longer tell apart from the shipped one.", built)
	}
}

// securityFamily decodes one published security operation and names the family
// it belongs to, so the assertion is about the signed payload rather than about
// the parameter it arrived under.
func securityFamily(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode published security operation: %v", err)
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		t.Fatalf("the published security operation is not valid: %v", err)
	}
	payload, err := protocol.DecodeSecurityOperation(*operation, int64(event.CreatedAt))
	if err != nil {
		t.Fatalf("the published security operation does not decode: %v", err)
	}
	switch payload.(type) {
	case protocol.SecurityGrantOperationV1:
		return "security/grant"
	case protocol.SecurityRevokeOperationV1:
		return "security/revoke"
	case protocol.TeamKeyRotationV1:
		return "security/key-rotate"
	default:
		t.Fatalf("the published security operation is an unrecognized family %T", payload)
		return ""
	}
}

// builderCalls returns every Build* function one file calls.
func builderCalls(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, body, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	seen := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(selector.Sel.Name, "Build") {
			return true
		}
		seen[selector.Sel.Name] = true
		return true
	})
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root %s has no go.mod: %v", root, err)
	}
	return root
}
