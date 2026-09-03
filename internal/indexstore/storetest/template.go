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

func (f teamPolicyFixture) template(team, previous, templateID string, recurring bool) protocol.TemplateV1 {
	payload := protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository, Team: team,
		TemplateID: templateID, Variant: protocol.TemplateVariantIssue,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name:  "Weekly report",
		Issue: &protocol.TemplateIssueV1{TitlePattern: "Weekly report"},
	}
	if recurring {
		count := int32(5)
		payload.Issue.TitlePattern = "Daily report ${occurrence.date}"
		payload.Issue.Recurrence = &protocol.RecurrenceScheduleV1{
			Enabled: true, Frequency: protocol.RecurrenceDaily, Interval: 1,
			StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC",
			Count: &count, Missed: protocol.RecurrenceMissedCatchUp,
		}
	}
	return payload
}

func (f teamPolicyFixture) templateRecord(t *testing.T, generation, team, templateID, eventID, previous string, createdAt int64, recurring bool) indexstore.TemplateRecord {
	t.Helper()
	payload := f.template(team, previous, templateID, recurring)
	scope, err := payload.Scope()
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTemplateRecord(indexstore.TemplateRecord{
		Key:      indexstore.TemplateKey{Repository: f.repository, Scope: scope, TemplateID: templateID},
		Template: payload, ProjectionGeneration: generation, EventID: eventID,
		Author: f.owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func runTemplateContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("template-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "template-generation"
		const other = "other-generation"
		first := strings.Repeat("1", 64)
		second := strings.Repeat("2", 64)

		repositoryFirst := f.templateRecord(t, generation, "", "weekly-report", first, "", 1_700_000_000, false)
		repositorySecond := f.templateRecord(t, generation, "", "weekly-report", second, first, 1_700_000_100, false)
		teamRecord := f.templateRecord(t, generation, f.team, "weekly-report", strings.Repeat("3", 64), "", 1_700_000_200, false)
		recurring := f.templateRecord(t, generation, "", "daily-report", strings.Repeat("4", 64), "", 1_700_000_300, true)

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
			for _, record := range []indexstore.TemplateRecord{repositoryFirst, repositorySecond, teamRecord, recurring} {
				if err := tx.PutTemplateRevision(ctx, record); err != nil {
					return err
				}
			}
			// Retaining a revision twice is idempotent: the same bytes are not a
			// second revision.
			if err := tx.PutTemplateRevision(ctx, repositoryFirst); err != nil {
				return err
			}
			if _, err := tx.ReplaceTemplateProjection(ctx, repositorySecond, 0); err != nil {
				return err
			}
			if _, err := tx.ReplaceTemplateProjection(ctx, teamRecord, 0); err != nil {
				return err
			}
			_, err := tx.ReplaceTemplateProjection(ctx, recurring, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			key := indexstore.TemplateKey{Repository: f.repository, Scope: f.repository, TemplateID: "weekly-report"}
			current, found, err := tx.Template(ctx, key, generation)
			if err != nil || !found || current.EventID != second || current.RowRevision != 1 {
				t.Fatalf("current=%#v found=%t err=%v", current, found, err)
			}
			// The superseded revision is still readable by exact event ID. That
			// is what keeps a task's provenance and an intake form pin
			// verifiable after the template has moved on.
			revision, found, err := tx.TemplateRevision(ctx, f.repository, generation, first)
			if err != nil || !found || revision.Key.TemplateID != "weekly-report" {
				t.Fatalf("revision=%#v found=%t err=%v", revision, found, err)
			}
			revisions, err := tx.ListTemplateRevisions(ctx, generation, indexstore.TemplateQuery{
				Repository: f.repository, Scope: f.repository, TemplateID: "weekly-report",
			})
			if err != nil || len(revisions) != 2 || revisions[0].EventID != first || revisions[1].EventID != second {
				t.Fatalf("revisions=%#v err=%v", revisions, err)
			}
			all, err := tx.ListTemplates(ctx, generation, indexstore.TemplateQuery{Repository: f.repository})
			if err != nil || len(all) != 3 {
				t.Fatalf("templates=%#v err=%v", all, err)
			}
			byTeam, err := tx.ListTemplates(ctx, generation, indexstore.TemplateQuery{Repository: f.repository, Team: f.team})
			if err != nil || len(byTeam) != 1 || byTeam[0].Key.Scope != f.team {
				t.Fatalf("team templates=%#v err=%v", byTeam, err)
			}
			// A recurrence runner selects candidates from an indexed column
			// rather than by decoding every row.
			recurringRows, err := tx.ListTemplates(ctx, generation, indexstore.TemplateQuery{Repository: f.repository, Recurring: true})
			if err != nil || len(recurringRows) != 1 || recurringRows[0].Key.TemplateID != "daily-report" {
				t.Fatalf("recurring templates=%#v err=%v", recurringRows, err)
			}
			byVariant, err := tx.ListTemplates(ctx, generation, indexstore.TemplateQuery{
				Repository: f.repository, Variant: protocol.TemplateVariantIntakeForm,
			})
			if err != nil || len(byVariant) != 0 {
				t.Fatalf("variant filter=%#v err=%v", byVariant, err)
			}

			// Generations are isolated: another generation sees nothing.
			if _, found, err := tx.Template(ctx, key, other); err != nil || found {
				t.Fatalf("template leaked across generations: found=%t err=%v", found, err)
			}
			if _, found, err := tx.TemplateRevision(ctx, f.repository, other, first); err != nil || found {
				t.Fatalf("revision leaked across generations: found=%t err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A stale expected revision is a conflict, never a silent overwrite.
		err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceTemplateProjection(ctx, repositoryFirst, 0)
			return e
		})
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale template revision error = %v, want ErrProjectionConflict", err)
		}

		// A record whose key disagrees with its payload is refused rather than
		// stored as a row nobody can trust.
		mismatched := repositoryFirst
		mismatched.Key.TemplateID = "somebody-else"
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.PutTemplateRevision(ctx, mismatched)
		})
		if err == nil {
			t.Fatal("a template whose key disagrees with its payload was stored")
		}
	})
}
