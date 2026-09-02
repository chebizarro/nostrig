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

func (f teamPolicyFixture) projectCoordinate(t *testing.T, entityType protocol.EntityType, id string) string {
	t.Helper()
	coordinate, err := protocol.ProjectCoordinate(entityType, f.owner, f.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func (f teamPolicyFixture) project(t *testing.T, variant protocol.ProjectVariant, id, previous, team string) protocol.ProjectV1 {
	t.Helper()
	entityType, ok := variant.EntityType()
	if !ok {
		t.Fatalf("variant %q has no entity type", variant)
	}
	return protocol.ProjectV1{
		Schema: protocol.SchemaProjectV1, Variant: variant, ID: id,
		ProjectCoordinate: f.projectCoordinate(t, entityType, id), Repository: f.repository, Team: team,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name: "Project " + id, Owner: f.owner,
		Status: protocol.ProjectStatusInProgress, Health: protocol.ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupDirect},
		RoadmapRank:  100,
	}
}

func (f teamPolicyFixture) projectRecord(t *testing.T, generation string, variant protocol.ProjectVariant, id, eventID, previous, team string, createdAt int64) indexstore.ProjectRecord {
	t.Helper()
	payload := f.project(t, variant, id, previous, team)
	key, err := indexstore.ProjectKeyForCoordinate(payload.ProjectCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
		Key: key, ProjectionGeneration: generation, Project: payload,
		EventID: eventID, Author: f.owner, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f teamPolicyFixture) healthRecord(t *testing.T, generation, coordinate, eventID string, createdAt int64, health protocol.ProjectHealth, parents ...string) indexstore.ProjectHealthRecord {
	t.Helper()
	sorted := indexstore.SortedUniqueStrings(parents)
	record, err := indexstore.CanonicalProjectHealthRecord(indexstore.ProjectHealthRecord{
		Repository: f.repository, ProjectionGeneration: generation, EventID: eventID,
		Project: coordinate, ProjectEventID: strings.Repeat("9", 64), Author: f.owner,
		CreatedAt: createdAt, Health: health, Narrative: "status " + eventID[:4],
		Parents: sorted, PreviousFrontierDigest: protocol.FrontierDigest(sorted),
		Disposition: indexstore.DispositionApplied,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func runProjectContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("project-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "project-generation"
		const other = "other-generation"
		first := strings.Repeat("1", 64)
		second := strings.Repeat("2", 64)

		root := f.projectRecord(t, generation, protocol.ProjectVariantProject, "roadmap", first, "", "", 1_700_000_000)
		successor := f.projectRecord(t, generation, protocol.ProjectVariantProject, "roadmap", second, first, "", 1_700_000_100)
		initiative := f.projectRecord(t, generation, protocol.ProjectVariantInitiative, "north-star", strings.Repeat("3", 64), "", f.team, 1_700_000_200)

		archivedAt := int64(1_700_000_300)
		archivedProject := f.project(t, protocol.ProjectVariantProject, "sunset", "", "")
		archivedProject.ArchivedAt = &archivedAt
		archivedKey, err := indexstore.ProjectKeyForCoordinate(archivedProject.ProjectCoordinate)
		if err != nil {
			t.Fatal(err)
		}
		archived, err := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
			Key: archivedKey, ProjectionGeneration: generation, Project: archivedProject,
			EventID: strings.Repeat("4", 64), Author: f.owner, CreatedAt: 1_700_000_300,
		})
		if err != nil {
			t.Fatal(err)
		}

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
			for _, record := range []indexstore.ProjectRecord{root, successor, initiative, archived} {
				if err := tx.PutProjectRevision(ctx, record); err != nil {
					return err
				}
			}
			// Retaining a revision twice is idempotent: the same bytes are not a
			// second revision.
			if err := tx.PutProjectRevision(ctx, root); err != nil {
				return err
			}
			if _, err := tx.ReplaceProjectProjection(ctx, successor, 0); err != nil {
				return err
			}
			if _, err := tx.ReplaceProjectProjection(ctx, initiative, 0); err != nil {
				return err
			}
			_, err := tx.ReplaceProjectProjection(ctx, archived, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		key, err := indexstore.ProjectKeyForCoordinate(successor.Coordinate)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			current, found, err := tx.Project(ctx, key, generation)
			if err != nil || !found || current.EventID != second || current.RowRevision != 1 {
				t.Fatalf("current=%#v found=%t err=%v", current, found, err)
			}
			// The superseded revision stays readable by exact event ID; that is
			// what keeps a health update's pin verifiable after the project has
			// moved on.
			revision, found, err := tx.ProjectRevision(ctx, f.repository, generation, first)
			if err != nil || !found || revision.Key != key {
				t.Fatalf("revision=%#v found=%t err=%v", revision, found, err)
			}
			revisions, err := tx.ListProjectRevisions(ctx, generation, indexstore.ProjectQuery{
				Repository: f.repository, Coordinate: successor.Coordinate, IncludeArchived: true,
			})
			if err != nil || len(revisions) != 2 || revisions[0].EventID != first || revisions[1].EventID != second {
				t.Fatalf("revisions=%#v err=%v", revisions, err)
			}
			// Archived projects are excluded by default and admitted explicitly.
			live, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{Repository: f.repository})
			if err != nil || len(live) != 2 {
				t.Fatalf("live projects=%#v err=%v", live, err)
			}
			all, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{Repository: f.repository, IncludeArchived: true})
			if err != nil || len(all) != 3 {
				t.Fatalf("all projects=%#v err=%v", all, err)
			}
			byVariant, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{
				Repository: f.repository, Variant: protocol.ProjectVariantInitiative,
			})
			if err != nil || len(byVariant) != 1 || byVariant[0].Coordinate != initiative.Coordinate {
				t.Fatalf("initiatives=%#v err=%v", byVariant, err)
			}
			byTeam, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{Repository: f.repository, Team: f.team})
			if err != nil || len(byTeam) != 1 || byTeam[0].Project.Team != f.team {
				t.Fatalf("team projects=%#v err=%v", byTeam, err)
			}

			// Generations are isolated: another generation sees nothing.
			if _, found, err := tx.Project(ctx, key, other); err != nil || found {
				t.Fatalf("project leaked across generations: found=%t err=%v", found, err)
			}
			if _, found, err := tx.ProjectRevision(ctx, f.repository, other, first); err != nil || found {
				t.Fatalf("revision leaked across generations: found=%t err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A stale expected revision is a conflict, never a silent overwrite.
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceProjectProjection(ctx, root, 0)
			return e
		})
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale project revision error = %v, want ErrProjectionConflict", err)
		}

		// A record whose key disagrees with its payload is refused rather than
		// stored as a row nobody can trust.
		mismatched := root
		mismatched.Key.ID = "other"
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.PutProjectRevision(ctx, mismatched)
		})
		if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
			t.Fatalf("mismatched project key error = %v, want ErrCorruptCanonicalJSON", err)
		}
	})

	t.Run("project-health-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		const generation = "health-generation"
		const other = "other-generation"
		coordinate := f.projectCoordinate(t, protocol.EntityProject, "roadmap")
		first := strings.Repeat("1", 64)
		second := strings.Repeat("2", 64)

		one := f.healthRecord(t, generation, coordinate, first, 1_700_000_000, protocol.ProjectHealthOnTrack)
		two := f.healthRecord(t, generation, coordinate, second, 1_700_000_100, protocol.ProjectHealthAtRisk, first)
		projection, err := indexstore.CanonicalProjectHealthProjectionRecord(indexstore.ProjectHealthProjectionRecord{
			Key:                  indexstore.ProjectHealthKey{Repository: f.repository, Project: coordinate},
			ProjectionGeneration: generation,
			Seed:                 protocol.ProjectHealthOnTrack, Health: protocol.ProjectHealthAtRisk,
			CurrentEventID: second, Frontier: []string{second},
			AppliedEventIDs: []string{first, second}, History: []string{first, second},
		})
		if err != nil {
			t.Fatal(err)
		}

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
			for _, record := range []indexstore.ProjectHealthRecord{one, two, one} {
				if err := tx.PutProjectHealthUpdate(ctx, record); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceProjectHealthProjection(ctx, projection, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		healthKey := indexstore.ProjectHealthKey{Repository: f.repository, Project: coordinate}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			current, found, err := tx.ProjectHealth(ctx, healthKey, generation)
			if err != nil || !found || current.Health != protocol.ProjectHealthAtRisk || current.RowRevision != 1 {
				t.Fatalf("health=%#v found=%t err=%v", current, found, err)
			}
			if current.FrontierDigest != protocol.FrontierDigest([]string{second}) {
				t.Fatalf("frontier digest = %s", current.FrontierDigest)
			}
			updates, err := tx.ListProjectHealthUpdates(ctx, generation, indexstore.ProjectHealthQuery{
				Repository: f.repository, Project: coordinate,
			})
			// Repeating one update is idempotent: two rows would be two entries
			// in a history that only ever saw one signed statement.
			if err != nil || len(updates) != 2 || updates[0].EventID != first || updates[1].EventID != second {
				t.Fatalf("updates=%#v err=%v", updates, err)
			}
			if _, found, err := tx.ProjectHealth(ctx, healthKey, other); err != nil || found {
				t.Fatalf("health leaked across generations: found=%t err=%v", found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceProjectHealthProjection(ctx, projection, 0)
			return e
		})
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale health revision error = %v, want ErrProjectionConflict", err)
		}

		// A history that does not cover the applied set is a projection nobody
		// could order, so it is refused rather than stored.
		broken := projection
		broken.History = []string{first}
		err = store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceProjectHealthProjection(ctx, broken, 1)
			return e
		})
		if !errors.Is(err, indexstore.ErrCorruptCanonicalJSON) {
			t.Fatalf("broken history error = %v, want ErrCorruptCanonicalJSON", err)
		}
	})
}
