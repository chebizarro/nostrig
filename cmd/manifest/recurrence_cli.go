package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
)

const recurrenceRunSchema = "manifest.recurrence-run.v1"

// Recurrence has no method of its own, and that is a decision rather than an
// omission.
//
// Every occurrence this command produces is an ordinary `task/create`: it is
// authorized by the caller's ordinary create authority, enforced by the
// ordinary workflow rules, and published through the ordinary path. A
// `recurrence/run` method would therefore be a registered name with no distinct
// handler and no distinct capability behind it — the exact defect the registry
// discipline exists to prevent (nostrig-xuf) — and a `recurrence-worker` role
// would be a grant scope that gates nothing, because running recurrence confers
// no ability the caller did not already have.
//
// What makes that safe is that the caller supplies almost nothing. Only the
// occurrence instant and its series index travel; the coordinator resolves the
// exact template revision, recomputes the occurrence key, derives the task
// identity from it, and proves the instant is a member of that template's own
// series. A caller can therefore replay an occurrence but cannot invent one,
// and a replayed occurrence converges on the task that already exists.
type recurrenceRunEnvelope struct {
	Schema     string                     `json:"schema"`
	Repository string                     `json:"repository"`
	At         int64                      `json:"at"`
	DryRun     bool                       `json:"dry_run,omitempty"`
	Planned    int                        `json:"planned"`
	Created    int                        `json:"created"`
	Failed     int                        `json:"failed"`
	Truncated  bool                       `json:"truncated,omitempty"`
	Templates  []recurrenceTemplateSkip   `json:"skipped_templates,omitempty"`
	Occurrence []recurrenceOccurrenceItem `json:"occurrences"`
}

type recurrenceTemplateSkip struct {
	Coordinate string `json:"coordinate"`
	EventID    string `json:"event_id"`
	Reason     string `json:"reason"`
}

type recurrenceOccurrenceItem struct {
	TemplateCoordinate string `json:"template_coordinate"`
	TemplateEventID    string `json:"template_event_id"`
	OccurrenceUTC      int64  `json:"occurrence_utc"`
	OccurrenceLocal    string `json:"occurrence_local"`
	Index              int32  `json:"index"`
	OccurrenceKey      string `json:"occurrence_key"`
	TaskID             string `json:"task_id"`
	Title              string `json:"title"`
	Status             string `json:"status"`
	Error              string `json:"error,omitempty"`
	RequestEventID     string `json:"request_event_id,omitempty"`
}

func newRecurrenceCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "recurrence", Short: "Instantiate due occurrences of recurring templates"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newRecurrenceRunCmd())
	return cmd
}

func newRecurrenceRunCmd() *cobra.Command {
	index := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var at, templateFilter string
	var limit int
	cmd := &cobra.Command{
		Use: "run", Short: "Create a task for every occurrence due at an explicit instant", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--max must not be negative"))
			}
			// The evaluation instant is explicit rather than read from a clock.
			// That is what makes a rerun, a replay, a second operator, and a
			// relay-direct client compute the same plan.
			instant, err := time.Parse(time.RFC3339, strings.TrimSpace(at))
			if err != nil {
				return exitError(exitUsage, fmt.Errorf("--at must be an RFC3339 instant: %w", err))
			}
			store, resolver, err := openTemplateIndex(cmd, &index)
			if err != nil {
				return err
			}
			defer store.Close()

			plan, err := planRecurrence(cmd.Context(), store, resolver, index.repoAddr,
				strings.TrimSpace(templateFilter), instant.UTC().Unix(), limit)
			if err != nil {
				return exitError(exitConflict, err)
			}
			envelope := recurrenceRunEnvelope{
				Schema: recurrenceRunSchema, Repository: index.repoAddr, At: instant.UTC().Unix(),
				DryRun: mutation.dryRun, Planned: len(plan.Occurrences), Truncated: plan.Evidence.Truncated,
				Occurrence: make([]recurrenceOccurrenceItem, 0, len(plan.Occurrences)),
			}
			for _, skipped := range plan.Skipped {
				envelope.Templates = append(envelope.Templates, recurrenceTemplateSkip{
					Coordinate: skipped.Coordinate, EventID: skipped.EventID, Reason: skipped.Reason,
				})
			}

			runtime := cliapp.NewRuntime(cliapp.Dependencies{})
			for _, occurrence := range plan.Occurrences {
				item := recurrenceOccurrenceItem{
					TemplateCoordinate: occurrence.TemplateCoordinate, TemplateEventID: occurrence.TemplateEventID,
					OccurrenceUTC: occurrence.OccurrenceUTC, OccurrenceLocal: occurrence.OccurrenceLocal,
					Index: occurrence.Index, OccurrenceKey: occurrence.OccurrenceKey,
					TaskID: occurrence.TaskID, Title: occurrence.Title, Status: "planned",
				}
				if mutation.dryRun {
					envelope.Occurrence = append(envelope.Occurrence, item)
					continue
				}
				// Only the instant and the index travel. Everything that decides
				// identity is recomputed by the coordinator from the exact
				// revision, so this command cannot forge an occurrence.
				params := map[string]any{
					"repo_addr": index.repoAddr, "task_id": occurrence.TaskID,
					"template_ref": occurrence.TemplateCoordinate, "template_event_id": occurrence.TemplateEventID,
					"occurrence_utc":   strconv.FormatInt(occurrence.OccurrenceUTC, 10),
					"occurrence_index": strconv.FormatInt(int64(occurrence.Index), 10),
				}
				command, buildErr := buildAgentCommand("task-create", mutation, params)
				if buildErr != nil {
					return buildErr
				}
				result, runErr := runtime.ExecuteSignedMutation(cmd.Context(), cliapp.MutationRequest{
					CLIOperation: "task-create", Recipient: mutation.recipient, Relays: mutation.relays,
					Timeout: mutation.timeout, NoWait: mutation.noWait,
				}, command)
				item.RequestEventID = result.RequestEventID
				switch {
				case runErr != nil || result.Error != "":
					item.Status, item.Error = "failed", recurrenceFailureText(result.Error, runErr)
					envelope.Failed++
				default:
					item.Status = "created"
					envelope.Created++
				}
				envelope.Occurrence = append(envelope.Occurrence, item)
			}

			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else {
				for _, item := range envelope.Occurrence {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "occurrence\t%s\t%d\t%s\t%s\t%s\n",
						item.TemplateCoordinate, item.OccurrenceUTC, item.TaskID, item.Status, item.Error); err != nil {
						return err
					}
				}
			}
			if envelope.Failed > 0 {
				return exitError(exitConflict, fmt.Errorf("%d of %d occurrences could not be created", envelope.Failed, envelope.Planned))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&at, "at", "", "Explicit RFC3339 evaluation instant (required)")
	cmd.Flags().StringVar(&templateFilter, "template", "", "Restrict the run to one template coordinate")
	cmd.Flags().IntVar(&limit, "max", 0, "Maximum occurrences to plan; defaults to the frozen per-plan cap")
	addTeamPolicyIndexFlags(cmd, &index)
	addMutationFlags(cmd, &mutation)
	return cmd
}

// planRecurrence computes the occurrences due at one instant, twice.
//
// The first pass asks what the schedules produce; the second re-asks with the
// occurrences that already exist supplied as authoritative prior instances. Two
// passes rather than one because suppression has to happen inside the
// evaluator: a `latest-only` schedule collapses a missed window to its most
// recent *unsuppressed* occurrence, and filtering the plan afterwards would
// collapse it to the most recent occurrence and then discard it.
//
// Existence is read from authoritative task state, never from a cursor. There
// is no cursor to lose, and a rebuilt index re-materializes the same task IDs
// from the same signed events, so the second run of a rebuilt workspace
// suppresses exactly what the first one created.
func planRecurrence(ctx context.Context, store indexstore.Store, resolver *taskfabric.TemplateQueryResolver,
	repository, templateFilter string, at int64, limit int) (tasktemplate.RecurrencePlan, error) {
	listing, err := resolver.List(ctx, indexstore.TemplateQuery{Repository: repository, Recurring: true})
	if err != nil {
		return tasktemplate.RecurrencePlan{}, err
	}
	candidates := make([]tasktemplate.RecurrenceTemplate, 0, len(listing.Templates))
	for _, view := range listing.Templates {
		if templateFilter != "" && view.Coordinate != templateFilter {
			continue
		}
		if view.Completeness != indexstore.CompletenessComplete {
			// A qualified template could still be superseded by a pending
			// predecessor, so instantiating from it would create work under
			// rules that may not survive. It is skipped rather than guessed at.
			continue
		}
		candidates = append(candidates, tasktemplate.RecurrenceTemplate{
			Coordinate: view.Coordinate, EventID: view.EventID,
			CreatedAt: view.CreatedAt, Template: view.Template,
		})
	}
	request := tasktemplate.RecurrenceRequest{
		Repository: repository, Templates: candidates, At: at, Limit: limit,
	}
	first, err := tasktemplate.EvaluateRecurrence(request)
	if err != nil {
		return tasktemplate.RecurrencePlan{}, err
	}
	prior, err := existingRecurrenceInstances(ctx, store, repository, first.Occurrences)
	if err != nil {
		return tasktemplate.RecurrencePlan{}, err
	}
	if len(prior) == 0 {
		return first, nil
	}
	request.Prior = prior
	return tasktemplate.EvaluateRecurrence(request)
}

// existingRecurrenceInstances reports which planned occurrences already have a
// task, by looking up the deterministic identity each one derives.
func existingRecurrenceInstances(ctx context.Context, store indexstore.Store, repository string,
	occurrences []tasktemplate.Occurrence) ([]tasktemplate.PriorInstance, error) {
	if len(occurrences) == 0 {
		return nil, nil
	}
	prior := make([]tasktemplate.PriorInstance, 0, len(occurrences))
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		for _, occurrence := range occurrences {
			_, found, lookupErr := tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: occurrence.TaskID}, generation)
			if lookupErr != nil {
				return lookupErr
			}
			if !found {
				continue
			}
			prior = append(prior, tasktemplate.PriorInstance{
				TemplateCoordinate: occurrence.TemplateCoordinate, OccurrenceUTC: occurrence.OccurrenceUTC,
				OccurrenceKey: occurrence.OccurrenceKey, TaskID: occurrence.TaskID,
			})
		}
		return nil
	})
	return prior, err
}

// recurrenceFailureText prefers the coordinator's own refusal over the
// transport error, so an occurrence that was refused says why rather than
// reporting that a request failed.
func recurrenceFailureText(remote string, err error) string {
	if strings.TrimSpace(remote) != "" {
		return remote
	}
	if err != nil {
		return err.Error()
	}
	return "the occurrence was not acknowledged"
}
