package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	cycleResultSchema     = "manifest.cycle-command-result.v1"
	cycleValidationSchema = "manifest.cycle-validation.v1"
)

// cycleSourceOptions are the pins a cycle document may omit and the CLI
// supplies. A flag fills an absent field; it never overrides one the file
// states, so a signed cycle always says what its author wrote.
type cycleSourceOptions struct {
	repository         string
	team               string
	policy             string
	policyEventID      string
	previousEventID    string
	predecessorCycle   string
	predecessorEventID string
	timeZone           string
}

func defaultCycleSourceOptions() cycleSourceOptions {
	return cycleSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addCycleSourceFlags(cmd *cobra.Command, opts *cycleSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.team, "team", "", "Team coordinate this cycle is planned by; omit for a teamless repository cycle")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&opts.previousEventID, "previous-event-id", "", "Cycle revision this one replaces")
	cmd.Flags().StringVar(&opts.predecessorCycle, "predecessor-cycle", "", "Coordinate of the cycle one sequence lower in this scope")
	cmd.Flags().StringVar(&opts.predecessorEventID, "predecessor-event-id", "", "Exact revision of the predecessor cycle")
	cmd.Flags().StringVar(&opts.timeZone, "time-zone", "", "IANA time zone the cycle's local dates are read in")
}

func newCycleCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "cycle", Short: "Publish and read signed cycles: team timeboxes with schedules, targets, and rollover policy"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newCycleValidateCmd(), newCycleCreateCmd(), newCycleUpdateCmd(), newCycleGetCmd(),
		newCycleListCmd(), newCycleScopeCmd(), newCycleCloseCmd(), newCycleRolloverCmd(),
		newCycleMembershipCmd(true), newCycleMembershipCmd(false))
	return cmd
}

// cycleValidationEnvelope is the deterministic report of a local validation.
type cycleValidationEnvelope struct {
	Schema     string `json:"schema"`
	Valid      bool   `json:"valid"`
	Repository string `json:"repository,omitempty"`
	Scope      string `json:"scope,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	ID         string `json:"id,omitempty"`
	Action     string `json:"action,omitempty"`
	// Sequence, Cooldown, and DurationDays are always rendered. A one-week cycle
	// with no cooldown is a meaningful schedule, so omitting the zeroes would
	// make the commonest cycle look unconfigured.
	Sequence     uint32 `json:"sequence"`
	StartDate    string `json:"start_date,omitempty"`
	EndDate      string `json:"end_date,omitempty"`
	TimeZone     string `json:"time_zone,omitempty"`
	CooldownDays uint8  `json:"cooldown_days"`
	DurationDays int    `json:"duration_days"`
	Phase        string `json:"phase,omitempty"`
	Closed       bool   `json:"closed"`
	Error        string `json:"error,omitempty"`
}

// newCycleValidateCmd canonicalizes a cycle document without signing it, so an
// author can prove a document is publishable before committing a signature or a
// coordinate to it.
func newCycleValidateCmd() *cobra.Command {
	opts := defaultCycleSourceOptions()
	var author string
	var action string
	cmd := &cobra.Command{
		Use: "validate <file|->", Short: "Validate and canonicalize a cycle document", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := loadCycle(cmd, args[0], opts, strings.TrimSpace(author), protocol.CycleRevisionAction(strings.TrimSpace(action)))
			envelope := cycleValidationEnvelope{Schema: cycleValidationSchema}
			if err == nil {
				scope, _ := payload.Scope()
				duration, _ := protocol.CycleDurationDays(payload)
				envelope = cycleValidationEnvelope{
					Schema: envelope.Schema, Valid: true, Repository: payload.Repository, Scope: scope,
					Coordinate: payload.CycleCoordinate, ID: payload.ID, Action: string(payload.Action),
					Sequence: payload.Sequence, StartDate: payload.StartDate, EndDate: payload.EndDate,
					TimeZone: payload.TimeZone, CooldownDays: payload.CooldownDays, DurationDays: duration,
					Phase: string(protocol.CyclePhaseAt(payload, time.Now().UTC())), Closed: payload.Closed(),
				}
			}
			if err != nil {
				envelope.Error = err.Error()
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), envelope)
				}
				return exitError(exitConflict, err)
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, writeErr := fmt.Fprintln(cmd.OutOrStdout(), cycleTextRow(payload, "", envelope.Phase, ""))
			return writeErr
		},
	}
	addCycleSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&action, "action", string(protocol.CycleActionCreate), "Revision action the document is validated as")
	cmd.Flags().StringVar(&author, "author", "", "Root author public key used to complete an absent cycle_coordinate")
	return cmd
}

func newCycleCreateCmd() *cobra.Command {
	return newCyclePublishCmd(cyclePublishSpec{
		use: "create <file|->", short: "Publish a caller-signed cycle",
		operation: "cycle-create", action: protocol.CycleActionCreate, requireExpected: false,
	})
}

func newCycleUpdateCmd() *cobra.Command {
	return newCyclePublishCmd(cyclePublishSpec{
		use: "update <file|->", short: "Publish a caller-signed successor revision of a cycle",
		operation: "cycle-update", action: protocol.CycleActionUpdate, requireExpected: true,
	})
}

// cyclePublishSpec is the per-command shape of the one publication path. The
// commands differ only in the action they write and whether they require a
// compare-and-swap token, so they share one implementation rather than copies
// that could drift on the parts that matter.
type cyclePublishSpec struct {
	use             string
	short           string
	operation       string
	action          protocol.CycleRevisionAction
	requireExpected bool
}

func newCyclePublishCmd(spec cyclePublishSpec) *cobra.Command {
	opts := defaultCycleSourceOptions()
	var expectedEventID string
	mutation := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: spec.use, Short: spec.short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if spec.requireExpected && strings.TrimSpace(expectedEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--expected-event-id is required when replacing a revision"))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			author, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			payload, err := loadCycle(cmd, args[0], opts, author, spec.action)
			if err != nil {
				return exitError(exitUsage, err)
			}
			return submitCycle(cmd, spec.operation, payload, expectedEventID, mutation, signer)
		},
	}
	addCycleSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedEventID, "expected-event-id", "", "Current indexed cycle event ID when replacing")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// submitCycle signs the entity and submits the command that publishes it.
func submitCycle(cmd *cobra.Command, operation string, payload protocol.CycleV1, expectedEventID string, mutation mutationOptions, signer nip34.Signer) error {
	entityEvent, err := nip34.BuildCycleEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, entityEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "cycle_event": entityEvent}
	if trimmed := strings.TrimSpace(expectedEventID); trimmed != "" {
		params["expected_event_id"] = trimmed
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	phase := string(protocol.CyclePhaseAt(payload, time.Now().UTC()))
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: cycleResultSchema, operation: operation, command: command,
		public:      []*gonostr.Event{entityEvent},
		textRow:     cycleTextRow(payload, entityEvent.ID.Hex(), phase, ""),
		evidenceIDs: signedEventIDs(entityEvent),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "coordinate": payload.CycleCoordinate,
		"id": payload.ID, "action": string(payload.Action), "sequence": payload.Sequence,
		"entity_event_id": entityEvent.ID.Hex(), "cycle_event_id": entityEvent.ID.Hex(),
		"cycle_event": entityEvent,
	})
}

// newCycleGetCmd reads one projected cycle from the local index.
//
// It answers offline because the index is the read side: a workspace that has
// synced can say what its schedule is without a relay, and one that has not is
// told its evidence is unresolved rather than given an empty answer.
func newCycleGetCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var eventID, at string
	var allowIncomplete bool
	cmd := &cobra.Command{
		Use: "get <cycle-coordinate>", Short: "Read one projected cycle and its evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository), "cycle": strings.TrimSpace(args[0])}
			if trimmed := strings.TrimSpace(eventID); trimmed != "" {
				params["event_id"] = trimmed
			}
			if err := addCycleEvaluationInstant(params, at); err != nil {
				return err
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			event, err := buildAgentCommand("cycle-get", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "cycle.get", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision to read instead of the current one")
	cmd.Flags().StringVar(&at, "at", "", "RFC 3339 instant the phase is derived at; defaults to now")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

// addCycleEvaluationInstant validates --at locally so a malformed instant is a
// usage error here rather than a rejected command a round trip later. It only
// changes what a reader is told about today; it never rewrites canonical state.
func addCycleEvaluationInstant(params map[string]any, at string) error {
	trimmed := strings.TrimSpace(at)
	if trimmed == "" {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, trimmed); err != nil {
		return exitError(exitUsage, fmt.Errorf("--at must be an RFC 3339 instant"))
	}
	params["at"] = trimmed
	return nil
}

func newCycleListCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var team, phase, at string
	var includeClosed, allowIncomplete bool
	var limit int
	cmd := &cobra.Command{
		Use: "list", Short: "List projected cycles and their evidence", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if limit < 0 {
				return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			for key, value := range map[string]string{"team": team, "phase": phase} {
				if trimmed := strings.TrimSpace(value); trimmed != "" {
					params[key] = trimmed
				}
			}
			if err := addCycleEvaluationInstant(params, at); err != nil {
				return err
			}
			if includeClosed {
				params["include_closed"] = "true"
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			event, err := buildAgentCommand("cycle-list", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "cycle.list", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one team's cycle scope")
	cmd.Flags().StringVar(&phase, "phase", "", "Restrict the listing to one phase: upcoming, current, past, or closed")
	cmd.Flags().StringVar(&at, "at", "", "RFC 3339 instant phases are derived at; defaults to now")
	cmd.Flags().BoolVar(&includeClosed, "include-closed", false, "Include closed cycles")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of cycles to return")
	addMutationFlags(cmd, &opts)
	return cmd
}

// cycleTextRow is the stable non-JSON row. Its column order is fixed because
// scripts read it positionally.
func cycleTextRow(payload protocol.CycleV1, eventID, phase, completeness string) string {
	return fmt.Sprintf("cycle\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s",
		payload.CycleCoordinate, eventID, payload.Sequence,
		payload.StartDate, payload.EndDate, payload.TimeZone, phase, completeness)
}

// loadCycle reads a cycle document, fills the pins the CLI owns, and returns it
// in canonical form. Decoding is strict: an unknown or duplicated field is a
// refusal here rather than a silently dropped intent.
//
// author completes an absent cycle_coordinate and an absent creator. Both are
// only defaults: a revision signed by a delegated key for a cycle rooted at
// another author must state its cycle_coordinate, because guessing it from the
// signer would silently fork the identity every task's cycle_id already names.
func loadCycle(cmd *cobra.Command, path string, opts cycleSourceOptions, author string, action protocol.CycleRevisionAction) (protocol.CycleV1, error) {
	raw, err := readCycleSource(cmd, path)
	if err != nil {
		return protocol.CycleV1{}, err
	}
	var payload protocol.CycleV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.CycleV1{}, fmt.Errorf("decode cycle: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return protocol.CycleV1{}, fmt.Errorf("cycle document must contain exactly one JSON document")
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaCycleV1
	}
	// The command names the transition. A document that names a different one is
	// refused rather than published under the wrong authority: the action selects
	// the exact method a signed grant must admit.
	documentAction := string(payload.Action)
	requested := string(action)
	if documentAction == "" {
		payload.Action = action
	} else if requested != "" && documentAction != requested {
		return protocol.CycleV1{}, fmt.Errorf("cycle action %q in the file disagrees with this command's %q", documentAction, requested)
	}

	for _, field := range []struct {
		name  string
		value *string
		flag  string
	}{
		{"repository", &payload.Repository, opts.repository},
		{"team", &payload.Team, opts.team},
		{"policy", &payload.Policy, opts.policy},
		{"policy_event_id", &payload.PolicyEventID, opts.policyEventID},
		{"previous_event_id", &payload.PreviousEventID, opts.previousEventID},
		{"predecessor_cycle", &payload.PredecessorCycle, opts.predecessorCycle},
		{"predecessor_event_id", &payload.PredecessorEventID, opts.predecessorEventID},
		{"time_zone", &payload.TimeZone, opts.timeZone},
	} {
		flag := strings.TrimSpace(field.flag)
		if *field.value == "" {
			*field.value = flag
			continue
		}
		if flag != "" && flag != *field.value {
			return protocol.CycleV1{}, fmt.Errorf("cycle %s in the file disagrees with the flag", field.name)
		}
	}

	if author != "" && payload.Creator == "" {
		payload.Creator = author
	}
	if payload.CycleCoordinate == "" {
		if author == "" {
			return protocol.CycleV1{}, fmt.Errorf("cycle_coordinate is required when no signer is available to complete it")
		}
		scope, scopeErr := protocol.CycleScope(payload.Repository, payload.Team)
		if scopeErr != nil {
			return protocol.CycleV1{}, scopeErr
		}
		coordinate, coordinateErr := protocol.CycleCoordinate(author, scope, payload.ID)
		if coordinateErr != nil {
			return protocol.CycleV1{}, coordinateErr
		}
		payload.CycleCoordinate = coordinate
	}
	return protocol.CanonicalCycleV1(payload)
}

func readCycleSource(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}
