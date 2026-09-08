package bdcompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestExitCodeMappingIsFrozen(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"success", nil, ExitSuccess},
		{"usage", cliapp.Usage("bad_flag", errors.New("bad")), ExitUsage},
		{"conflict", cliapp.Conflict("stale", errors.New("stale revision")), ExitConflict},
		{"not found", cliapp.NotFound("missing", errors.New("missing")), ExitNotFound},
		{"timeout", cliapp.Timeout("slow", errors.New("slow")), ExitTimeout},
		{"rejected", cliapp.Rejected("policy", errors.New("policy")), ExitRejected},
		{"incomplete", cliapp.Incomplete("partial", "retry", errors.New("partial")), ExitIncomplete},
		{"hygiene", cliapp.Hygiene("findings", errors.New("findings")), ExitHygiene},
		{"integrity", cliapp.Integrity("corrupt", errors.New("corrupt")), ExitInternal},
		{"not implemented", cliapp.NotImplemented("absent", "use manifest", errors.New("absent")), ExitNotImplemented},
		{"canceled", context.Canceled, ExitCanceled},
		{"index incomplete", fmt.Errorf("read: %w", indexstore.ErrHistoryIncomplete), ExitIncomplete},
		{"internal", errors.New("something broke"), ExitInternal},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ExitCode(testCase.err); got != testCase.want {
				t.Fatalf("ExitCode = %d, want %d", got, testCase.want)
			}
		})
	}
}

func TestRenderErrorJSONWritesOneEnvelopeAndNoStdout(t *testing.T) {
	spec, ok := Catalog().Lookup("mol", "bond")
	if !ok {
		t.Fatal("mol bond must be cataloged")
	}
	var stdout, stderr bytes.Buffer
	err := NotImplementedError(spec)

	if renderErr := RenderError(&stderr, true, "mol bond", err); renderErr != nil {
		t.Fatalf("RenderError: %v", renderErr)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout must stay empty on failure, got %q", stdout.String())
	}

	var envelope ErrorEnvelope
	if decodeErr := json.Unmarshal(stderr.Bytes(), &envelope); decodeErr != nil {
		t.Fatalf("decode error envelope: %v (payload %q)", decodeErr, stderr.String())
	}
	if envelope.Schema != ErrorSchema {
		t.Errorf("schema = %q, want %q", envelope.Schema, ErrorSchema)
	}
	if envelope.Command != "mol bond" {
		t.Errorf("command = %q, want %q", envelope.Command, "mol bond")
	}
	if envelope.Error.Code != "not_implemented" {
		t.Errorf("code = %q, want not_implemented", envelope.Error.Code)
	}
	if envelope.Error.Remediation != spec.StubRemediation {
		t.Errorf("remediation = %q, want %q", envelope.Error.Remediation, spec.StubRemediation)
	}
	if ExitCode(err) != ExitNotImplemented {
		t.Errorf("stub must exit %d", ExitNotImplemented)
	}
	if strings.Count(strings.TrimSpace(stderr.String()), "\n") != 0 {
		t.Errorf("expected exactly one JSON object on stderr, got %q", stderr.String())
	}
}

func TestRenderErrorTextGoesToStderrWithRemediation(t *testing.T) {
	var stderr bytes.Buffer
	err := cliapp.Conflict("stale_revision", errors.New("task revision is stale"))
	if renderErr := RenderError(&stderr, false, "update", err); renderErr != nil {
		t.Fatalf("RenderError: %v", renderErr)
	}
	output := stderr.String()
	if !strings.HasPrefix(output, "bd: task revision is stale\n") {
		t.Errorf("unexpected diagnostic %q", output)
	}
	if !strings.Contains(output, "bd: remediation: ") {
		t.Errorf("expected a remediation line, got %q", output)
	}
}

func TestRenderResultEmitsOneObject(t *testing.T) {
	var stdout bytes.Buffer
	envelope := ResultEnvelope{Command: "list", Data: map[string]any{"tasks": []string{}}}
	if err := RenderResult(context.Background(), &stdout, envelope); err != nil {
		t.Fatalf("RenderResult: %v", err)
	}
	var decoded ResultEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if decoded.Schema != ResultSchema {
		t.Errorf("schema = %q, want %q", decoded.Schema, ResultSchema)
	}
}

func TestRenderResultCommitsNothingWhenRenderingFails(t *testing.T) {
	var stdout bytes.Buffer
	// A channel cannot be marshalled, so rendering fails before any commit.
	envelope := ResultEnvelope{Command: "list", Data: make(chan int)}
	err := RenderResult(context.Background(), &stdout, envelope)
	if err == nil {
		t.Fatal("expected a rendering failure")
	}
	if stdout.Len() != 0 {
		t.Fatalf("no partial output may reach stdout, got %q", stdout.String())
	}
	if ExitCode(err) != ExitInternal {
		t.Errorf("render failure must exit %d, got %d", ExitInternal, ExitCode(err))
	}
}

func TestWithCommandKeepsInnermostAnnotation(t *testing.T) {
	inner := WithCommand("dep add", cliapp.Conflict("cycle", errors.New("cycle")))
	outer := WithCommand("dep", inner)
	if got := CommandOf(outer, "bd"); got != "dep add" {
		t.Fatalf("CommandOf = %q, want dep add", got)
	}
}

// A requested display alias another task already holds must reach the caller as
// a conflict, which is the outcome `bd create`'s catalog row now declares.
//
// The chain this pins is: the coordinator refuses with the indexstore sentinel,
// the refusal travels as a message, and bd classifies a remote refusal by what
// it says. Rewording the sentinel out of "conflict" would silently demote the
// outcome to a generic rejection, so the message is built from the sentinel
// itself rather than copied.
func TestARequestedDisplayAliasConflictExitsAsAConflict(t *testing.T) {
	message := fmt.Sprintf("%v: alias bd-a1b2c3d4 is already in use", indexstore.ErrDisplayAliasConflict)
	err := cliapp.RemoteRejection(message, 0, nil)
	if got := ExitCode(err); got != ExitConflict {
		t.Fatalf("ExitCode = %d, want %d for %q", got, ExitConflict, message)
	}
	spec, ok := Catalog().Lookup("create")
	if !ok {
		t.Fatal("no catalog row for create")
	}
	found := false
	for _, code := range spec.ExitCodes {
		found = found || code == ExitConflict
	}
	if !found {
		t.Errorf("create declares %v, which denies an outcome --id can produce", spec.ExitCodes)
	}
}
