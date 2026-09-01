package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

const (
	DefaultWispSweepInterval = time.Minute
	DefaultWispSweepLimit    = 64
)

type ExpiredWispBurner interface {
	BurnExpiredWisp(context.Context, indexstore.MoleculeRunRecord, string) error
}

// JournaledWispBurner prepares the same signed burn group as an explicit CLI
// request, persists it before publication, and resumes it through the command
// processor. The deterministic request ID makes restart discovery idempotent.
type JournaledWispBurner struct {
	State            MoleculeLifecycleStateRepository
	Preparer         MoleculeLifecyclePreparingLedger
	Journal          *CommandJournal
	Processor        *commandProcessor
	Signer           nip34.Signer
	PolicyReferences map[string]PolicyReference
	Now              func() time.Time
}

func (b *JournaledWispBurner) BurnExpiredWisp(ctx context.Context, record indexstore.MoleculeRunRecord, commandID string) error {
	if b == nil || b.State == nil || b.Preparer == nil || b.Journal == nil || b.Processor == nil || b.Signer == nil {
		return fmt.Errorf("journaled wisp burner is incomplete")
	}
	if record.Run.ExpiresAt == nil {
		return fmt.Errorf("expired wisp %s has no expiry", record.Run.RunID)
	}
	state, err := b.State.LoadMoleculeLifecycleState(ctx, record.Key.Repository, record.Key.RunID)
	if err != nil {
		return err
	}
	policy := b.PolicyReferences[record.Key.Repository]
	if policy.Coordinate == "" || policy.EventID == "" {
		return fmt.Errorf("wisp burn policy evidence is unavailable for %s", record.Key.Repository)
	}
	bases := make(map[string]string, len(state.Tasks))
	for id, checkpoint := range state.Tasks {
		bases[id] = checkpoint.CompatibilityRevision
	}
	evaluation := time.Unix(*record.Run.ExpiresAt, 0).UTC()
	request := MoleculeLifecycleRequest{CommandID: commandID, Repository: record.Key.Repository, RunID: record.Key.RunID,
		ExpectedRunEventID: state.Run.EventID, ExpectedRunRevision: state.Run.RowRevision, ExpectedGeneration: state.Generation,
		PlanDigest: state.Run.Run.PlanDigest, TaskBaseRevisions: bases, At: evaluation, Policy: policy}
	group, err := b.Preparer.PrepareMoleculeBurn(ctx, request)
	if err != nil {
		return err
	}
	params, err := json.Marshal(map[string]any{"repo_addr": request.Repository, "run_id": request.RunID,
		"expected_run_event_id": request.ExpectedRunEventID, "expected_run_revision": request.ExpectedRunRevision,
		"expected_generation": request.ExpectedGeneration, "plan_digest": request.PlanDigest, "task_base_revisions": request.TaskBaseRevisions,
		"evaluation_time": request.At.Unix(), "policy": policy.Coordinate, "policy_event_id": policy.EventID})
	if err != nil {
		return err
	}
	rpc := cascontextvm.Request{JSONRPC: cascontextvm.JSONRPCVersion, ID: json.RawMessage(fmt.Sprintf("%q", commandID)), Method: "molecule/burn", Params: params}
	content, err := json.Marshal(rpc)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if b.Now != nil {
		now = b.Now().UTC()
	}
	command := &gonostr.Event{Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: gonostr.Timestamp(now.Unix()),
		Tags: gonostr.Tags{{"method", "molecule/burn"}, {"schema", nip34.TaskIntentSchema}}, Content: string(content)}
	if err := b.Signer.SignEvent(ctx, command); err != nil {
		return err
	}
	current, created, err := b.Journal.Begin(command, command, false, now)
	if err != nil {
		return err
	}
	if current.Phase == CommandComplete {
		return nil
	}
	if created || current.Phase == CommandReceived {
		current, err = b.Journal.SaveMutationGroup(current.EventID, group, now)
		if err != nil {
			return err
		}
	}
	return b.Processor.Resume(ctx, current)
}

// WispSweeper discovers expiry from the active index and delegates cleanup to
// the normal signed mutation/group pipeline. It never edits projections.
type WispSweeper struct {
	Store        indexstore.Store
	Repositories []string
	Burner       ExpiredWispBurner
	Interval     time.Duration
	Limit        int
	Now          func() time.Time
}

func (s *WispSweeper) Sweep(ctx context.Context) (int, error) {
	if s == nil || s.Store == nil || s.Burner == nil {
		return 0, fmt.Errorf("wisp sweeper store and burner are required")
	}
	limit := s.Limit
	if limit <= 0 {
		limit = DefaultWispSweepLimit
	}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	processed := 0
	for _, repository := range cleanStrings(s.Repositories) {
		if processed >= limit {
			break
		}
		var expired []indexstore.MoleculeRunRecord
		err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
			generation, found, err := tx.ActiveGeneration(ctx, repository)
			if err != nil || !found {
				return err
			}
			expired, err = tx.ListExpiredWisps(ctx, repository, generation, now)
			return err
		})
		if err != nil {
			return processed, err
		}
		for _, run := range expired {
			if processed >= limit {
				break
			}
			if err := ctx.Err(); err != nil {
				return processed, err
			}
			commandID := stableMutationID("molecule-wisp-expiry-burn", run.Run.RunID, fmt.Sprint(*run.Run.ExpiresAt))
			if err := s.Burner.BurnExpiredWisp(ctx, run, commandID); err != nil {
				return processed, err
			}
			processed++
		}
	}
	return processed, nil
}

func (s *WispSweeper) Run(ctx context.Context) error {
	if _, err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultWispSweepInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if _, err := s.Sweep(ctx); err != nil {
				return err
			}
		}
	}
}
