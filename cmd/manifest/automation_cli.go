package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/forgewriter"
	"github.com/chebizarro/nostrig/internal/gitea"
	githubapi "github.com/chebizarro/nostrig/internal/github"
	gitlabapi "github.com/chebizarro/nostrig/internal/gitlab"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

type manifestAutomationSubmitter struct {
	config  developmentautomation.AutomationConfig
	options signingOptions
	timeout time.Duration
	runtime *cliapp.Runtime
	signer  nip34.Signer
}

var _ developmentautomation.CommandSubmitter = (*manifestAutomationSubmitter)(nil)

func (s *manifestAutomationSubmitter) resolved(ctx context.Context) (nip34.Signer, error) {
	if s.signer != nil {
		return s.signer, nil
	}
	signer, _, err := signerFromOptions(ctx, s.options, true)
	if err != nil {
		return nil, err
	}
	s.signer = signer
	return signer, nil
}
func (s *manifestAutomationSubmitter) ResolvePrincipal(ctx context.Context) (developmentautomation.PrincipalIdentity, error) {
	signer, err := s.resolved(ctx)
	if err != nil {
		return developmentautomation.PrincipalIdentity{}, err
	}
	key, err := cliapp.PublicKeyFromSigner(ctx, signer)
	if err != nil {
		return developmentautomation.PrincipalIdentity{}, err
	}
	return developmentautomation.PrincipalIdentity{Signer: key, Root: key}, nil
}
func (s *manifestAutomationSubmitter) Prepare(ctx context.Context, action developmentautomation.PlannedAction) (developmentautomation.PreparedArtifact, error) {
	signer, err := s.resolved(ctx)
	if err != nil {
		return developmentautomation.PreparedArtifact{}, err
	}
	params := action.Params
	if action.CLIOperation == "triage-route" && action.Routing != nil {
		// The planner pins exact evidence; the signed decision event is built
		// here because this is the runtime's only signing seam. The route stays
		// an ordinary caller-signed triage/route operation carrying the
		// automation grant, never a privileged mutation.
		routing := action.Routing
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, action.Repository, "current")
		if err != nil {
			return developmentautomation.PreparedArtifact{}, err
		}
		owner, err := protocol.RepositoryCoordinateOwner(action.Repository)
		if err != nil {
			return developmentautomation.PreparedArtifact{}, err
		}
		decision := protocol.IntakeDecisionV1{
			Intake: routing.Intake, IntakeEventID: routing.IntakeEventID,
			Reason:      protocol.IntakeDecisionReasonV1(routing.Reason),
			RouteTarget: &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: routing.Queue},
		}
		decisionEvent, err := nip34.BuildIntakeDecisionEvent(protocol.OpTriageRoute, decision, "30910:"+owner+":"+policyD, action.PolicyEventID, action.GrantReference, routing.Parents, time.Now().UTC())
		if err != nil {
			return developmentautomation.PreparedArtifact{}, err
		}
		if err := signTeamPolicyEvent(ctx, signer, decisionEvent); err != nil {
			return developmentautomation.PreparedArtifact{}, err
		}
		params = map[string]any{"repo_addr": action.Repository, "decision_event": decisionEvent, "expected_frontier_digest": routing.FrontierDigest}
	}
	event, err := cliapp.BuildMutationCommand(action.CLIOperation, s.config.Coordinator, params, time.Now().UTC())
	if err != nil {
		return developmentautomation.PreparedArtifact{}, err
	}
	if s.runtime == nil {
		s.runtime = cliapp.NewRuntime(cliapp.Dependencies{})
	}
	prepared, err := s.runtime.PrepareSignedMutationTransport(ctx, cliapp.MutationRequest{CLIOperation: action.CLIOperation}, event, signer)
	if err != nil {
		return developmentautomation.PreparedArtifact{}, err
	}
	return developmentautomation.PreparedArtifact{CLIOperation: action.CLIOperation, InnerEventJSON: prepared.InnerEventJSON(), GiftWrapEventJSON: prepared.GiftWrapEventJSON(), RequestEventID: prepared.RequestEventID(), PublishedEventID: prepared.PublishedEventID(), Recipient: prepared.Recipient(), CorrelationID: prepared.CorrelationID()}, nil
}
func (s *manifestAutomationSubmitter) Submit(ctx context.Context, artifact developmentautomation.PreparedArtifact) (developmentautomation.Submission, error) {
	signer, err := s.resolved(ctx)
	if err != nil {
		return developmentautomation.Submission{}, err
	}
	prepared, err := cliapp.RestorePreparedMutation(artifact.InnerEventJSON, artifact.GiftWrapEventJSON, artifact.RequestEventID, artifact.PublishedEventID, artifact.Recipient, artifact.CorrelationID)
	if err != nil {
		return developmentautomation.Submission{}, err
	}
	request := cliapp.MutationRequest{CLIOperation: artifact.CLIOperation, Relays: s.config.Relays, Recipient: s.config.Coordinator, Timeout: s.timeout}
	if s.runtime == nil {
		s.runtime = cliapp.NewRuntime(cliapp.Dependencies{})
	}
	result, err := s.runtime.ExecutePreparedMutation(ctx, request, prepared, signer)
	submission := developmentautomation.Submission{Ambiguous: result.Ambiguous, Acknowledged: result.Acknowledged, AckEventID: result.ResponseEventID, OperationIDs: automationResultOperationIDs(result.Result)}
	if err == nil || result.Ambiguous || result.Acknowledged {
		submission.Accepted = 1
	}
	if err != nil {
		submission.SafeError = &developmentautomation.SafeError{Code: string(cliapp.Classify(err)), Message: "prepared relay transport failed"}
		submission.Conflict = cliapp.Classify(err) == cliapp.ErrorConflict
		submission.Rejected = cliapp.Classify(err) == cliapp.ErrorRejected
	}
	return submission, err
}

func automationResultOperationIDs(raw json.RawMessage) []string {
	var result struct {
		OperationID       string   `json:"operation_id"`
		OperationIDs      []string `json:"operation_ids"`
		CommentRevisionID string   `json:"comment_revision_id"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	values := append([]string{result.OperationID, result.CommentRevisionID}, result.OperationIDs...)
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if !automationLowerHex(value, 64) || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func automationLowerHex(value string, size int) bool {
	if len(value) != size || strings.ToLower(value) != value {
		return false
	}
	for i := range value {
		if (value[i] < '0' || value[i] > '9') && (value[i] < 'a' || value[i] > 'f') {
			return false
		}
	}
	return true
}

func newAutomationCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "automation", Short: "Inspect and recover relay-only development automation"}
	cmd.AddCommand(newAutomationValidateConfigCmd(), newAutomationStatusCmd(), newAutomationRetryCmd(), newAutomationBranchCmd(), newAutomationParseDirectivesCmd(), newAutomationRunCmd(), newAutomationDaemonCmd())
	return cmd
}

func loadAutomationConfig(path string) (developmentautomation.AutomationConfig, error) {
	if strings.TrimSpace(path) == "" {
		return developmentautomation.AutomationConfig{}, errors.New("--config is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return developmentautomation.AutomationConfig{}, err
	}
	return developmentautomation.DecodeConfig(data)
}

func newAutomationValidateConfigCmd() *cobra.Command {
	var path string
	cmd := &cobra.Command{Use: "validate-config", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		config, err := loadAutomationConfig(path)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"valid": true, "manifest_repository": config.ManifestRepository, "rules": len(config.Rules), "source_bindings": len(config.SourceBindings)})
	}}
	cmd.Flags().StringVar(&path, "config", "", "Development automation YAML configuration")
	return cmd
}

func newAutomationStatusCmd() *cobra.Command {
	var configPath, dbPath string
	cmd := &cobra.Command{Use: "status", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if configPath != "" {
			config, err := loadAutomationConfig(configPath)
			if err != nil {
				return err
			}
			if dbPath == "" {
				dbPath = config.OperationalDBPath
			}
		}
		store, err := developmentautomation.OpenSQLiteReadOnly(cmd.Context(), dbPath)
		if err != nil {
			return err
		}
		defer store.Close()
		actions, err := store.ListActions(cmd.Context())
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"actions": actions, "operational_db_path": store.Path()})
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	cmd.Flags().StringVar(&dbPath, "operational-db", "", "Standalone development automation SQLite sidecar")
	return cmd
}

func automationOperationMaterialized(ctx context.Context, indexPath, repository, eventID string) (bool, error) {
	store, err := indexsqlite.OpenReadOnly(ctx, indexPath, indexsqlite.Options{})
	if err != nil {
		return false, err
	}
	defer store.Close()
	materialized := false
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		event, found, err := tx.ValidEvent(ctx, eventID)
		if err != nil || !found {
			return err
		}
		if event.Repository != repository || event.InputSequence == 0 {
			return nil
		}
		inputs, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: repository, AfterInputSequence: event.InputSequence - 1, ThroughInputSequence: event.InputSequence})
		if err != nil {
			return err
		}
		for _, input := range inputs {
			if input.Event.EventID == eventID && input.Disposition != nil && input.Disposition.Disposition == indexstore.DispositionApplied {
				materialized = true
			}
		}
		return nil
	})
	return materialized, err
}

func automationTaskState(ctx context.Context, config developmentautomation.AutomationConfig, identifier string) (protocol.TaskStateV3, error) {
	store, err := indexsqlite.OpenReadOnly(ctx, config.LocalIndexPath, indexsqlite.Options{})
	if err != nil {
		return protocol.TaskStateV3{}, err
	}
	defer store.Close()
	var state protocol.TaskStateV3
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, config.ManifestRepository)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("automation repository has no active local projection")
		}
		key, found, err := tx.ResolveTaskIdentifier(ctx, generation, config.ManifestRepository, identifier)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("task %q was not found in the active local projection", identifier)
		}
		record, found, err := tx.Task(ctx, key, generation)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("task %q was not found in the active local projection", identifier)
		}
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
			return fmt.Errorf("decode task checkpoint: %w", err)
		}
		state = checkpoint.Task
		return nil
	})
	return state, err
}

func certifiedDisplayAlias(state protocol.TaskStateV3) string {
	alias := strings.TrimSpace(state.Metadata[protocol.DisplayAliasMetadataKey])
	if alias != "" && slices.Contains(state.Aliases, alias) {
		return alias
	}
	return ""
}

func newAutomationBranchCmd() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{Use: "branch TASK_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		config, err := loadAutomationConfig(configPath)
		if err != nil {
			return err
		}
		state, err := automationTaskState(cmd.Context(), config, args[0])
		if err != nil {
			return err
		}
		name, err := developmentautomation.GenerateBranchName(developmentautomation.BranchNameInput{
			Repository: config.ManifestRepository, CanonicalTaskID: state.ID, Title: state.Title,
			CertifiedDisplayAlias: certifiedDisplayAlias(state),
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), name)
		return err
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	return cmd
}

func automationReferences(ctx context.Context, config developmentautomation.AutomationConfig) ([]developmentautomation.TaskReference, error) {
	store, err := indexsqlite.OpenReadOnly(ctx, config.LocalIndexPath, indexsqlite.Options{})
	if err != nil {
		return nil, err
	}
	defer store.Close()
	references := make([]developmentautomation.TaskReference, 0)
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, config.ManifestRepository)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("automation repository has no active local projection")
		}
		cursor := ""
		for {
			page, err := tx.QueryTasks(ctx, generation, indexstore.TaskQuery{Repository: config.ManifestRepository, IncludeDeleted: true, Sort: indexstore.TaskSortTaskID, Direction: indexstore.SortAscending, Limit: 500, Cursor: cursor})
			if err != nil {
				return err
			}
			for _, record := range page.Tasks {
				var checkpoint protocol.TaskCheckpointV3
				if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
					return fmt.Errorf("decode task checkpoint: %w", err)
				}
				alias := certifiedDisplayAlias(checkpoint.Task)
				generic := make([]string, 0, len(checkpoint.Task.Aliases))
				for _, candidate := range checkpoint.Task.Aliases {
					if candidate != alias {
						generic = append(generic, candidate)
					}
				}
				references = append(references, developmentautomation.TaskReference{CanonicalTaskID: checkpoint.Task.ID, CertifiedAlias: alias, GenericAliases: generic})
			}
			if page.NextCursor == "" {
				return nil
			}
			cursor = page.NextCursor
		}
	})
	return references, err
}

func newAutomationParseDirectivesCmd() *cobra.Command {
	var configPath string
	cmd := &cobra.Command{Use: "parse-directives [FILE]", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		config, err := loadAutomationConfig(configPath)
		if err != nil {
			return err
		}
		var body []byte
		if len(args) == 0 || args[0] == "-" {
			body, err = io.ReadAll(cmd.InOrStdin())
		} else {
			body, err = os.ReadFile(args[0])
		}
		if err != nil {
			return err
		}
		references, err := automationReferences(cmd.Context(), config)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(developmentautomation.ParseMagicWords(string(body), references))
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	return cmd
}

func automationWatcher(ctx context.Context, config developmentautomation.AutomationConfig, signing signingOptions, timeout time.Duration) (*developmentautomation.Watcher, time.Duration, error) {
	repositories := map[string]developmentautomation.RepositoryBinding{}
	var minimum time.Duration
	for _, binding := range config.RepositoryBindings {
		repositories[binding.Name] = binding
		interval, err := binding.PollInterval()
		if err != nil {
			return nil, 0, err
		}
		if minimum == 0 || interval < minimum {
			minimum = interval
		}
	}
	var sources []developmentautomation.BoundObservationSource
	var writers []developmentautomation.BoundForgeWriter
	writerKeys := map[string]bool{}
	for _, source := range config.SourceBindings {
		binding, ok := repositories[source.Reference]
		if !ok {
			continue
		}
		switch source.Source {
		case "gitea":
			token := ""
			if binding.TokenFile != "" {
				var err error
				token, err = gitea.ReadTokenFile(binding.TokenFile)
				if err != nil {
					return nil, 0, err
				}
			}
			client, err := gitea.NewClient(binding.ForgeOrigin, token, nil)
			if err != nil {
				return nil, 0, err
			}
			sources = append(sources, developmentautomation.BoundObservationSource{Name: source.Name, Source: &developmentautomation.GiteaSource{Name: source.Name, Binding: binding, Client: client}})
			if binding.WriteEnabled && !writerKeys[source.Source+"\x00"+binding.Name] {
				writer, err := forgewriter.New(source.Source, binding.ForgeOrigin, token, binding.ForgeOwner, binding.ForgeRepository, nil)
				if err != nil {
					return nil, 0, err
				}
				writers = append(writers, developmentautomation.BoundForgeWriter{Provider: source.Source, RepositoryBinding: binding.Name, Writer: writer})
				writerKeys[source.Source+"\x00"+binding.Name] = true
			}
		case "github":
			token, err := githubapi.ReadTokenFile(binding.TokenFile)
			if err != nil {
				return nil, 0, err
			}
			client, err := githubapi.NewClient(binding.ForgeOrigin, token, nil)
			if err != nil {
				return nil, 0, err
			}
			sources = append(sources, developmentautomation.BoundObservationSource{Name: source.Name, Source: &developmentautomation.GitHubSource{Name: source.Name, Binding: binding, Client: client}})
			if binding.WriteEnabled && !writerKeys[source.Source+"\x00"+binding.Name] {
				writer, err := forgewriter.New(source.Source, binding.ForgeOrigin, token, binding.ForgeOwner, binding.ForgeRepository, nil)
				if err != nil {
					return nil, 0, err
				}
				writers = append(writers, developmentautomation.BoundForgeWriter{Provider: source.Source, RepositoryBinding: binding.Name, Writer: writer})
				writerKeys[source.Source+"\x00"+binding.Name] = true
			}
		case "gitlab":
			token, err := gitlabapi.ReadTokenFile(binding.TokenFile)
			if err != nil {
				return nil, 0, err
			}
			client, err := gitlabapi.NewClient(binding.ForgeOrigin, token, nil)
			if err != nil {
				return nil, 0, err
			}
			sources = append(sources, developmentautomation.BoundObservationSource{Name: source.Name, Source: &developmentautomation.GitLabSource{Name: source.Name, Binding: binding, Client: client}})
			if binding.WriteEnabled && !writerKeys[source.Source+"\x00"+binding.Name] {
				writer, err := forgewriter.New(source.Source, binding.ForgeOrigin, token, binding.ForgeOwner, binding.ForgeRepository, nil)
				if err != nil {
					return nil, 0, err
				}
				writers = append(writers, developmentautomation.BoundForgeWriter{Provider: source.Source, RepositoryBinding: binding.Name, Writer: writer})
				writerKeys[source.Source+"\x00"+binding.Name] = true
			}
		case "nip34":
			sources = append(sources, developmentautomation.BoundObservationSource{Name: source.Name, Source: &developmentautomation.NIP34Source{Name: source.Name, Binding: binding, Relays: config.Relays, Client: nip34.NewClient()}})
		}
	}
	if config.Routing.Enabled {
		sources = append(sources, routingIntakeSource(config))
	}
	if len(sources) == 0 {
		return nil, 0, errors.New("automation config has no Gitea, GitHub, GitLab, or NIP-34 observation sources")
	}
	store, err := developmentautomation.OpenSQLite(ctx, config.OperationalDBPath)
	if err != nil {
		return nil, 0, err
	}
	watcher := &developmentautomation.Watcher{Sources: sources, Store: store, ForgeWriters: writers}
	snapshots := manifestAutomationSnapshot{config: config}
	snapshot := func(ctx context.Context, _ developmentautomation.Observation) (developmentautomation.MagicWordSnapshot, error) {
		return snapshots.load(ctx)
	}
	scopeRevision := strings.Join([]string{config.ManifestRepository, config.Coordinator, config.AutomationPrincipal, config.GrantReference}, "\x00")
	if config.MagicWords.Enabled {
		plannerConfig := config.MagicWords
		plannerConfig.ScopeRevision = scopeRevision
		watcher.Planners = append(watcher.Planners, &developmentautomation.MagicWordPlanner{Config: plannerConfig, Snapshot: snapshot})
	}
	if len(config.CIRules) != 0 {
		watcher.Planners = append(watcher.Planners, &developmentautomation.CIPlanner{Rules: config.CIRules, ScopeRevision: scopeRevision, Snapshot: snapshot})
	}
	if config.ParentSuggestions.Enabled {
		watcher.MaterializedPlanners = append(watcher.MaterializedPlanners, &developmentautomation.ParentPlanner{Config: config.ParentSuggestions, ScopeRevision: scopeRevision, Snapshot: snapshots.loadParent})
	}
	if config.Routing.Enabled {
		watcher.Planners = append(watcher.Planners, &developmentautomation.RoutingPlanner{Config: config.Routing, Snapshot: snapshots.loadRouting})
	}
	if len(watcher.Planners) != 0 || len(watcher.MaterializedPlanners) != 0 {
		watcher.Runtime = &developmentautomation.Runtime{Config: config, Store: store, Snapshots: snapshots, Submitter: &manifestAutomationSubmitter{config: config, options: signing, timeout: timeout}}
	}
	return watcher, minimum, nil
}

func newAutomationRunCmd() *cobra.Command {
	var configPath string
	var once bool
	var signing signingOptions
	var timeout time.Duration
	cmd := &cobra.Command{Use: "run", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if !once {
			return errors.New("automation run currently requires --once")
		}
		config, err := loadAutomationConfig(configPath)
		if err != nil {
			return err
		}
		watcher, _, err := automationWatcher(cmd.Context(), config, signing, timeout)
		if err != nil {
			return err
		}
		defer watcher.Store.Close()
		if err := watcher.RunOnce(cmd.Context()); err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"directive_decisions": watcher.Decisions})
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	cmd.Flags().BoolVar(&once, "once", false, "Poll every configured source once")
	cmd.Flags().DurationVar(&timeout, "response-timeout", 30*time.Second, "Maximum time to wait for a correlated response")
	addSigningFlags(cmd, &signing)
	_ = cmd.Flags().MarkHidden("dry-run")
	return cmd
}

func newAutomationDaemonCmd() *cobra.Command {
	var configPath, listen string
	var signing signingOptions
	var timeout time.Duration
	cmd := &cobra.Command{Use: "daemon", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		config, err := loadAutomationConfig(configPath)
		if err != nil {
			return err
		}
		watcher, interval, err := automationWatcher(cmd.Context(), config, signing, timeout)
		if err != nil {
			return err
		}
		defer watcher.Store.Close()
		if strings.TrimSpace(listen) == "" {
			listen = config.Webhooks.Listen
		}
		if strings.TrimSpace(listen) == "" && len(config.Webhooks.Bindings) == 0 {
			return watcher.Run(cmd.Context(), interval)
		}
		if strings.TrimSpace(listen) == "" {
			listen = "127.0.0.1:8081"
		}
		if len(config.Webhooks.Bindings) == 0 {
			return errors.New("webhook listen requires configured webhook bindings")
		}
		if err := developmentautomation.ValidateWebhookListen(listen, config.Webhooks.AllowExternal); err != nil {
			return err
		}
		runContext, cancelRun := context.WithCancel(cmd.Context())
		defer cancelRun()
		receiver, err := developmentautomation.NewWebhookReceiver(runContext, config.Webhooks, config.SourceBindings, func(message string) {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), message)
		})
		if err != nil {
			return err
		}
		listener, err := net.Listen("tcp", listen)
		if err != nil {
			return err
		}
		server := &http.Server{Handler: receiver, ReadHeaderTimeout: 5 * time.Second}
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdown)
		}()
		serverErrors := make(chan error, 1)
		go func() { serverErrors <- server.Serve(listener) }()
		watcherErrors := make(chan error, 1)
		go func() { watcherErrors <- watcher.RunWithWebhookWake(runContext, interval, receiver) }()
		select {
		case err := <-watcherErrors:
			return err
		case err := <-serverErrors:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	cmd.Flags().StringVar(&listen, "listen", "", "Webhook listen address (defaults to config or 127.0.0.1:8081)")
	cmd.Flags().DurationVar(&timeout, "response-timeout", 30*time.Second, "Maximum time to wait for a correlated response")
	addSigningFlags(cmd, &signing)
	_ = cmd.Flags().MarkHidden("dry-run")
	return cmd
}

func newAutomationRetryCmd() *cobra.Command {
	var configPath string
	var signing signingOptions
	var timeout time.Duration
	cmd := &cobra.Command{Use: "retry ACTION_KEY", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		config, err := loadAutomationConfig(configPath)
		if err != nil {
			return err
		}
		store, err := developmentautomation.OpenSQLite(cmd.Context(), config.OperationalDBPath)
		if err != nil {
			return err
		}
		defer store.Close()
		snapshots := manifestAutomationSnapshot{config: config}
		submitter := &manifestAutomationSubmitter{config: config, options: signing, timeout: timeout, runtime: cliapp.NewRuntime(cliapp.Dependencies{})}
		runtime := &developmentautomation.Runtime{Config: config, Store: store, Snapshots: snapshots, Submitter: submitter}
		updated, retryErr := runtime.Retry(cmd.Context(), args[0])
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(updated); err != nil {
			return err
		}
		return retryErr
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	cmd.Flags().DurationVar(&timeout, "response-timeout", 30*time.Second, "Maximum time to wait for a correlated response")
	addSigningFlags(cmd, &signing)
	_ = cmd.Flags().MarkHidden("dry-run")
	return cmd
}
