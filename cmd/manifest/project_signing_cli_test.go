package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// Every command in the project family resolves its signer through one shared
// path, and that path is where NIP-46 lives. It was exercised for other
// families and never for this one, which is exactly the shape of gap that lets
// a family quietly grow its own signing behaviour: a fallback to a raw key
// under production, a connect secret echoed into an error, a command that
// reaches its work before it has a signer at all.
//
// These are golden cases rather than one test per command: the configurations
// are fixed, the expected outcome is the same for every command in the family,
// and a command that is added later and behaves differently fails here.

// signerCase is one signer configuration and what every project-family command
// must do with it.
type signerCase struct {
	name string
	// env is applied before the command runs. An empty value clears the
	// variable, which is how "no key is configured" is expressed.
	env map[string]string
	// wantMessage is a fragment the refusal must name, so the operator is told
	// which configuration to fix.
	wantMessage string
	// wantOutcome is the classified outcome code, when the refusal carries one.
	wantOutcome string
	// wantExit is the exit code, when the refusal is classified.
	wantExit int
	// cancelled runs the command under a cancelled context, which is how the
	// bunker path is reached without a bunker to reach. A command that reads
	// its subject before it signs consumes the cancellation in the read, so
	// this case only applies where resolving the signer is the first thing the
	// command does.
	cancelled bool
	// secrets must appear nowhere in the command's output or its error.
	secrets []string
}

const testBunkerPubkey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func projectSignerCases(privateKey string) []signerCase {
	bunker := "bunker://" + testBunkerPubkey + "?relay=ws://127.0.0.1:1"
	return []signerCase{
		{
			name: "production refuses a raw private key",
			env: map[string]string{
				"MANIFEST_ENV": "production", "NOSTR_PRIVATE_KEY": privateKey,
				"MANIFEST_SIGNER_BUNKER_URL": "",
			},
			wantMessage: "forbidden",
			secrets:     []string{privateKey},
		},
		{
			name: "production requires a bunker",
			env: map[string]string{
				"MANIFEST_ENV": "production", "NOSTR_PRIVATE_KEY": "",
				"MANIFEST_SIGNER_BUNKER_URL": "",
			},
			wantMessage: "--signer-bunker-url",
			wantOutcome: "signer_required", wantExit: exitUsage,
			secrets: []string{privateKey},
		},
		{
			name: "a bunker and a raw key are not both",
			env: map[string]string{
				"MANIFEST_ENV": "development", "NOSTR_PRIVATE_KEY": privateKey,
				"MANIFEST_SIGNER_BUNKER_URL": bunker,
			},
			wantMessage: "not both",
			secrets:     []string{privateKey},
		},
		{
			name: "an inline connect secret is refused without echoing it",
			env: map[string]string{
				"MANIFEST_ENV": "development", "NOSTR_PRIVATE_KEY": "",
				"MANIFEST_SIGNER_BUNKER_URL": bunker + "&secret=hunter2",
			},
			wantOutcome: "bunker_secret_inline",
			secrets:     []string{"hunter2", privateKey},
		},
		{
			// Nothing here reaches a bunker; what it proves is that the family
			// takes the NIP-46 path at all rather than falling back to a key or
			// signing with nothing.
			name: "a configured bunker is actually connected to",
			env: map[string]string{
				"MANIFEST_ENV": "development", "NOSTR_PRIVATE_KEY": "",
				"MANIFEST_SIGNER_BUNKER_URL": bunker,
			},
			wantMessage: "nip46", cancelled: true,
			secrets: []string{privateKey},
		},
	}
}

// runSignerCase executes one command under one signer configuration and returns
// everything an operator would see.
func runSignerCase(t *testing.T, testCase signerCase, args ...string) (string, error) {
	t.Helper()
	for name, value := range testCase.env {
		t.Setenv(name, value)
	}
	ctx := context.Background()
	if testCase.cancelled {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		ctx = cancelled
	}
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.ExecuteContext(ctx)
	return output.String(), err
}

func assertSignerCase(t *testing.T, testCase signerCase, command string, output string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: %s produced no error; output=%s", testCase.name, command, output)
	}
	message := strings.ToLower(err.Error())
	if testCase.wantMessage != "" && !strings.Contains(message, strings.ToLower(testCase.wantMessage)) {
		t.Fatalf("%s: %s error %q does not name %q", testCase.name, command, err, testCase.wantMessage)
	}
	if testCase.wantOutcome != "" {
		_, code, _, _, _ := cliapp.ErrorMetadata(err)
		if code != testCase.wantOutcome {
			t.Fatalf("%s: %s outcome = %q, want %q", testCase.name, command, code, testCase.wantOutcome)
		}
	}
	if testCase.wantExit != 0 && commandErrorExitCode(err) != testCase.wantExit {
		t.Fatalf("%s: %s exit = %d, want %d", testCase.name, command, commandErrorExitCode(err), testCase.wantExit)
	}
	// A refusal that printed the material it was refusing to use would be a
	// worse outcome than signing with it: the key would be in a log forever.
	seen := strings.ToLower(output + "\n" + err.Error())
	for _, secret := range testCase.secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(seen, strings.ToLower(secret)) {
			t.Fatalf("%s: %s disclosed %q in what an operator sees:\n%s", testCase.name, command, secret, seen)
		}
	}
}

// The publishing commands refuse before they read anything, so a signer
// misconfiguration is reported as a signer misconfiguration rather than as a
// missing file or an unreadable index.
func TestProjectPublishCommandsShareTheNIP46SignerContract(t *testing.T) {
	var key gonostr.SecretKey
	key[31] = 53
	document := filepath.Join(t.TempDir(), "project.json")
	if err := os.WriteFile(document, []byte(projectCLIDocument("")), 0o600); err != nil {
		t.Fatal(err)
	}
	expected := strings.Repeat("a", 64)
	commands := map[string][]string{
		"project create":    {"project", "create", document, "--json", "--dry-run"},
		"project update":    {"project", "update", document, "--expected-event-id", expected, "--json", "--dry-run"},
		"project archive":   {"project", "archive", document, "--expected-event-id", expected, "--json", "--dry-run"},
		"initiative create": {"initiative", "create", document, "--json", "--dry-run"},
	}
	for _, testCase := range projectSignerCases(key.Hex()) {
		for name, args := range commands {
			t.Run(testCase.name+"/"+name, func(t *testing.T) {
				t.Setenv("MANIFEST_REPO_ADDR", "30617:"+key.Public().Hex()+":manifest")
				t.Setenv("MANIFEST_RECIPIENT", key.Public().Hex())
				output, err := runSignerCase(t, testCase, args...)
				assertSignerCase(t, testCase, name, output, err)
			})
		}
	}
}

// The health command reads the project it is reporting on before it signs, so
// its signer contract has to hold with a real index underneath rather than only
// on the path where nothing was read yet.
func TestProjectHealthAddSharesTheNIP46SignerContract(t *testing.T) {
	for _, testCase := range projectSignerCases(strings.Repeat("5", 64)) {
		if testCase.cancelled {
			// This command resolves the project it is reporting on before it
			// resolves a signer, so a cancelled context is spent on the read.
			// The bunker path is asserted on the publishing commands, where
			// the signer is the first thing resolved; what matters here is
			// that every other configuration is refused identically.
			continue
		}
		t.Run(testCase.name, func(t *testing.T) {
			f := newTeamPolicyCLIFixture(t)
			coordinate, _, _ := seedProjectProjection(t, f, indexstore.CompletenessComplete)
			testCase.secrets = append(append([]string(nil), testCase.secrets...), f.ownerKey.Hex())
			output, err := runSignerCase(t, testCase, "project", "health", "add", coordinate, "at-risk",
				"--narrative", "integration slipped", "--json", "--dry-run")
			assertSignerCase(t, testCase, "project health add", output, err)
		})
	}
}

// A dry run still signs -- it prints the events it would publish -- so it is not
// a way around the production signing rule. A family whose dry run quietly
// accepted a raw key under production would be a documented safe path that
// wasn't.
func TestProjectDryRunDoesNotBypassProductionSigning(t *testing.T) {
	var key gonostr.SecretKey
	key[31] = 54
	document := filepath.Join(t.TempDir(), "project.json")
	if err := os.WriteFile(document, []byte(projectCLIDocument("")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANIFEST_ENV", "production")
	t.Setenv("NOSTR_PRIVATE_KEY", key.Hex())
	t.Setenv("MANIFEST_SIGNER_BUNKER_URL", "")
	t.Setenv("MANIFEST_REPO_ADDR", "30617:"+key.Public().Hex()+":manifest")
	t.Setenv("MANIFEST_RECIPIENT", key.Public().Hex())

	output, err := runWorkflowCLI("project", "create", document, "--json", "--dry-run")
	if err == nil {
		t.Fatalf("a production dry run signed with a raw key: %s", output)
	}
	if !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(strings.ToLower(output+err.Error()), strings.ToLower(key.Hex())) {
		t.Fatal("the refusal disclosed the key it refused")
	}
}
