package taskfabric

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

var updateMutationContract = flag.Bool("update-mutation-contract", false, "rewrite the exported mutation contract")

// The mutation contract a non-Go client is held to.
//
// The registry is the only authoritative mapping from a stable CLI operation to
// a ContextVM method, its parameters, and whether a client may durably hold a
// signed request for it before any relay has seen it. A browser that kept its
// own copy of that mapping would drift from it silently -- and the failure mode
// is not a broken build, it is a caller signing a command the coordinator will
// refuse, or worse, a client queueing an operation whose outcome only the
// authority can decide.
//
// So the contract is exported rather than described, and the web client is
// certified against these bytes exactly as its semantic core is certified
// against the materializer vectors. This file adds no production behaviour: it
// reads the registry and writes what it found.
type mutationContract struct {
	Schema string `json:"schema"`
	// Transport constants a client cannot infer from the method list.
	Transport transportContract `json:"transport"`
	Methods   []methodContract  `json:"methods"`
	// QueueProbes freeze the offline-eligibility decision for concrete
	// parameter sets, including the refusals. An allowlist is only meaningful
	// alongside the things it refuses.
	QueueProbes []queueProbe `json:"queue_probes"`
}

type transportContract struct {
	IntentKind            int      `json:"intent_kind"`
	StoredGiftWrapKind    int      `json:"stored_gift_wrap_kind"`
	EphemeralGiftWrapKind int      `json:"ephemeral_gift_wrap_kind"`
	SealKind              int      `json:"seal_kind"`
	IntentSchemaTag       string   `json:"intent_schema_tag"`
	JSONRPCVersion        string   `json:"jsonrpc_version"`
	CorrelationTags       []string `json:"correlation_tags"`
	// GiftWrapTimestampWindowSeconds is how far before its real instant a
	// NIP-59 wrap may claim to have been created, and therefore how far back a
	// response query must look. A waiter that asked for responses since its own
	// command was told there were none and reported a definitive rejection as
	// an ambiguous timeout.
	GiftWrapTimestampWindowSeconds int64 `json:"gift_wrap_timestamp_window_seconds"`
}

type methodContract struct {
	CLIOperation string   `json:"cli_operation"`
	Method       string   `json:"method"`
	Mutation     string   `json:"mutation,omitempty"`
	Revision     string   `json:"revision"`
	OfflineQueue string   `json:"offline_queue"`
	Required     []string `json:"required,omitempty"`
	Optional     []string `json:"optional,omitempty"`
}

type queueProbe struct {
	About        string         `json:"about"`
	CLIOperation string         `json:"cli_operation"`
	Params       map[string]any `json:"params"`
	// Error is the exact refusal string, or empty when the operation is
	// queueable with these parameters.
	Error string `json:"error,omitempty"`
}

const mutationContractPath = "testdata/v1/mutation-contract.json"

func mutationContractProbes() []queueProbe {
	return []queueProbe{
		{
			About:        "an ordinary create is queueable",
			CLIOperation: "task-create",
			Params:       map[string]any{"title": "offline task", "description": "written on a train"},
		},
		{
			About:        "a create that presumes an allocated display name is not",
			CLIOperation: "task-create",
			Params:       map[string]any{"title": "offline task", "allocate_display_id": true},
		},
		{
			About:        "a create that asks for certification is not",
			CLIOperation: "task-create",
			Params:       map[string]any{"title": "offline task", "certify_alias": true},
		},
		{
			About:        "a reviewed field update is queueable",
			CLIOperation: "task-update",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "title": "renamed"},
		},
		{
			About:        "a status change is an authority decision, not a field edit",
			CLIOperation: "task-update",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "status": "closed"},
		},
		{
			About:        "so is an assignment",
			CLIOperation: "task-update",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "assignee": "alice"},
		},
		{
			About:        "an update that changes nothing queueable is refused",
			CLIOperation: "task-update",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64)},
		},
		{
			About:        "clearing a field a client may not set is the same bypass",
			CLIOperation: "task-update",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "clear_fields": []any{"assignee"}},
		},
		{
			// The strict-V3 base is a concurrency token, not mutated content,
			// exactly as base_event_id is. Both languages have to treat it as
			// routing: a client that counted it as a changed field would refuse
			// a queued V3-only write as though the caller had asked to update
			// an unqueueable field, which is a refusal with no cause
			// (nostrig-gsg6, nostrig-wlp5).
			About:        "a V3-only write carrying the strict-V3 base is queueable; the token is routing, not content",
			CLIOperation: "task-update",
			Params: map[string]any{
				"task_id": "task-1", "base_event_id": strings.Repeat("a", 64),
				"expected_frontier_digest": strings.Repeat("b", 64), "design": "a design body",
			},
		},
		{
			// ...and it is routing rather than a free pass. Carrying the token
			// must not make an otherwise-empty update look like a change, or a
			// client could queue a command that asks for nothing.
			About:        "the strict-V3 base alone is not a change; an update that asks for nothing is still refused",
			CLIOperation: "task-update",
			Params: map[string]any{
				"task_id": "task-1", "base_event_id": strings.Repeat("a", 64),
				"expected_frontier_digest": strings.Repeat("b", 64),
			},
		},
		{
			About:        "a comment is queueable",
			CLIOperation: "task-comment-add",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "body": "noted"},
		},
		{
			About:        "a note is queueable",
			CLIOperation: "task-note-add",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "body": "noted"},
		},
		{
			About:        "editing a comment is not",
			CLIOperation: "task-comment-edit",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "comment_id": strings.Repeat("b", 64), "body": "edited"},
		},
		{
			About:        "closing a task is not",
			CLIOperation: "task-close",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64)},
		},
		{
			About:        "claiming is not: a lease is decided at submission time",
			CLIOperation: "task-claim",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64)},
		},
		{
			About:        "assigning is not",
			CLIOperation: "task-assign",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "assignee": "alice"},
		},
		{
			About:        "pinning is",
			CLIOperation: "task-pin",
			Params:       map[string]any{"task_id": "task-1", "base_event_id": strings.Repeat("a", 64)},
		},
		{
			About:        "remembering a memory is",
			CLIOperation: "memory-remember",
			Params:       map[string]any{"identifier": "note-1", "content": "remembered"},
		},
		{
			About:        "forgetting one is not",
			CLIOperation: "memory-forget",
			Params:       map[string]any{"identifier": "note-1"},
		},
		{
			About:        "an unknown operation fails closed",
			CLIOperation: "task-invent",
			Params:       map[string]any{},
		},
	}
}

func buildMutationContract() mutationContract {
	descriptors := MethodDescriptors()
	methods := make([]methodContract, 0, len(descriptors))
	for _, descriptor := range descriptors {
		if strings.TrimSpace(descriptor.CLIOperation) == "" {
			continue
		}
		methods = append(methods, methodContract{
			CLIOperation: descriptor.CLIOperation,
			Method:       descriptor.Name,
			Mutation:     string(descriptor.Mutation),
			Revision:     string(descriptor.Revision),
			OfflineQueue: string(descriptor.OfflineQueue),
			Required:     append([]string(nil), descriptor.Parameters.Required...),
			Optional:     append([]string(nil), descriptor.Parameters.Optional...),
		})
	}
	sort.Slice(methods, func(i, j int) bool { return methods[i].CLIOperation < methods[j].CLIOperation })

	probes := mutationContractProbes()
	for i := range probes {
		if err := QueueEligibilityForCLIOperation(probes[i].CLIOperation, probes[i].Params); err != nil {
			probes[i].Error = err.Error()
		} else {
			probes[i].Error = ""
		}
	}

	return mutationContract{
		Schema: "manifest.mutation-contract.v1",
		Transport: transportContract{
			IntentKind:                     nip34.KindContextVMIntent,
			StoredGiftWrapKind:             1059,
			EphemeralGiftWrapKind:          21059,
			SealKind:                       13,
			IntentSchemaTag:                nip34.TaskIntentSchema,
			JSONRPCVersion:                 "2.0",
			CorrelationTags:                []string{"e", "correlation", "request"},
			GiftWrapTimestampWindowSeconds: int64(giftWrapTimestampWindow / time.Second),
		},
		Methods:     methods,
		QueueProbes: probes,
	}
}

// TestMutationContractExport regenerates the exported contract under
// -update-mutation-contract and then re-verifies it from disk, so the file
// always describes the registry this build actually has.
func TestMutationContractExport(t *testing.T) {
	contract := buildMutationContract()
	encoded, err := json.MarshalIndent(contract, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')

	if *updateMutationContract {
		if err := os.MkdirAll(filepath.Dir(mutationContractPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mutationContractPath, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stored, err := os.ReadFile(mutationContractPath)
	if err != nil {
		t.Fatalf("read exported mutation contract: %v; run go test ./internal/taskfabric -update-mutation-contract", err)
	}
	if !bytes.Equal(stored, encoded) {
		t.Fatal("the exported mutation contract no longer matches the registry; run go test ./internal/taskfabric -update-mutation-contract and re-run the web certification")
	}

	// The contract is only useful if it actually constrains something: a file
	// that refused nothing would certify an allowlist with no deny side.
	var refusals, allowed int
	for _, probe := range contract.QueueProbes {
		if probe.Error == "" {
			allowed++
		} else {
			refusals++
		}
	}
	if refusals == 0 || allowed == 0 {
		t.Fatalf("queue probes must exercise both sides: %d allowed, %d refused", allowed, refusals)
	}
	if len(contract.Methods) == 0 {
		t.Fatal("the registry exported no CLI-addressable methods")
	}
}
