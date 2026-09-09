package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

func TestMemoryRememberDryRunSignsOperationWithCommandIdentity(t *testing.T) {
	signerKey := gonostr.Generate()
	t.Setenv("NOSTR_PRIVATE_KEY", signerKey.Hex())
	repository := "30617:" + signerKey.Public().Hex() + ":repo"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + signerKey.Public().Hex() + ":" + policyD
	recipient := gonostr.Generate().Public().Hex()
	run := func(key string) (mutationEnvelope, protocol.MemoryAppendPayload, *gonostr.Event) {
		args := []string{"memory", "remember", "body text", "--json", "--title", "Title", "--tag", "two", "--tag", "one",
			"--repo-addr", repository, "--policy", policy, "--policy-event-id", strings.Repeat("b", 64), "--recipient", recipient, "--dry-run"}
		if key != "" {
			args = append(args, "--key", key)
		}
		cmd := newRootCmd()
		cmd.SetArgs(args)
		var output bytes.Buffer
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		var envelope mutationEnvelope
		if err := json.Unmarshal(output.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		var result struct {
			OperationEvent gonostr.Event `json:"operation_event"`
		}
		if err := json.Unmarshal(envelope.Result, &result); err != nil {
			t.Fatal(err)
		}
		operation, err := protocol.ValidateOperationEvent(&result.OperationEvent)
		if err != nil {
			t.Fatal(err)
		}
		payload, _, err := protocol.CanonicalMemoryAppendPayload(operation, result.OperationEvent.PubKey.Hex())
		if err != nil {
			t.Fatal(err)
		}
		if result.OperationEvent.PubKey != signerKey.Public() {
			t.Fatalf("operation signer=%s", result.OperationEvent.PubKey.Hex())
		}
		var request struct {
			Params map[string]json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
			t.Fatal(err)
		}
		var embedded gonostr.Event
		if err := json.Unmarshal(request.Params["operation_event"], &embedded); err != nil {
			t.Fatal(err)
		}
		if embedded.ID != result.OperationEvent.ID {
			t.Fatal("ContextVM request did not preserve signed operation")
		}
		return envelope, payload, &result.OperationEvent
	}
	_, automatic, _ := run("")
	_, repeated, _ := run("")
	if automatic.Key == "" || automatic.Key != repeated.Key || automatic.MemoryID != repeated.MemoryID {
		t.Fatalf("auto identity changed: %#v %#v", automatic, repeated)
	}
	_, explicit, _ := run("project/fact")
	if explicit.Key != "project/fact" {
		t.Fatalf("explicit key=%q", explicit.Key)
	}
}

func TestValidateMemoryMutationACKRequiresIdentityAndRevisionProofs(t *testing.T) {
	payload := protocol.MemoryAppendPayload{MemoryID: "mem-" + strings.Repeat("a", 64), Key: "key"}
	operationID := strings.Repeat("b", 64)
	raw, _ := json.Marshal(map[string]any{"memory_id": payload.MemoryID, "key": payload.Key, "current_operation_id": operationID,
		"snapshot_event_id": strings.Repeat("c", 64), "projection_digest": strings.Repeat("d", 64)})
	if err := validateMemoryMutationACK(payload, operationID, raw); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	body["key"] = "other"
	raw, _ = json.Marshal(body)
	if err := validateMemoryMutationACK(payload, operationID, raw); err == nil {
		t.Fatal("mismatched ACK key accepted")
	}
}

func TestMemoryPrimeRequiresExactlyOneBudget(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"memory", "prime", "--repo-addr", "repo", "--max-bytes", "1", "--max-tokens", "1"})
	err := cmd.Execute()
	if err == nil || commandErrorExitCode(err) != exitUsage {
		t.Fatalf("err=%v exit=%d", err, commandErrorExitCode(err))
	}
}

func TestMemoryQueryEnvelopeRoundTripsOmittedSealed(t *testing.T) {
	envelope := memoryQueryEnvelope{
		Schema:        "nostrig.memories.v1",
		OmittedSealed: 3,
		Memories: []indexstore.MemoryRecord{
			{
				Snapshot: protocol.MemorySnapshotV1{
					Scope: "personal", Key: "k1", Title: "Memory One", Body: "body",
				},
			},
		},
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}

	var decoded memoryQueryEnvelope
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.OmittedSealed != 3 {
		t.Fatalf("OmittedSealed = %d, want 3", decoded.OmittedSealed)
	}

	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&buf)
	if err := emitMemoryList(cmd, raw, decoded); err != nil {
		t.Fatal(err)
	}
	output := buf.String()
	if !strings.Contains(output, "(omitted 3 sealed memorie(s))") {
		t.Fatalf("text output did not mention omitted sealed: %q", output)
	}
}
