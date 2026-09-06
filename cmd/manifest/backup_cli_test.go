package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
)

// backupCLICorpus is a small genuinely signed repository the CLI can archive.
type backupCLICorpus struct {
	owner            gonostr.SecretKey
	repository       string
	policy           *gonostr.Event
	policyCoordinate string
	events           []*gonostr.Event
}

func buildBackupCLICorpus(t *testing.T) backupCLICorpus {
	t.Helper()
	owner := gonostr.Generate()
	ownerHex := owner.Public().Hex()
	corpus := backupCLICorpus{owner: owner, repository: nip34.RepoAddress(ownerHex, "backup-cli")}

	d, err := protocol.EntityDValue(protocol.EntityPolicy, corpus.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: []string{ownerHex},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: corpus.repository, ID: "current", Data: data,
	})
	if err != nil {
		t.Fatal(err)
	}
	policy := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(5), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, corpus.repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := policy.Sign(owner); err != nil {
		t.Fatal(err)
	}
	corpus.policy = policy
	corpus.policyCoordinate = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, ownerHex, d)

	title := corpus.operation(t, 10, "task-cli", protocol.OpFieldSet, "title", "Archived")
	lifecycle := corpus.operation(t, 20, "task-cli", protocol.OpLifecycleTransition, "",
		materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	corpus.events = []*gonostr.Event{title, lifecycle}
	return corpus
}

func (c backupCLICorpus) operation(t *testing.T, createdAt int64, taskID string, op protocol.OperationName, field string, value any, parents ...string) *gonostr.Event {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: c.repository, TaskID: taskID, Policy: c.policyCoordinate,
		PolicyEventID: c.policy.ID.Hex(), Parents: append([]string(nil), parents...),
		Field: field, Value: raw,
	}
	sort.Strings(operation.Parents)
	event, err := nip34.BuildManifestOperationEvent(operation, time.Unix(createdAt, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(c.owner); err != nil {
		t.Fatal(err)
	}
	return event
}

// seedBackupCLIIndex builds the index the CLI will archive, authorizing against
// the same relay the CLI will later resolve policy from.
func seedBackupCLIIndex(t *testing.T, corpus backupCLICorpus, relayURL string) (string, backup.ProjectionFingerprint) {
	t.Helper()
	ctx := context.Background()
	indexPath := filepath.Join(t.TempDir(), "index.db")
	store, err := indexsqlite.Open(ctx, indexPath, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine, err := indexer.New(store, localindex.NewIndexedPolicyAuthorizer([]string{relayURL}, store), nil, indexer.Options{
		Materializer: materializer.Config{
			ProtocolVersion: localindex.DefaultProtocolVersion, MaterializerVersion: localindex.DefaultMaterializerVersion,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range corpus.events {
		raw, marshalErr := json.Marshal(event)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, err := engine.Ingest(ctx, indexer.SourceEnvelope{
			Relay: relayURL, Event: event, Raw: raw, Encoding: indexstore.RawEncodingExactRelayWire,
			Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("cli")),
			ScanGeneration: "scan-cli", ReceivedAt: time.Unix(1_800_000_000, 0).UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		key := indexstore.CursorKey{
			Repository: corpus.repository, Relay: relayURL,
			Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("cli")),
		}
		cursor := indexstore.RelayCursor{Key: key, BoundarySecond: 20, ScanGeneration: "scan-cli", UpperBound: 100}
		if err := tx.PutCursor(ctx, cursor); err != nil {
			return err
		}
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key: key, NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ScanGeneration: "scan-cli", UpperBound: 100, Cursor: cursor,
			ObservedAt: time.Unix(1_800_000_100, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	result, err := engine.RebuildRepository(ctx, corpus.repository, indexer.RebuildOptions{Mode: indexstore.RebuildAuto})
	if err != nil || !result.Activated {
		t.Fatalf("seed rebuild activated=%v err=%v", result.Activated, err)
	}
	fingerprint, err := backup.Fingerprint(ctx, store, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	return indexPath, fingerprint
}

func runBackupCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return output.String(), err
}

// The CLI round trip: archive a repository, reconstruct it into a fresh
// directory, and prove the reconstruction is the same workspace rather than a
// similar one.
func TestBackupAndRestoreCLIRoundTripReconstructsProjections(t *testing.T) {
	clearSyncCLIEnvironment(t)
	ctx := context.Background()
	corpus := buildBackupCLICorpus(t)
	// The relay serves the repository policy so `backup create` can capture the
	// authority its own restore will need. Nothing else is fetched from it.
	relay := fakerelay.Start(t, fakerelay.Script{Events: []gonostr.Event{*corpus.policy}})
	indexPath, before := seedBackupCLIIndex(t, corpus, relay.URL())

	root := t.TempDir()
	archivePath := filepath.Join(root, "manifest.backup")
	output, err := runBackupCLI(t, "backup", "create",
		"--repo-addr", corpus.repository, "--index-db", indexPath,
		"--relay", relay.URL(), "--out", archivePath, "--chunk-events", "1")
	if err != nil {
		t.Fatalf("backup create output=%q err=%v", output, err)
	}
	if !strings.Contains(output, backup.ArchiveSchema) || !strings.Contains(output, "completeness=complete") {
		t.Fatalf("backup report does not state a complete archive: %q", output)
	}
	if _, err := os.Stat(archivePath + ".partial"); !os.IsNotExist(err) {
		t.Fatalf("the partial archive was left behind: %v", err)
	}

	target := filepath.Join(root, "restored")
	output, err = runBackupCLI(t, "restore", "--archive", archivePath, "--to", target,
		"--repo-addr", corpus.repository)
	if err != nil {
		t.Fatalf("restore output=%q err=%v", output, err)
	}
	if !strings.Contains(output, "frontier_match=true") || !strings.Contains(output, "projection_match=true") {
		t.Fatalf("restore report does not claim a matching reconstruction: %q", output)
	}

	store, err := indexsqlite.OpenReadOnly(ctx, filepath.Join(target, "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	after, err := backup.Fingerprint(ctx, store, corpus.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.Bytes, after.Bytes) {
		t.Fatalf("the reconstructed workspace differs: %s vs %s", before.Digest, after.Digest)
	}
}

// A restore reads an archive; it must never be pointed at a directory that
// already holds one, and it must say so before opening any index.
func TestRestoreCLIRefusesANonEmptyTarget(t *testing.T) {
	clearSyncCLIEnvironment(t)
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "occupied"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := runBackupCLI(t, "restore", "--archive", filepath.Join(target, "occupied"), "--to", target)
	if !errors.Is(err, backup.ErrIndexNotEmpty) {
		t.Fatalf("output=%q err=%v, want a refusal to restore into a populated directory", output, err)
	}
}

// A corrupt archive must be refused with the chunk-chain break stated, not
// restored as far as it parses.
func TestRestoreCLIRefusesATamperedArchive(t *testing.T) {
	clearSyncCLIEnvironment(t)
	corpus := buildBackupCLICorpus(t)
	relay := fakerelay.Start(t, fakerelay.Script{Events: []gonostr.Event{*corpus.policy}})
	indexPath, _ := seedBackupCLIIndex(t, corpus, relay.URL())

	root := t.TempDir()
	archivePath := filepath.Join(root, "manifest.backup")
	if output, err := runBackupCLI(t, "backup", "create",
		"--repo-addr", corpus.repository, "--index-db", indexPath,
		"--relay", relay.URL(), "--out", archivePath, "--chunk-events", "1"); err != nil {
		t.Fatalf("backup create output=%q err=%v", output, err)
	}
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimRight(archive, "\n"), []byte("\n"))
	var frame struct {
		Payload []byte `json:"payload"`
	}
	if err := json.Unmarshal(lines[len(lines)-2], &frame); err != nil {
		t.Fatal(err)
	}
	frame.Payload[0] ^= 0x01
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(lines[len(lines)-2], &envelope); err != nil {
		t.Fatal(err)
	}
	patched, err := json.Marshal(frame.Payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope["payload"] = patched
	rewritten, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	lines[len(lines)-2] = rewritten
	tamperedPath := filepath.Join(root, "tampered.backup")
	if err := os.WriteFile(tamperedPath, append(bytes.Join(lines, []byte("\n")), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	output, err := runBackupCLI(t, "restore", "--archive", tamperedPath, "--to", filepath.Join(root, "restored"))
	if !errors.Is(err, backup.ErrArchiveIntegrity) {
		t.Fatalf("output=%q err=%v, want an integrity refusal", output, err)
	}
	if !strings.Contains(err.Error(), "chunk chain break") {
		t.Fatalf("refusal does not state the chunk-chain break: %v", err)
	}
}

// An archive taken with no relay captures no policy and must not be reported as
// a clean backup: the exit status is what an automated job reads.
func TestBackupCLIExitsIncompleteWhenNoAuthorityWasCaptured(t *testing.T) {
	clearSyncCLIEnvironment(t)
	corpus := buildBackupCLICorpus(t)
	relay := fakerelay.Start(t, fakerelay.Script{Events: []gonostr.Event{*corpus.policy}})
	indexPath, _ := seedBackupCLIIndex(t, corpus, relay.URL())
	archivePath := filepath.Join(t.TempDir(), "manifest.backup")

	output, err := runBackupCLI(t, "backup", "create",
		"--repo-addr", corpus.repository, "--index-db", indexPath, "--out", archivePath)
	if err == nil {
		t.Fatalf("output=%q, want a non-zero exit for an archive with no captured authority", output)
	}
	if code := commandErrorExitCode(err); code != exitIncomplete {
		t.Fatalf("exit=%d err=%v, want the incomplete-evidence exit code", code, err)
	}
	// The archive is still written: an operator who needs the bytes gets them,
	// and is told what they are missing.
	if _, statErr := os.Stat(archivePath); statErr != nil {
		t.Fatalf("the archive was not written: %v", statErr)
	}
	if !strings.Contains(output, "kind="+string(backup.GapAuthorityUnresolved)) {
		t.Fatalf("report does not declare the authority gap: %q", output)
	}
}
