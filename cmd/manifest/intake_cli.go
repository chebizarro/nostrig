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
	intakeSubmitSchema     = "manifest.intake-submit-result.v1"
	intakeValidationSchema = "manifest.intake-validation.v1"
)

// newIntakeCmd is the requester surface, and it is deliberately not the
// role-gated triage surface.
//
// Submission goes straight to relays rather than through the coordination
// service's signed-command registry, because an outside contributor is exactly
// the caller who has no grant: routing a request through a registry that
// requires one would make `anyone` and `proof-of-work` modes unusable and would
// leave the only way into a repository's queue running through somebody who
// already has write access. Withdrawal is the one other requester act: it is
// valid only when signed by the author encoded in the request coordinate and
// therefore follows the same direct-publication boundary. All decisions about
// somebody else's request remain role-gated under `manifest triage`.
func newIntakeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "intake", Short: "Submit, withdraw, and inspect signed intake requests"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(newIntakeValidateCmd(), newIntakeSubmitCmd(), newIntakeWithdrawCmd(), newIntakeListCmd(), newIntakeShowCmd(), newIntakeSuggestDuplicatesCmd())
	return cmd
}

// newIntakeListCmd lists projected intakes through the service.
//
// It is a service read rather than a local index read, and that is the point:
// what a caller may see of a repository's quarantine is decided against their
// authenticated key, and only the service has one. A local index read would
// return whatever the machine happens to hold, under a name that promises
// otherwise.
func newIntakeListCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var state, disposition, submitter, linkedTask string
	var limit int
	var allowIncomplete bool
	cmd := &cobra.Command{
		Use: "list", Short: "List projected intake requests visible to you",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(repository) == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository)}
			for key, value := range map[string]string{
				"state": state, "disposition": disposition,
				"submitter": submitter, "linked_task": linkedTask,
			} {
				if trimmed := strings.TrimSpace(value); trimmed != "" {
					params[key] = trimmed
				}
			}
			if limit > 0 {
				params["limit"] = strconv.Itoa(limit)
			}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			event, err := buildAgentCommand("intake-list", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "intake.list", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&state, "state", "", "Restrict to one triage state")
	cmd.Flags().StringVar(&disposition, "disposition", "", "admitted, quarantined, or all; quarantined and all require triager authority")
	cmd.Flags().StringVar(&submitter, "submitter", "", "Restrict to one submitter public key")
	cmd.Flags().StringVar(&linkedTask, "linked-task", "", "Restrict to the intake a task came from")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum rows to return")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

// newIntakeShowCmd reads one projected intake and the frontier a decision about
// it has to extend.
func newIntakeShowCmd() *cobra.Command {
	opts := defaultMutationOptions()
	repository := strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	var allowIncomplete bool
	cmd := &cobra.Command{
		Use: "show <intake-coordinate>", Short: "Read one projected intake request and its triage evidence", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			coordinate := strings.TrimSpace(args[0])
			if strings.TrimSpace(repository) == "" {
				// The coordinate carries its own anchor, so a caller who named
				// one does not have to name the repository twice.
				anchor, err := protocol.IntakeCoordinateRepository(coordinate)
				if err != nil {
					return exitError(exitUsage, err)
				}
				repository = anchor
			}
			params := map[string]any{"repo_addr": strings.TrimSpace(repository), "intake": coordinate}
			if allowIncomplete {
				params["allow_incomplete"] = "true"
			}
			event, err := buildAgentCommand("intake-show", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "intake.show", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&repository, "repo-addr", repository, "Repository coordinate; defaults to the intake's own anchor")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Accept qualified incomplete evidence")
	addMutationFlags(cmd, &opts)
	return cmd
}

// intakeSourceOptions are the pins an intake document may omit and the CLI
// supplies. A flag fills an absent field; it never overrides one the file
// states, so a signed request always says what its requester wrote.
type intakeSourceOptions struct {
	repository           string
	policy               string
	policyEventID        string
	source               string
	requesterRef         string
	title                string
	body                 string
	formFields           []string
	templateRef          string
	templateEventID      string
	slaPolicy            string
	configurationEventID string
	supersedes           string
}

func defaultIntakeSourceOptions() intakeSourceOptions {
	return intakeSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addIntakeSourceFlags(cmd *cobra.Command, opts *intakeSourceOptions) {
	cmd.Flags().StringVar(&opts.repository, "repo-addr", opts.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision the intake settings were read from")
	cmd.Flags().StringVar(&opts.source, "source", "", fmt.Sprintf("How the request arrived: one of %s", intakeSourceList()))
	cmd.Flags().StringVar(&opts.requesterRef, "requester-ref", "", "Opaque requester reference for a relayed request")
	cmd.Flags().StringVar(&opts.title, "title", "", "One-line summary of the request")
	cmd.Flags().StringVar(&opts.body, "body", "", "Narrative body of the request")
	cmd.Flags().StringArrayVar(&opts.formFields, "form", nil, "Structured form answer as key=value; repeatable")
	cmd.Flags().StringVar(&opts.templateRef, "template-ref", "", "Template coordinate this request was filled against")
	cmd.Flags().StringVar(&opts.templateEventID, "template-event-id", "", "Exact template revision the form was filled against")
	cmd.Flags().StringVar(&opts.slaPolicy, "sla-policy", "", "Service-level policy this request is measured against; must be the repository default")
	cmd.Flags().StringVar(&opts.configurationEventID, "configuration-event-id", "", "Exact intake-configuration revision the SLA policy was read from")
	cmd.Flags().StringVar(&opts.supersedes, "supersedes", "", "Intake coordinate this request replaces")
}

// intakeValidationEnvelope keeps three answers apart on purpose.
//
// Structural validity, resolvable evidence, and baseline admission are
// different questions, and collapsing them is how a missing policy revision
// turns into a permanent accusation of spam. A quarantined request is valid; it
// is simply not admitted, and this envelope never says otherwise.
type intakeValidationEnvelope struct {
	Schema     string `json:"schema"`
	Valid      bool   `json:"valid"`
	Repository string `json:"repository,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	IntakeID   string `json:"intake_id,omitempty"`
	Submitter  string `json:"submitter,omitempty"`
	Source     string `json:"source,omitempty"`
	Requester  string `json:"requester,omitempty"`
	Title      string `json:"title,omitempty"`
	FormFields int    `json:"form_fields"`
	Digest     string `json:"digest,omitempty"`

	// EvidenceResolved is false whenever a pin this request names could not be
	// resolved locally. It never makes the request invalid.
	EvidenceResolved bool     `json:"evidence_resolved"`
	EvidencePending  []string `json:"evidence_pending,omitempty"`

	// Admission is present only when an applicable policy revision was
	// supplied. Absent means unresolved, which is not the same as quarantined.
	Admission       *protocol.IntakeAdmissionV1 `json:"admission,omitempty"`
	AdmissionReason string                      `json:"admission_unresolved_reason,omitempty"`

	Error string `json:"error,omitempty"`
}

type intakeSubmitEnvelope struct {
	Schema     string                      `json:"schema"`
	DryRun     bool                        `json:"dry_run"`
	Repository string                      `json:"repository,omitempty"`
	Coordinate string                      `json:"coordinate,omitempty"`
	IntakeID   string                      `json:"intake_id,omitempty"`
	Submitter  string                      `json:"submitter,omitempty"`
	EventID    string                      `json:"event_id,omitempty"`
	Event      *gonostr.Event              `json:"event,omitempty"`
	Difficulty int                         `json:"difficulty_bits,omitempty"`
	Relays     []nip34.RelayPublishResult  `json:"relays,omitempty"`
	Accepted   int                         `json:"accepted_relays"`
	Admission  *protocol.IntakeAdmissionV1 `json:"admission,omitempty"`
	Error      string                      `json:"error,omitempty"`
}

func newIntakeValidateCmd() *cobra.Command {
	opts := defaultIntakeSourceOptions()
	var submitter, policyFile string
	cmd := &cobra.Command{
		Use: "validate [file|-]", Short: "Validate and canonicalize an intake request without publishing it",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			document := ""
			if len(args) == 1 {
				document = args[0]
			}
			envelope := intakeValidationEnvelope{Schema: intakeValidationSchema}
			payload, err := loadIntakeRequest(cmd, document, opts, strings.TrimSpace(submitter))
			if err != nil {
				envelope.Error = err.Error()
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), envelope)
				}
				return exitError(exitConflict, err)
			}
			describeIntakeRequest(&envelope, payload, strings.TrimSpace(submitter))
			envelope.Valid = true

			// A pinned template or configuration revision is evidence this
			// command cannot resolve on its own: it holds no index. Saying so
			// is the honest answer; guessing that the current revision will do
			// is how a signed request silently changes meaning.
			if payload.Form.TemplateEventID != "" {
				envelope.EvidencePending = append(envelope.EvidencePending, "template-revision")
			}
			if payload.ConfigurationEventID != "" {
				envelope.EvidencePending = append(envelope.EvidencePending, "intake-configuration-revision")
			}
			envelope.EvidenceResolved = len(envelope.EvidencePending) == 0

			switch {
			case strings.TrimSpace(policyFile) == "":
				envelope.AdmissionReason = "no applicable repository policy supplied"
			default:
				admission, err := previewIntakeAdmission(cmd, policyFile, payload, strings.TrimSpace(submitter))
				if err != nil {
					envelope.AdmissionReason = err.Error()
				} else {
					envelope.Admission = &admission
				}
			}

			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			_, writeErr := fmt.Fprintln(cmd.OutOrStdout(), intakeTextRow(payload, envelope.Coordinate, ""))
			return writeErr
		},
	}
	addIntakeSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&submitter, "submitter", "", "Submitter public key used to complete the coordinate and check a self-asserted requester")
	cmd.Flags().StringVar(&policyFile, "policy-file", "", "Applicable manifest.repository-policy.v1 document to preview baseline admission against")
	return cmd
}

func newIntakeSubmitCmd() *cobra.Command {
	opts := defaultIntakeSourceOptions()
	var signing signingOptions
	var relays []string
	var powBits int
	cmd := &cobra.Command{
		Use: "submit [file|-]", Short: "Publish a caller-signed intake request directly to relays",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			document := ""
			if len(args) == 1 {
				document = args[0]
			}
			ctx := cmd.Context()
			signer, _, err := signerFromOptions(ctx, signing, true)
			if err != nil {
				return err
			}
			submitter, err := publicKeyFromSigner(ctx, signer)
			if err != nil {
				return err
			}
			payload, err := loadIntakeRequest(cmd, document, opts, submitter)
			if err != nil {
				return exitError(exitUsage, err)
			}
			envelope := intakeSubmitEnvelope{Schema: intakeSubmitSchema, DryRun: signing.dryRun}
			coordinate, _ := protocol.IntakeRequestCoordinate(submitter, payload.Repository, payload.IntakeID)
			envelope.Repository, envelope.Coordinate = payload.Repository, coordinate
			envelope.IntakeID, envelope.Submitter = payload.IntakeID, submitter

			// The submitter is declared to the builder, so a misattributed
			// request is refused before it spends a signature -- or, under
			// proof of work, before it spends the work. It also puts the public
			// key in place before grinding, which matters because the event ID
			// commits to it: work ground against an empty author would be
			// destroyed the moment the event was signed.
			event, err := nip34.BuildIntakeRequestEntityEvent(payload, submitter, time.Now().UTC())
			if err != nil {
				return exitError(exitUsage, err)
			}
			if powBits > 0 {
				observed, err := nip34.GrindIntakeProofOfWork(ctx, event, powBits)
				if err != nil {
					// A cancelled grind published nothing and signed nothing.
					return exitError(exitTimeout, fmt.Errorf("grind proof of work: %w", err))
				}
				envelope.Difficulty = observed
			}
			if err := signTeamPolicyEvent(ctx, signer, event); err != nil {
				return err
			}
			if _, err := protocol.ValidateCollaborationEntityEvent(event); err != nil {
				return exitError(exitConflict, fmt.Errorf("signed intake request is invalid: %w", err))
			}
			envelope.EventID = event.ID.Hex()

			if signing.dryRun {
				envelope.Event = event
				if agentJSON(cmd) {
					return writeJSON(cmd.OutOrStdout(), envelope)
				}
				return writeEvents(cmd, []*gonostr.Event{event})
			}

			results, err := nip34.NewPublisher().PublishSigned(ctx, relaysWithEnv(relays), event)
			if err != nil {
				envelope.Error = err.Error()
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), envelope)
				}
				return err
			}
			envelope.Relays = results
			for _, result := range results {
				if result.OK {
					envelope.Accepted++
				}
			}
			// The outcome is decided before anything is rendered. Printing a
			// success row and then exiting non-zero would tell the reader two
			// different things about the same submission.
			//
			// Every relay refusing means nothing was recorded anywhere, which
			// is a failure. A partial acceptance is not: republishing the same
			// signed event to the rest is idempotent, while minting a second
			// request would be a duplicate somebody has to triage.
			var outcome error
			if envelope.Accepted == 0 {
				outcome = exitError(exitConflict, fmt.Errorf("no relay accepted the intake request"))
				envelope.Error = "no relay accepted the intake request"
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
					return err
				}
			} else if outcome == nil {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), intakeTextRow(payload, coordinate, event.ID.Hex())); err != nil {
					return err
				}
			}
			return outcome
		},
	}
	addIntakeSourceFlags(cmd, &opts)
	cmd.Flags().StringArrayVar(&relays, "relay", nil, "Relay URL to publish to; repeatable, defaults to the configured relay set")
	cmd.Flags().IntVar(&powBits, "pow-bits", 0, "Grind a NIP-13 commitment to this many leading zero bits before signing")
	addSigningFlags(cmd, &signing)
	return cmd
}

// loadIntakeRequest builds a request from an optional document plus flags.
//
// A flag fills an absent field and never overrides a stated one: an intake
// request is a signed statement, and a CLI silently rewriting what its author
// wrote would make the signature a claim about bytes nobody chose.
func loadIntakeRequest(cmd *cobra.Command, path string, opts intakeSourceOptions, submitter string) (protocol.IntakeRequestV1, error) {
	var payload protocol.IntakeRequestV1
	if strings.TrimSpace(path) != "" {
		raw, err := readIntakeSource(cmd, path)
		if err != nil {
			return protocol.IntakeRequestV1{}, err
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			return protocol.IntakeRequestV1{}, fmt.Errorf("decode intake request: %w", err)
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return protocol.IntakeRequestV1{}, fmt.Errorf("intake request document must contain exactly one JSON document")
		}
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaIntakeRequestV1
	}
	if payload.Source == "" {
		if flag := strings.TrimSpace(opts.source); flag != "" {
			payload.Source = protocol.IntakeSourceV1(flag)
		} else {
			payload.Source = protocol.IntakeSourceSelfService
		}
	} else if flag := strings.TrimSpace(opts.source); flag != "" && flag != string(payload.Source) {
		return protocol.IntakeRequestV1{}, fmt.Errorf("intake source in the file disagrees with the flag")
	}

	for _, field := range []struct {
		name  string
		value *string
		flag  string
	}{
		{"repository", &payload.Repository, opts.repository},
		{"policy", &payload.Policy, opts.policy},
		{"policy_event_id", &payload.PolicyEventID, opts.policyEventID},
		{"title", &payload.Title, opts.title},
		{"body", &payload.Body, opts.body},
		{"form.template_ref", &payload.Form.TemplateRef, opts.templateRef},
		{"form.template_event_id", &payload.Form.TemplateEventID, opts.templateEventID},
		{"sla_policy", &payload.SLAPolicy, opts.slaPolicy},
		{"configuration_event_id", &payload.ConfigurationEventID, opts.configurationEventID},
		{"supersedes_intake", &payload.SupersedesIntake, opts.supersedes},
	} {
		flag := strings.TrimSpace(field.flag)
		if *field.value == "" {
			*field.value = flag
			continue
		}
		if flag != "" && flag != *field.value {
			return protocol.IntakeRequestV1{}, fmt.Errorf("intake %s in the file disagrees with the flag", field.name)
		}
	}
	if payload.Policy == "" && payload.Repository != "" {
		// The policy coordinate is fully determined by the repository, because a
		// kind-30617 coordinate names its owner. Deriving it spares a requester
		// from typing a string they could only get wrong.
		if owner, err := protocol.RepositoryCoordinateOwner(payload.Repository); err == nil {
			if coordinate, err := protocol.EntityCoordinate(protocol.EntityPolicy, owner, payload.Repository, "current"); err == nil {
				payload.Policy = coordinate
			}
		}
	}
	requesterRef := strings.TrimSpace(opts.requesterRef)
	if payload.Requester.Type == "" {
		if payload.Source.SelfAsserted() {
			if requesterRef != "" {
				return protocol.IntakeRequestV1{}, fmt.Errorf("a %s request names its signer, so --requester-ref does not apply", payload.Source)
			}
			if submitter == "" {
				return protocol.IntakeRequestV1{}, fmt.Errorf("a %s request needs the submitter public key; pass --submitter or sign it", payload.Source)
			}
			payload.Requester = protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: submitter}
		} else {
			if requesterRef == "" {
				return protocol.IntakeRequestV1{}, fmt.Errorf("a %s request requires --requester-ref", payload.Source)
			}
			payload.Requester = protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterOpaque, Ref: requesterRef}
		}
	} else if requesterRef != "" {
		// A flag fills an absent field and never overrides a stated one, so a
		// flag that disagrees with the document is a refusal rather than a
		// value that quietly does nothing.
		if payload.Requester.Type != protocol.IntakeRequesterOpaque {
			return protocol.IntakeRequestV1{}, fmt.Errorf("--requester-ref does not apply to a %s requester", payload.Requester.Type)
		}
		if payload.Requester.Ref != requesterRef {
			return protocol.IntakeRequestV1{}, fmt.Errorf("intake requester ref in the file disagrees with the flag")
		}
	}

	fields, err := parseIntakeFormFields(opts.formFields)
	if err != nil {
		return protocol.IntakeRequestV1{}, err
	}
	if len(fields) != 0 {
		if len(payload.Form.Fields) != 0 {
			return protocol.IntakeRequestV1{}, fmt.Errorf("intake form fields in the file disagree with --form")
		}
		payload.Form.Fields = fields
	}

	canonical, err := protocol.CanonicalIntakeRequestV1(payload)
	if err != nil {
		return protocol.IntakeRequestV1{}, err
	}
	if submitter != "" {
		if err := protocol.ValidateIntakeRequestSigner(canonical, submitter); err != nil {
			return protocol.IntakeRequestV1{}, err
		}
	}
	return canonical, nil
}

// previewIntakeAdmission derives the baseline disposition against a supplied
// policy document. It is a preview because it is the caller who asserted the
// policy is the applicable one; the projection resolves that for real.
func previewIntakeAdmission(cmd *cobra.Command, path string, payload protocol.IntakeRequestV1, submitter string) (protocol.IntakeAdmissionV1, error) {
	if submitter == "" {
		return protocol.IntakeAdmissionV1{}, fmt.Errorf("previewing admission needs --submitter")
	}
	raw, err := readIntakeSource(cmd, path)
	if err != nil {
		return protocol.IntakeAdmissionV1{}, err
	}
	var policy protocol.RepositoryPolicy
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&policy); err != nil {
		return protocol.IntakeAdmissionV1{}, fmt.Errorf("decode repository policy: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		// Exactly one document, so appended garbage or a second policy cannot
		// be silently ignored and previewed against the wrong one.
		return protocol.IntakeAdmissionV1{}, fmt.Errorf("policy document must contain exactly one JSON document")
	}
	// The event ID is not known before signing, so a preview cannot measure
	// work. It reports the identity-based modes truthfully and refuses to
	// pretend about proof of work.
	if policy.ResolvedIntakeSettings().Mode == protocol.IntakeModeProofOfWork {
		return protocol.IntakeAdmissionV1{}, fmt.Errorf("proof-of-work admission is only decidable once the request is signed")
	}
	// The caller asserted this file is the revision in force; a local file
	// cannot prove it, which is why the envelope calls this a preview and the
	// revision it names is the request's own pin rather than a resolved one.
	applied := protocol.AppliedRepositoryPolicyV1{
		Repository:    payload.Repository,
		Policy:        payload.Policy,
		PolicyEventID: payload.PolicyEventID,
		Settings:      policy,
	}
	evidence := protocol.IntakeEventEvidenceV1{Author: submitter, EventID: strings.Repeat("0", 64)}
	return protocol.EvaluateIntakeAdmission(applied, evidence)
}

func describeIntakeRequest(envelope *intakeValidationEnvelope, payload protocol.IntakeRequestV1, submitter string) {
	envelope.Repository, envelope.IntakeID = payload.Repository, payload.IntakeID
	envelope.Source, envelope.Title = string(payload.Source), payload.Title
	envelope.FormFields = len(payload.Form.Fields)
	envelope.Submitter = submitter
	if payload.Requester.Type == protocol.IntakeRequesterPrincipal {
		envelope.Requester = payload.Requester.PubKey
	} else {
		envelope.Requester = payload.Requester.Ref
	}
	if submitter != "" {
		if coordinate, err := protocol.IntakeRequestCoordinate(submitter, payload.Repository, payload.IntakeID); err == nil {
			envelope.Coordinate = coordinate
		}
	}
	if digest, err := protocol.IntakeRequestDigest(payload); err == nil {
		envelope.Digest = digest
	}
}

func intakeTextRow(payload protocol.IntakeRequestV1, coordinate, eventID string) string {
	parts := []string{payload.IntakeID, string(payload.Source), payload.Title}
	if coordinate != "" {
		parts = append(parts, coordinate)
	}
	if eventID != "" {
		parts = append(parts, eventID)
	}
	return strings.Join(parts, "\t")
}

func parseIntakeFormFields(values []string) ([]protocol.IntakeFormFieldV1, error) {
	if len(values) == 0 {
		return nil, nil
	}
	fields := make([]protocol.IntakeFormFieldV1, 0, len(values))
	for _, value := range values {
		key, answer, ok := strings.Cut(value, "=")
		if !ok {
			return nil, fmt.Errorf("--form %q must be key=value", value)
		}
		fields = append(fields, protocol.IntakeFormFieldV1{Key: strings.TrimSpace(key), Value: strings.TrimSpace(answer)})
	}
	return fields, nil
}

func intakeSourceList() string {
	sources := protocol.IntakeSources()
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		names = append(names, string(source))
	}
	return strings.Join(names, ", ")
}

func readIntakeSource(cmd *cobra.Command, path string) ([]byte, error) {
	if strings.TrimSpace(path) == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}
