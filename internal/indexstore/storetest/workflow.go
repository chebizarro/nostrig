package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f teamPolicyFixture) workflowConfiguration(team, previous string) protocol.WorkflowConfigurationV1 {
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: f.repository, Team: team,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Transitions: []protocol.WorkflowTransition{
			{FromStateID: "backlog", ToStateID: "started", Actors: []protocol.WorkflowActorRequirement{protocol.WorkflowActorAnyAuthorized}},
		},
	}
}

func (f teamPolicyFixture) workflowRecord(t *testing.T, generation, team, eventID, previous string, createdAt int64) indexstore.WorkflowConfigurationRecord {
	t.Helper()
	configuration := f.workflowConfiguration(team, previous)
	scope, err := configuration.Scope()
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
		Key: indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: scope}, ProjectionGeneration: generation,
		Configuration: configuration, EventID: eventID, Author: f.owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func runWorkflowConfigurationContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("workflow-configuration-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "workflow-generation"
		const other = "other-generation"
		first := strings.Repeat("1", 64)
		second := strings.Repeat("2", 64)

		repositoryFirst := f.workflowRecord(t, generation, "", first, "", 1_700_000_000)
		repositorySecond := f.workflowRecord(t, generation, "", second, first, 1_700_000_100)
		teamRecord := f.workflowRecord(t, generation, f.team, strings.Repeat("3", 64), "", 1_700_000_200)

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, id := range []string{generation, other} {
				if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
					Repository: f.repository, GenerationID: id, Status: indexstore.GenerationStaging,
					Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id)),
					StartedAt: time.Unix(100, 0).UTC(),
				}); err != nil {
					return err
				}
			}
			for _, record := range []indexstore.WorkflowConfigurationRecord{repositoryFirst, repositorySecond, teamRecord} {
				if err := tx.PutWorkflowConfigurationRevision(ctx, record); err != nil {
					return err
				}
			}
			// Retaining a revision twice is idempotent: the same bytes are not a
			// second revision.
			if err := tx.PutWorkflowConfigurationRevision(ctx, repositoryFirst); err != nil {
				return err
			}
			if _, err := tx.ReplaceWorkflowConfigurationProjection(ctx, repositorySecond, 0); err != nil {
				return err
			}
			_, err := tx.ReplaceWorkflowConfigurationProjection(ctx, teamRecord, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			current, found, err := tx.WorkflowConfiguration(ctx, indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: f.repository}, generation)
			if err != nil || !found || current.EventID != second || current.RowRevision != 1 {
				t.Fatalf("current=%#v found=%t err=%v", current, found, err)
			}
			// The superseded revision is still readable by exact event ID; that
			// is what keeps an already-signed pin verifiable.
			revision, found, err := tx.WorkflowConfigurationRevision(ctx, f.repository, generation, first)
			if err != nil || !found || revision.Key.Scope != f.repository {
				t.Fatalf("revision=%#v found=%t err=%v", revision, found, err)
			}
			revisions, err := tx.ListWorkflowConfigurationRevisions(ctx, generation, indexstore.WorkflowConfigurationQuery{Repository: f.repository, Scope: f.repository})
			if err != nil || len(revisions) != 2 || revisions[0].EventID != first || revisions[1].EventID != second {
				t.Fatalf("revisions=%#v err=%v", revisions, err)
			}
			all, err := tx.ListWorkflowConfigurations(ctx, generation, indexstore.WorkflowConfigurationQuery{Repository: f.repository})
			if err != nil || len(all) != 2 {
				t.Fatalf("configurations=%#v err=%v", all, err)
			}
			byTeam, err := tx.ListWorkflowConfigurations(ctx, generation, indexstore.WorkflowConfigurationQuery{Repository: f.repository, Team: f.team})
			if err != nil || len(byTeam) != 1 || byTeam[0].Key.Scope != f.team {
				t.Fatalf("team configurations=%#v err=%v", byTeam, err)
			}

			// Generations are isolated: another generation sees nothing.
			if _, found, err := tx.WorkflowConfiguration(ctx, indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: f.repository}, other); err != nil || found {
				t.Fatalf("configuration leaked across generations: found=%t err=%v", found, err)
			}
			if _, found, err := tx.WorkflowConfigurationRevision(ctx, f.repository, other, first); err != nil || found {
				t.Fatalf("revision leaked across generations: found=%t err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A stale expected revision is a conflict, never a silent overwrite.
		err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceWorkflowConfigurationProjection(ctx, repositoryFirst, 0)
			return e
		})
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale workflow revision error = %v, want ErrProjectionConflict", err)
		}

		// A record whose key disagrees with its payload is refused rather than
		// stored as a row nobody can trust.
		mismatched := repositoryFirst
		mismatched.Key.Scope = f.team
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.PutWorkflowConfigurationRevision(ctx, mismatched)
		})
		if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
			t.Fatalf("mismatched scope error = %v, want ErrCorruptCanonicalJSON", err)
		}
	})
}
