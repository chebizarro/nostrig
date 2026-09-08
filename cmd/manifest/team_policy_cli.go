package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// teamPolicyEnvelope is the versioned result shape shared by the org, team, and
// grant command families. It carries signed public event IDs and, in dry-run,
// the public events themselves. It never carries an inner distribution event
// and never carries key material.
type teamPolicyEnvelope struct {
	Schema               string           `json:"schema"`
	Operation            string           `json:"operation"`
	DryRun               bool             `json:"dry_run"`
	Acknowledged         bool             `json:"acknowledged"`
	Ambiguous            bool             `json:"ambiguous"`
	CorrelationID        string           `json:"correlation_id,omitempty"`
	RequestEventID       string           `json:"request_event_id,omitempty"`
	PublishedEventID     string           `json:"published_event_id,omitempty"`
	ResponseEventID      string           `json:"response_event_id,omitempty"`
	SubmittedEvidenceIDs []string         `json:"submitted_evidence_ids"`
	EvidenceIDs          []string         `json:"evidence_ids"`
	Result               json.RawMessage  `json:"result,omitempty"`
	Event                *gonostr.Event   `json:"event,omitempty"`
	Events               []*gonostr.Event `json:"events,omitempty"`
	Error                string           `json:"error,omitempty"`
	ErrorCode            int              `json:"error_code,omitempty"`
	ErrorData            json.RawMessage  `json:"error_data,omitempty"`
}

// teamPolicyIndexOptions selects the local read-only index a team command reads
// its current evidence from before it signs anything.
type teamPolicyIndexOptions struct {
	indexDB         string
	repoAddr        string
	timeout         time.Duration
	allowIncomplete bool
}

func addTeamPolicyIndexFlags(cmd *cobra.Command, opts *teamPolicyIndexOptions) {
	cmd.Flags().StringVar(&opts.indexDB, "index-db", "", "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().BoolVar(&opts.allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete local evidence")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the local indexed read")
}

func defaultTeamPolicyIndexOptions() teamPolicyIndexOptions {
	return teamPolicyIndexOptions{
		repoAddr: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), timeout: 30 * time.Second,
	}
}

func openTeamPolicyIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, teampolicy.ReadService, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, teampolicy.ReadService{}, err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, teampolicy.ReadService{}, exitError(exitIncomplete, fmt.Errorf("open team policy index: %w", err))
	}
	return store, teampolicy.ReadService{Store: store, Repository: opts.repoAddr}, nil
}

// openTeamEpochSource opens the read-only index a sealing command consults to
// learn which epoch the team's signed state currently commits to.
//
// It exists so `memory remember --sensitivity private` -- which carries no
// index flags of its own, because it is a write command -- can still answer
// that question from the workspace's configured index. The caller owns the
// returned store and must close it.
func openTeamEpochSource(cmd *cobra.Command, repoAddr string) (indexstore.Store, cliapp.TeamEpochSource, error) {
	opts := defaultTeamPolicyIndexOptions()
	if strings.TrimSpace(repoAddr) != "" {
		opts.repoAddr = strings.TrimSpace(repoAddr)
	}
	store, service, err := openTeamPolicyIndex(cmd, &opts)
	if err != nil {
		return nil, nil, err
	}
	return store, cliapp.IndexedTeamEpochs{Service: service}, nil
}

// teamPolicyEvidence, recipientDelta, and the security-operation construction
// they feed now live in internal/cliapp, so the identity daemon's adapters and
// this command build one implementation rather than two that agree by
// inspection. These names remain as aliases because every signing command in
// this package reads them, and renaming call sites is churn that would hide the
// move.
type teamPolicyEvidence = cliapp.SecurityEvidence

type recipientDelta = cliapp.RecipientDelta

func loadTeamPolicyEvidence(ctx context.Context, service teampolicy.ReadService, repository, team string, allowIncomplete bool) (teamPolicyEvidence, error) {
	return cliapp.LoadSecurityEvidence(ctx, service, repository, team, allowIncomplete)
}

// teamPolicySubmission is one prepared, fully signed command.
type teamPolicySubmission struct {
	schema    string
	operation string
	command   *gonostr.Event
	// public are the signed events a reader may see. Gift wraps are public in
	// the sense that they are publishable; their contents are not.
	public []*gonostr.Event
	// textRow is the deterministic TSV line printed in non-JSON mode.
	textRow string
	// evidenceIDs are the signed event IDs submitted with the command.
	evidenceIDs []string
}

// runTeamPolicyCommand submits a signed team-policy command and renders the
// versioned envelope. It never prints or encodes an inner distribution event.
func runTeamPolicyCommand(cmd *cobra.Command, submission teamPolicySubmission, opts mutationOptions, signer nip34.Signer, result map[string]any) error {
	envelope := teamPolicyEnvelope{
		Schema: submission.schema, Operation: submission.operation, DryRun: opts.dryRun,
		SubmittedEvidenceIDs: submission.evidenceIDs, EvidenceIDs: []string{},
	}
	if envelope.SubmittedEvidenceIDs == nil {
		envelope.SubmittedEvidenceIDs = []string{}
	}
	if opts.dryRun {
		envelope.Event = submission.command
		envelope.Events = submission.public
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		envelope.Result = encoded
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), envelope)
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), submission.textRow)
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	exchange, err := exchangeSignedAgentRequest(ctx, submission.command, opts, signer, !opts.noWait)
	envelope.RequestEventID, envelope.PublishedEventID, envelope.ResponseEventID = exchange.requestID, exchange.publishedID, exchange.responseID
	envelope.CorrelationID, envelope.Ambiguous = exchange.correlation, exchange.ambiguous
	if err != nil {
		envelope.Error = err.Error()
		if agentJSON(cmd) {
			_ = writeJSON(cmd.OutOrStdout(), envelope)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return exitError(exitTimeout, err)
		}
		return err
	}
	if !opts.noWait {
		envelope.Acknowledged = true
		envelope.Result = exchange.result
		envelope.Error, envelope.ErrorCode, envelope.ErrorData = exchange.remoteError, exchange.remoteCode, exchange.remoteData
		if envelope.Error == "" {
			if err := verifyTeamPolicyACK(envelope.Result, submission); err != nil {
				envelope.Error = err.Error()
			}
		}
	}
	if agentJSON(cmd) {
		if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintln(cmd.OutOrStdout(), submission.textRow); err != nil {
		return err
	}
	if envelope.Error != "" {
		return exitError(teamPolicyExitCode(envelope), fmt.Errorf("remote command rejected: %s", envelope.Error))
	}
	return nil
}

// verifyTeamPolicyACK proves the service acknowledged the exact events this
// command submitted, so a mismatched or replayed ACK cannot be read as success.
func verifyTeamPolicyACK(raw json.RawMessage, submission teamPolicySubmission) error {
	if len(raw) == 0 {
		return fmt.Errorf("team policy ACK is empty")
	}
	var ack map[string]any
	if err := json.Unmarshal(raw, &ack); err != nil {
		return fmt.Errorf("team policy ACK is not an object")
	}
	acknowledged := map[string]struct{}{}
	for _, key := range []string{"entity_event_id", "organization_event_id", "team_event_id", "operation_id", "grant_event_id", "grant_snapshot_event_id", "rotation_event_id"} {
		if value, ok := ack[key].(string); ok && value != "" {
			acknowledged[value] = struct{}{}
		}
	}
	if len(acknowledged) == 0 {
		return fmt.Errorf("team policy ACK names no submitted event")
	}
	for _, id := range submission.evidenceIDs {
		if _, ok := acknowledged[id]; ok {
			return nil
		}
	}
	return fmt.Errorf("team policy ACK does not match any submitted event")
}

func teamPolicyExitCode(envelope teamPolicyEnvelope) int {
	if envelope.ErrorCode == taskfabric.ConflictErrorCode {
		return exitConflict
	}
	lowered := strings.ToLower(envelope.Error)
	switch {
	case strings.Contains(lowered, "stale") || strings.Contains(lowered, "conflict") || strings.Contains(lowered, "fork") || strings.Contains(lowered, "rotation_required"):
		return exitConflict
	case strings.Contains(lowered, "incomplete"):
		return exitIncomplete
	default:
		return exitRejected
	}
}

// signedEventIDs returns the submitted evidence IDs in a stable order.
func signedEventIDs(events ...*gonostr.Event) []string {
	return cliapp.SignedEventIDs(events...)
}

func signTeamPolicyEvent(ctx context.Context, signer nip34.Signer, event *gonostr.Event) error {
	return cliapp.SignSecurityEvent(ctx, signer, event)
}

func requireTeamCoordinate(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", exitError(exitUsage, fmt.Errorf("--team is required"))
	}
	if _, err := protocol.TeamAnchorRepository(value); err != nil {
		return "", exitError(exitUsage, fmt.Errorf("invalid --team coordinate: %w", err))
	}
	return value, nil
}

func parseGrantRoles(values []string) ([]protocol.GrantRole, error) {
	if len(values) == 0 {
		return nil, exitError(exitUsage, fmt.Errorf("at least one --role is required"))
	}
	roles := make([]protocol.GrantRole, 0, len(values))
	for _, value := range values {
		role := protocol.GrantRole(strings.TrimSpace(value))
		if !role.Valid() {
			return nil, exitError(exitUsage, fmt.Errorf("unknown role %q", value))
		}
		if !role.Grantable() {
			return nil, exitError(exitUsage, fmt.Errorf("role %q is implicit repository-owner authority and cannot be granted", value))
		}
		roles = append(roles, role)
	}
	return roles, nil
}

// validateMethodScopes refuses a scope that is not a canonical registry method
// name before anything is signed, so an alias never reaches a signed grant.
func validateMethodScopes(values []string) error {
	if err := taskfabric.ValidateGrantMethodScopes(values); err != nil {
		return exitError(exitUsage, err)
	}
	return nil
}

func cleanScopeList(values []string) []string {
	out := []string{}
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return indexstore.SortedUniqueStrings(out)
}

// requireTeamPolicyReadEvidence refuses an incomplete local read unless the
// operator explicitly accepted qualified evidence.
func requireTeamPolicyReadEvidence(evidence teampolicy.ReadEvidence, allowIncomplete bool) error {
	if allowIncomplete || evidence.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return exitError(exitIncomplete, fmt.Errorf("team policy evidence is %s: %s", evidence.Completeness, evidence.Reason))
}

// writeTeamPolicyEvidenceHeader prints a qualifying comment before rows whose
// evidence is incomplete, so a text reader cannot mistake a partial answer for
// a settled one.
func writeTeamPolicyEvidenceHeader(cmd *cobra.Command, evidence teampolicy.ReadEvidence, rows func() error) error {
	if evidence.Completeness != indexstore.CompletenessComplete {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "# generation=%s completeness=%s reason=%s\n",
			evidence.GenerationID, evidence.Completeness, evidence.Reason); err != nil {
			return err
		}
	}
	return rows()
}
