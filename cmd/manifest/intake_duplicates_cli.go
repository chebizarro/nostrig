package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
	lexical "github.com/chebizarro/nostrig/internal/search"
)

const intakeSuggestDuplicatesSchema = "nostrig.intake-suggest-duplicates.v1"

type intakeDuplicateCandidateEnvelope struct {
	ScorePPM       int32                           `json:"score_ppm"`
	Classification lexical.DuplicateClassification `json:"classification"`
	SharedTerms    int                             `json:"shared_terms"`
	Task           taskRecordJSON                  `json:"task"`
}

type intakeSuggestDuplicatesEnvelope struct {
	Schema          string `json:"schema"`
	Repository      string `json:"repository"`
	Intake          string `json:"intake"`
	Found           bool   `json:"found"`
	RequestObserved bool   `json:"request_observed"`
	IntakeEventID   string `json:"intake_event_id,omitempty"`
	ScoringVersion  string `json:"scoring_version"`
	ThresholdPPM    int32  `json:"threshold_ppm"`
	Limit           int    `json:"limit"`
	// Advisory says in the payload what the help text says on screen: this is a
	// hint, and accepting one means signing an ordinary triage/merge. A machine
	// consumer that acted on these rows without a person would be doing
	// something no part of this system does.
	Advisory   string                             `json:"advisory"`
	Accept     string                             `json:"accept_with"`
	Candidates []intakeDuplicateCandidateEnvelope `json:"candidates"`
	Evidence   indexer.TaskReadEvidence           `json:"evidence"`
}

const (
	intakeSuggestAdvisory = "suggestion only: nothing is decided, stored, or changed by this read"
	// The accept path is the vocabulary that already exists. There is no
	// `triage/merge-duplicate` and no `intake/decide-duplicate`, because triage
	// already has the operation and already has the reason: a merge naming the
	// task, carrying protocol.IntakeReasonDuplicate. Inventing a second spelling
	// would give one decision two wire forms and two fold paths.
	intakeSuggestAccept = "manifest triage merge --reason " + string(protocol.IntakeReasonDuplicate)
)

// newIntakeSuggestDuplicatesCmd shows a triager what an incoming request looks
// like they already have.
//
// It is an INDEXED LOCAL READ, in the same family as `manifest task
// find-duplicates`, rather than a signed service command -- and that is a
// decision rather than a shortcut. A service read of this would be governed by
// the intake read rule, which lets a submitter read their own quarantined
// request; a duplicate suggestion is not the request, it is a list of this
// repository's tasks, and letting the intake rule govern task disclosure is
// exactly the leak the rule is not shaped to prevent. See
// coordination.IntakeDuplicateSuggestionsVisible for the rule a service surface
// would have to apply, and the design note for why one is not added here.
func newIntakeSuggestDuplicatesCmd() *cobra.Command {
	opts := indexedReadOptions{}
	var threshold string
	var limit int
	var includeDeleted bool
	cmd := &cobra.Command{
		Use:   "suggest-duplicates <intake-coordinate>",
		Short: "Suggest tasks one intake request may duplicate (advisory; decides nothing)",
		Args:  cobra.ExactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		coordinate := strings.TrimSpace(args[0])
		thresholdPPM, err := parseIntakeSuggestionThresholdPPM(threshold)
		if err != nil {
			return exitError(exitUsage, err)
		}
		if !cmd.Flags().Changed("repo-addr") {
			// The coordinate carries its own anchor, exactly as `intake show`
			// allows, so a caller who named one need not name it twice. It is
			// set through the flag rather than through the struct because the
			// shared indexed-read resolver treats an unchanged flag as "ask the
			// workspace", and would overwrite a field assigned behind its back.
			anchor, err := protocol.IntakeCoordinateRepository(coordinate)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := cmd.Flags().Set("repo-addr", anchor); err != nil {
				return exitError(exitUsage, err)
			}
		}
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			result, err := indexer.SuggestIntakeDuplicates(ctx, store, indexer.IntakeDuplicateSuggestionQuery{
				Repository: strings.TrimSpace(opts.repoAddr), Intake: coordinate,
				ThresholdPPM: thresholdPPM, Limit: limit, IncludeDeleted: includeDeleted,
			})
			if err != nil {
				return err
			}
			if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
				return err
			}
			candidates := make([]intakeDuplicateCandidateEnvelope, 0, len(result.Candidates))
			for _, candidate := range result.Candidates {
				record, err := indexedTaskRecord(candidate.Task)
				if err != nil {
					return err
				}
				candidates = append(candidates, intakeDuplicateCandidateEnvelope{ScorePPM: candidate.ScorePPM,
					Classification: candidate.Classification, SharedTerms: candidate.SharedTerms, Task: record})
			}
			envelope := intakeSuggestDuplicatesEnvelope{
				Schema: intakeSuggestDuplicatesSchema, Repository: result.Repository, Intake: result.Intake,
				Found: result.Found, RequestObserved: result.RequestObserved, IntakeEventID: result.IntakeEventID,
				ScoringVersion: result.ScoringVersion, ThresholdPPM: result.ThresholdPPM, Limit: result.Limit,
				Advisory: intakeSuggestAdvisory, Accept: intakeSuggestAccept,
				Candidates: candidates, Evidence: result.Evidence,
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitIntakeSuggestDuplicatesText(cmd.OutOrStdout(), result)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().StringVar(&threshold, "threshold", "", "Suggestion score threshold as an exact decimal in (0,1]; defaults to 0.75")
	cmd.Flags().IntVar(&limit, "limit", 0, fmt.Sprintf("Maximum suggestions (default %d, maximum %d)",
		intake.DefaultDuplicateSuggestionLimit, intake.MaxDuplicateSuggestionLimit))
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include soft-deleted tasks as candidates")
	return cmd
}

// parseIntakeSuggestionThresholdPPM reuses the task threshold parser, and reads
// an unset flag as "the documented default" rather than as zero.
func parseIntakeSuggestionThresholdPPM(value string) (int32, error) {
	if strings.TrimSpace(value) == "" {
		return 0, nil
	}
	return parseDuplicateThresholdPPM(value)
}

func emitIntakeSuggestDuplicatesText(w io.Writer, result indexer.IntakeDuplicateSuggestionResult) error {
	if !result.Found {
		_, err := fmt.Fprintf(w, "no intake %s is projected in this workspace\n", result.Intake)
		return err
	}
	if !result.RequestObserved {
		_, err := fmt.Fprintf(w, "intake %s has no observed request revision; no suggestion can be derived\n", result.Intake)
		return err
	}
	if _, err := fmt.Fprintf(w, "# %s\n# accept one by signing: %s\n", intakeSuggestAdvisory, intakeSuggestAccept); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(w, "score_ppm\tclassification\tshared_terms\ttask_id\tstatus\ttitle"); err != nil {
		return err
	}
	for _, candidate := range result.Candidates {
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(candidate.Task.CheckpointJSON, &checkpoint); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%d\t%s\t%d\t%s\t%s\t%s\n", candidate.ScorePPM, candidate.Classification,
			candidate.SharedTerms, candidate.Task.Key.TaskID, checkpoint.Task.Status,
			duplicateTableCell(checkpoint.Task.Title)); err != nil {
			return err
		}
	}
	return nil
}
