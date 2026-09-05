package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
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
	event, err := cliapp.BuildMutationCommand(action.CLIOperation, s.config.Coordinator, action.Params, time.Now().UTC())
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
	submission := developmentautomation.Submission{Ambiguous: result.Ambiguous, Acknowledged: result.Acknowledged, AckEventID: result.ResponseEventID}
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

func newAutomationCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "automation", Short: "Inspect and recover relay-only development automation"}
	cmd.AddCommand(newAutomationValidateConfigCmd(), newAutomationStatusCmd(), newAutomationRetryCmd())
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
		record, err := store.GetAction(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		if record.Artifact == nil {
			return errors.New("automation action has no signed artifact to retry")
		}
		materialized, err := automationOperationMaterialized(cmd.Context(), config.LocalIndexPath, record.Action.Repository, record.Action.ExpectedOperationID)
		if err != nil {
			return err
		}
		if materialized {
			updated, err := store.MarkMaterialized(cmd.Context(), record.Action.ActionKey, record.Action.ExpectedOperationID, time.Now().UTC())
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(updated)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signing, true)
		if err != nil {
			return err
		}
		pubkey, err := cliapp.PublicKeyFromSigner(cmd.Context(), signer)
		if err != nil {
			return err
		}
		if strings.ToLower(strings.TrimSpace(pubkey)) != config.AutomationPrincipal {
			return errors.New("resolved signer is not the configured automation principal")
		}
		prepared, err := cliapp.RestorePreparedMutation(record.Artifact.InnerEventJSON, record.Artifact.GiftWrapEventJSON, record.Artifact.RequestEventID, record.Artifact.PublishedEventID, record.Artifact.Recipient, record.Artifact.CorrelationID)
		if err != nil {
			return err
		}
		request := cliapp.MutationRequest{CLIOperation: record.Action.CLIOperation, Recipient: config.Coordinator, Relays: config.Relays, Timeout: timeout}
		result, submitErr := cliapp.NewRuntime(cliapp.Dependencies{}).ExecutePreparedMutation(cmd.Context(), request, prepared, signer)
		submission := developmentautomation.Submission{Ambiguous: result.Ambiguous, Acknowledged: result.Acknowledged, AckEventID: result.ResponseEventID}
		if submitErr == nil || result.Ambiguous || result.Acknowledged {
			submission.Accepted = 1
		}
		if submitErr != nil {
			submission.SafeError = &developmentautomation.SafeError{Code: string(cliapp.Classify(submitErr)), Message: "prepared relay transport failed"}
			submission.Conflict = cliapp.Classify(submitErr) == cliapp.ErrorConflict
			submission.Rejected = cliapp.Classify(submitErr) == cliapp.ErrorRejected
		}
		updated, journalErr := store.RecordSubmission(cmd.Context(), record.Action.ActionKey, submission, time.Now().UTC())
		if journalErr != nil {
			return journalErr
		}
		materialized, materializeErr := automationOperationMaterialized(cmd.Context(), config.LocalIndexPath, record.Action.Repository, record.Action.ExpectedOperationID)
		if materializeErr != nil && submitErr == nil {
			submitErr = materializeErr
		}
		if materialized {
			updated, journalErr = store.MarkMaterialized(cmd.Context(), record.Action.ActionKey, record.Action.ExpectedOperationID, time.Now().UTC())
			if journalErr != nil {
				return journalErr
			}
		}
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(updated); err != nil {
			return err
		}
		return submitErr
	}}
	cmd.Flags().StringVar(&configPath, "config", "", "Development automation YAML configuration")
	cmd.Flags().DurationVar(&timeout, "response-timeout", 30*time.Second, "Maximum time to wait for a correlated response")
	addSigningFlags(cmd, &signing)
	_ = cmd.Flags().MarkHidden("dry-run")
	return cmd
}
