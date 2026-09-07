package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// DeepVerifySchema versions the verification report.
const DeepVerifySchema = "manifest.index-deep-verification.v1"

// ProjectionDrift is one named projection whose independently recomputed value
// disagrees with what the index currently serves.
//
// Expected is what the retained events say; Actual is what the index holds.
// They are named that way round on purpose: the signed corpus is the authority
// and the projection is disposable, so the corpus never "differs from" the
// index -- the index differs from the corpus.
type ProjectionDrift struct {
	// Family is the projection family, e.g. "task", "saved-view".
	Family string `json:"family"`
	// Key identifies the record inside its family.
	Key string `json:"key"`
	// Expected and Actual are the compared digests or canonical renderings.
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
	// Detail explains the disagreement in one sentence.
	Detail string `json:"detail,omitempty"`
}

// DeepVerificationReport is the outcome of one independent recomputation.
type DeepVerificationReport struct {
	Schema           string    `json:"schema"`
	Repository       string    `json:"repository"`
	ActiveGeneration string    `json:"active_generation"`
	ShadowGeneration string    `json:"shadow_generation"`
	InputSetDigest   string    `json:"input_set_digest"`
	EventCount       int       `json:"event_count"`
	TaskCount        int       `json:"task_count"`
	MemoryCount      int       `json:"memory_count"`
	StartedAt        time.Time `json:"started_at"`
	CompletedAt      time.Time `json:"completed_at"`
	// Drift is empty when the index agrees with the corpus.
	Drift []ProjectionDrift `json:"drift"`
	// FamiliesCompared names what this verification actually covered, so a
	// clean report states its own scope rather than implying it checked
	// everything.
	FamiliesCompared []string `json:"families_compared"`
}

// Clean reports whether the index matched the corpus.
func (r DeepVerificationReport) Clean() bool { return len(r.Drift) == 0 }

// VerifyRepository independently recomputes every projection from retained
// events and reports where the served index disagrees.
//
// It is a real rebuild into a throwaway "shadow" generation, not a cheaper
// approximation. A verification that used a different fold from the one that
// built the index could only ever prove the two folds agree, which is not the
// question; the question is whether the rows being served are the rows this
// corpus produces. So it runs the same buildGeneration the rebuild runs, and
// discards the result.
//
// It never activates. The shadow generation is marked failed and reset before
// returning, so a verification leaves the index exactly as it found it -- including
// when it finds drift, because deciding what to do about drift is the
// operator's, not the verifier's.
//
// It is expensive by construction, which is why the CLI spends an abuse budget
// token before calling it.
func (i *Indexer) VerifyRepository(ctx context.Context, repository string) (report DeepVerificationReport, err error) {
	if i == nil || i.store == nil {
		return DeepVerificationReport{}, fmt.Errorf("indexer is not initialized")
	}
	if repository == "" {
		return DeepVerificationReport{}, fmt.Errorf("repository is required")
	}
	err = containFold(repository, func() error {
		var foldErr error
		report, foldErr = i.verifyRepository(ctx, repository)
		return foldErr
	})
	return report, err
}

func (i *Indexer) verifyRepository(ctx context.Context, repository string) (DeepVerificationReport, error) {
	started := time.Now().UTC()
	report := DeepVerificationReport{
		Schema: DeepVerifySchema, Repository: repository, StartedAt: started,
		Drift: []ProjectionDrift{}, FamiliesCompared: deepVerifyFamilies(),
	}
	active, err := i.ensureActiveGeneration(ctx, repository)
	if err != nil {
		return report, err
	}
	report.ActiveGeneration = active

	// The gate is held for the whole verification so the active generation
	// cannot be swapped underneath the comparison. A verification that raced a
	// rebuild would report drift that was really just a generation change.
	gate := i.repositoryGate(repository)
	gate.Lock()
	defer gate.Unlock()

	corpus, err := i.loadRebuildCorpus(ctx, repository)
	if err != nil {
		return report, err
	}
	report.InputSetDigest = corpus.digest
	report.EventCount = corpus.eventCount
	report.TaskCount = len(corpus.keys)
	report.MemoryCount = len(corpus.memoryKeys)

	shadow := fmt.Sprintf("verify-%s-%d", corpus.digest[:12], time.Now().UTC().UnixNano())
	report.ShadowGeneration = shadow
	record := indexstore.GenerationRecord{
		Repository: repository, GenerationID: shadow, Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: corpus.digest, StartedAt: started,
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.CreateGeneration(ctx, record) }); err != nil {
		return report, err
	}
	// The shadow generation is discarded on every path out of here, including
	// the error paths: a verification must not leave a half-built generation
	// behind for a later rebuild comparison to trip over.
	defer i.discardShadowGeneration(ctx, repository, shadow)

	if _, err := i.buildGeneration(ctx, shadow, indexstore.RebuildFullHistory, corpus); err != nil {
		return report, err
	}

	drift, err := i.compareForDrift(ctx, repository, active, shadow, corpus)
	if err != nil {
		return report, err
	}
	report.Drift = drift
	report.CompletedAt = time.Now().UTC()
	return report, nil
}

// discardShadowGeneration removes the throwaway generation. Failures are
// swallowed deliberately: the verification's answer is already computed, and a
// cleanup error must not be reported as drift.
func (i *Indexer) discardShadowGeneration(ctx context.Context, repository, shadow string) {
	_ = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.ResetGeneration(ctx, repository, shadow); err != nil {
			return err
		}
		return tx.MarkGenerationFailed(ctx, repository, shadow, "discarded after deep verification")
	})
}

// deepVerifyFamilies is the scope a clean report claims.
//
// It is the set the repository projection snapshot carries plus the intake
// fold, because those are what can be compared record by record from one read.
// Families outside it -- sla policy, routing rules, customer directory,
// conversation links, notification state, abuse budget -- are singleton
// owner-signed documents that the snapshot does not join; they are re-derived
// by the same buildGeneration this verification runs, but a mismatch in them is
// not currently reported per record. That is a stated limit rather than a
// silent one, and DeepVerifyUncoveredFamilies names them.
func deepVerifyFamilies() []string {
	return []string{
		"app-registration", "cycle", "dashboard", "dependency", "formula", "gate",
		"intake", "memory", "molecule-run", "organization", "project", "project-health",
		"role-grant", "saved-view", "task", "team", "team-security", "view-user-intent",
	}
}

// DeepVerifyUncoveredFamilies names the projection families a deep verification
// rebuilds but does not compare record by record.
func DeepVerifyUncoveredFamilies() []string {
	return []string{
		"abuse-budget", "conversation", "customer", "identity-authority", "identity-binding",
		"inbox-state", "notification-item", "notification-preferences", "routing-rules",
		"sla-policy", "template", "workflow-configuration",
	}
}

// compareForDrift diffs the active generation against the shadow one.
func (i *Indexer) compareForDrift(ctx context.Context, repository, active, shadow string, corpus rebuildCorpus) ([]ProjectionDrift, error) {
	drift := make([]ProjectionDrift, 0)

	// The compared key set is the UNION of what the corpus produces and what the
	// index currently serves.
	//
	// Using the corpus keys alone would make an ORPHAN row -- a projection the
	// index serves for a task the corpus does not produce -- invisible, because
	// nothing would ever look it up. That is the exact drift class this command
	// exists for, so the served side contributes keys too.
	keys, err := i.unionTaskKeys(ctx, repository, active, corpus.keys)
	if err != nil {
		return nil, err
	}

	// Tasks are compared with a TOLERANT read of the served side.
	//
	// compareGenerations is the activation-blocking comparison, where a row that
	// cannot be read canonically is correctly a fatal error. Here it is the
	// answer: an operator running a verification wants "the served row for task
	// X is unreadable" reported as the most severe drift there is, not an opaque
	// failure that tells them nothing about which row.
	for _, key := range keys {
		comparison, readErr := i.tolerantTaskComparison(ctx, key, active, shadow)
		if readErr != nil {
			drift = append(drift, ProjectionDrift{
				Family: "task", Key: key.TaskID, Expected: "(recomputable)", Actual: "(unreadable)",
				Detail: "the served task projection could not be read as canonical: " + readErr.Error(),
			})
			continue
		}
		if comparison.Equivalent {
			continue
		}
		drift = append(drift, ProjectionDrift{
			Family: "task", Key: key.TaskID,
			Expected: comparison.Staging.ProjectionRevision, Actual: comparison.Active.ProjectionRevision,
			Detail: describeTaskDrift(comparison),
		})
	}
	memories, err := i.compareMemoryGenerations(ctx, repository, active, shadow, corpus.memoryKeys)
	if err != nil {
		return nil, err
	}
	for _, comparison := range memories {
		if comparison.Equivalent {
			continue
		}
		drift = append(drift, ProjectionDrift{
			Family: "memory", Key: comparison.Memory.MemoryID,
			Expected: comparison.Staging.ProjectionDigest, Actual: comparison.Active.ProjectionDigest,
			Detail: "recomputed memory projection differs from the served one",
		})
	}
	intakes, err := i.compareIntakeGenerations(ctx, repository, active, shadow)
	if err != nil {
		return nil, err
	}
	for _, comparison := range intakes {
		if comparison.Equivalent {
			continue
		}
		drift = append(drift, ProjectionDrift{
			Family: "intake", Key: comparison.Coordinate,
			Expected: comparison.Staging.ProjectionDigest, Actual: comparison.Active.ProjectionDigest,
			Detail: "recomputed intake disposition differs from the served one",
		})
	}

	// Then the whole repository snapshot, which catches the families that have
	// no dedicated comparison: a rebuild that re-derived every task correctly
	// and lost a saved view has still drifted.
	snapshotDrift, err := i.compareSnapshots(ctx, repository, active, shadow)
	if err != nil {
		return nil, err
	}
	drift = append(drift, snapshotDrift...)

	sort.Slice(drift, func(a, b int) bool {
		if drift[a].Family != drift[b].Family {
			return drift[a].Family < drift[b].Family
		}
		return drift[a].Key < drift[b].Key
	})
	return drift, nil
}

// unionTaskKeys returns every task key either side holds.
//
// The served side is read through the repository snapshot, which is refused
// wholesale if any row is non-canonical. That refusal is not fatal here: the
// snapshot comparison reports it separately, and the corpus keys still give a
// complete comparison of everything the corpus produces.
func (i *Indexer) unionTaskKeys(ctx context.Context, repository, active string, corpusKeys []indexstore.TaskKey) ([]indexstore.TaskKey, error) {
	seen := make(map[string]struct{}, len(corpusKeys))
	keys := make([]indexstore.TaskKey, 0, len(corpusKeys))
	for _, key := range corpusKeys {
		if _, duplicate := seen[key.TaskID]; duplicate {
			continue
		}
		seen[key.TaskID] = struct{}{}
		keys = append(keys, key)
	}
	var snapshot indexstore.RepositoryProjectionSnapshot
	var snapshotErr error
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		snapshot, snapshotErr = tx.RepositoryProjectionSnapshot(ctx, repository, active)
		return nil
	}); err != nil {
		return nil, err
	}
	if snapshotErr == nil {
		for _, task := range snapshot.Tasks {
			if _, duplicate := seen[task.Key.TaskID]; duplicate {
				continue
			}
			seen[task.Key.TaskID] = struct{}{}
			keys = append(keys, task.Key)
		}
	}
	sort.Slice(keys, func(a, b int) bool { return keys[a].TaskID < keys[b].TaskID })
	return keys, nil
}

// tolerantTaskComparison reads one task from both generations, returning an
// error only when the SERVED side is unreadable. The recomputed side must be
// readable: it was just built by this process, so a failure there is a bug in
// the verification rather than a finding about the index.
func (i *Indexer) tolerantTaskComparison(ctx context.Context, key indexstore.TaskKey, active, shadow string) (TaskRebuildComparison, error) {
	var activeRecord, shadowRecord indexstore.TaskRecord
	var activeFound, shadowFound bool
	var activeErr error
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		activeRecord, activeFound, activeErr = tx.Task(ctx, key, active)
		var err error
		shadowRecord, shadowFound, err = tx.Task(ctx, key, shadow)
		return err
	}); err != nil {
		// A View that failed for a reason other than the served row is not a
		// finding about the index; only the served row's own error is.
		if activeErr != nil {
			return TaskRebuildComparison{}, activeErr
		}
		return TaskRebuildComparison{}, err
	}
	if activeErr != nil {
		return TaskRebuildComparison{}, activeErr
	}
	return compareTaskProjection(key, activeRecord, activeFound, shadowRecord, shadowFound), nil
}

func describeTaskDrift(comparison TaskRebuildComparison) string {
	switch {
	case !comparison.Active.Present:
		return "the served index holds no projection for a task the corpus produces"
	case !comparison.Staging.Present:
		return "the served index holds a projection for a task the corpus does not produce"
	case comparison.Active.SnapshotDigest != comparison.Staging.SnapshotDigest:
		return "recomputed task checkpoint differs from the served one"
	case comparison.Active.FrontierDigest != comparison.Staging.FrontierDigest:
		return "recomputed causal frontier differs from the served one"
	case comparison.Active.ConflictsDigest != comparison.Staging.ConflictsDigest:
		return "recomputed conflict set differs from the served one"
	case comparison.Active.DependenciesDigest != comparison.Staging.DependenciesDigest:
		return "recomputed dependency edges differ from the served ones"
	case comparison.Active.CommentsDigest != comparison.Staging.CommentsDigest:
		return "recomputed comments differ from the served ones"
	case comparison.Active.Completeness != comparison.Staging.Completeness:
		return "recomputed completeness qualification differs from the served one"
	default:
		return "recomputed task projection differs from the served one"
	}
}

// compareSnapshots diffs the two generations' repository projection snapshots
// family by family, after removing the metadata that is expected to differ.
func (i *Indexer) compareSnapshots(ctx context.Context, repository, active, shadow string) ([]ProjectionDrift, error) {
	var activeSnapshot, shadowSnapshot indexstore.RepositoryProjectionSnapshot
	var activeErr error
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		// The served snapshot is read tolerantly for the same reason a task is:
		// one unreadable row anywhere in the repository must be reported against
		// the repository, not raised as an unexplained verification failure.
		activeSnapshot, activeErr = tx.RepositoryProjectionSnapshot(ctx, repository, active)
		var err error
		shadowSnapshot, err = tx.RepositoryProjectionSnapshot(ctx, repository, shadow)
		return err
	}); err != nil && activeErr == nil {
		return nil, err
	}
	if activeErr != nil {
		return []ProjectionDrift{{
			Family: "repository-snapshot", Key: repository,
			Expected: "(recomputable)", Actual: "(unreadable)",
			Detail: "the served projection snapshot could not be read as canonical: " + activeErr.Error(),
		}}, nil
	}
	activeFamilies, err := snapshotFamilies(activeSnapshot)
	if err != nil {
		return nil, err
	}
	shadowFamilies, err := snapshotFamilies(shadowSnapshot)
	if err != nil {
		return nil, err
	}

	drift := make([]ProjectionDrift, 0)
	names := make([]string, 0, len(shadowFamilies))
	for name := range shadowFamilies {
		names = append(names, name)
	}
	for name := range activeFamilies {
		if _, ok := shadowFamilies[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		// Tasks, memories and intakes already have per-record comparisons above;
		// re-reporting them here would double-count one disagreement.
		if name == "task" || name == "memory" {
			continue
		}
		expected, actual := shadowFamilies[name], activeFamilies[name]
		if bytes.Equal(expected, actual) {
			continue
		}
		drift = append(drift, ProjectionDrift{
			Family: name, Key: "(family)",
			Expected: indexstore.DigestBytes(expected), Actual: indexstore.DigestBytes(actual),
			Detail: fmt.Sprintf("recomputed %s projections differ from the served ones", name),
		})
	}
	return drift, nil
}

// snapshotFamilies renders each family of a projection snapshot as canonical
// bytes with generation-scoped metadata removed.
//
// The removed fields are exactly the ones that identify WHICH generation built
// a row rather than WHAT the row says: a shadow generation necessarily has a
// different identifier and its own row revisions, and comparing those would
// report drift on every verification.
func snapshotFamilies(snapshot indexstore.RepositoryProjectionSnapshot) (map[string][]byte, error) {
	families := map[string]any{
		"formula": snapshot.Formulas, "molecule-run": snapshot.MoleculeRuns,
		"gate": snapshot.GateStates, "dependency": snapshot.Dependencies,
		"organization": snapshot.Organizations, "team": snapshot.Teams,
		"role-grant": snapshot.RoleGrants, "team-security": snapshot.TeamSecurity,
		"project": snapshot.Projects, "project-health": snapshot.ProjectHealth,
		"cycle": snapshot.Cycles, "saved-view": snapshot.SavedViews,
		"view-user-intent": snapshot.ViewUserIntents, "dashboard": snapshot.Dashboards,
		"app-registration": snapshot.AppRegistrations,
	}
	rendered := make(map[string][]byte, len(families))
	for name, value := range families {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		canonical, err := indexstore.StripGenerationScopedFields(raw)
		if err != nil {
			return nil, err
		}
		rendered[name] = canonical
	}
	return rendered, nil
}
