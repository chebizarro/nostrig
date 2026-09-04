package main

import (
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const intakeWithdrawSchema = "manifest.intake-withdraw-result.v1"

// intakeWithdrawEnvelope is the direct-publication result. It deliberately
// carries no credential or grant: exact authorship of the intake coordinate is
// the complete withdrawal authority.
type intakeWithdrawEnvelope struct {
	Schema        string                     `json:"schema"`
	DryRun        bool                       `json:"dry_run"`
	Repository    string                     `json:"repository,omitempty"`
	Coordinate    string                     `json:"coordinate,omitempty"`
	Submitter     string                     `json:"submitter,omitempty"`
	IntakeEventID string                     `json:"intake_event_id,omitempty"`
	EventID       string                     `json:"event_id,omitempty"`
	Event         *gonostr.Event             `json:"event,omitempty"`
	Relays        []nip34.RelayPublishResult `json:"relays,omitempty"`
	Accepted      int                        `json:"accepted_relays"`
	Error         string                     `json:"error,omitempty"`
}

// newIntakeWithdrawCmd publishes the narrow second non-writer operation. It
// reads complete indexed evidence to pin the exact request revision and extend
// the observed frontier, but authorization itself is only signer == submitter.
func newIntakeWithdrawCmd() *cobra.Command {
	index := defaultTeamPolicyIndexOptions()
	var signing signingOptions
	var relays []string
	cmd := &cobra.Command{
		Use: "withdraw <intake-coordinate>", Short: "Withdraw your own intake request directly at the observed frontier",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			coordinate := strings.TrimSpace(args[0])
			ctx := cmd.Context()
			signer, _, err := signerFromOptions(ctx, signing, true)
			if err != nil {
				return err
			}
			signerPubKey, err := publicKeyFromSigner(ctx, signer)
			if err != nil {
				return err
			}
			submitter, repository, _, err := protocol.ParseIntakeRequestCoordinate(coordinate)
			if err != nil {
				return exitError(exitUsage, err)
			}
			// Refuse foreign coordinates before opening the index. This keeps the
			// exceptional authority boundary obvious and prevents a caller from
			// probing local intake evidence they cannot act on.
			if signerPubKey != submitter {
				return exitError(exitUsage, fmt.Errorf("triage/withdraw signer must be the intake submitter"))
			}

			subject, err := resolveTriageSubject(cmd, &index, coordinate)
			if err != nil {
				return err
			}
			if subject.State == protocol.IntakeStateWithdrawn {
				return exitError(exitConflict, fmt.Errorf("intake %s is already withdrawn", coordinate))
			}
			decision := protocol.IntakeDecisionV1{
				Schema: protocol.SchemaIntakeDecisionV2,
				Reason: protocol.IntakeReasonRequesterWithdrawal,
			}
			event, err := signTriageDecision(cmd, protocol.OpTriageWithdraw, subject, decision, "", "", signer, time.Now().UTC())
			if err != nil {
				return err
			}
			if _, err := protocol.ValidateOperationEvent(event); err != nil {
				return exitError(exitConflict, fmt.Errorf("signed intake withdrawal is invalid: %w", err))
			}
			envelope := intakeWithdrawEnvelope{
				Schema: intakeWithdrawSchema, DryRun: signing.dryRun,
				Repository: repository, Coordinate: coordinate, Submitter: submitter,
				IntakeEventID: subject.CurrentEventID, EventID: event.ID.Hex(),
			}
			if signing.dryRun {
				envelope.Event = event
				if agentJSON(cmd) {
					return writeJSON(cmd.OutOrStdout(), envelope)
				}
				return writeEvents(cmd, []*gonostr.Event{event})
			}

			results, publishErr := nip34.NewPublisher().PublishSigned(ctx, relaysWithEnv(relays), event)
			outcome := intakeWithdrawalPublicationOutcome(&envelope, results, publishErr)
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if outcome == nil {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), strings.Join([]string{coordinate, string(protocol.OpTriageWithdraw), string(protocol.IntakeStateWithdrawn), event.ID.Hex()}, "\t")); err != nil {
					return err
				}
			}
			return outcome
		},
	}
	// Withdrawal never accepts incomplete evidence: doing so could sign past a
	// retained unresolved branch. Keep that escape hatch absent from the CLI.
	cmd.Flags().StringVar(&index.indexDB, "index-db", "", "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&index.repoAddr, "repo-addr", index.repoAddr, "Repository coordinate; defaults to the intake's own anchor")
	cmd.Flags().DurationVar(&index.timeout, "timeout", index.timeout, "Bound for the local indexed read")
	cmd.Flags().StringArrayVar(&relays, "relay", nil, "Relay URL to publish to; repeatable, defaults to the configured relay set")
	addSigningFlags(cmd, &signing)
	return cmd
}

// intakeWithdrawalPublicationOutcome counts acceptance before interpreting an
// aggregate error. A publisher may learn that one relay accepted the immutable
// event before another connection fails; that is a successful publication and
// must not encourage the caller to mint a concurrent replacement event.
func intakeWithdrawalPublicationOutcome(envelope *intakeWithdrawEnvelope, results []nip34.RelayPublishResult, publishErr error) error {
	envelope.Relays = results
	for _, result := range results {
		if result.OK {
			envelope.Accepted++
		}
	}
	if publishErr != nil {
		envelope.Error = publishErr.Error()
		if envelope.Accepted == 0 {
			return publishErr
		}
		return nil
	}
	if envelope.Accepted == 0 {
		envelope.Error = "no relay accepted the intake withdrawal"
		return exitError(exitConflict, fmt.Errorf("no relay accepted the intake withdrawal"))
	}
	return nil
}
