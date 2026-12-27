// Package bdfixture builds deterministic on-disk Manifest indexes for tests.
//
// It exists so the `bd` compatibility tests in cmd/bd and the workflow
// corpus under test/compat/beads can seed the same read evidence without
// duplicating operation-construction code. The package is test support only:
// it constructs real protocol operations and ingests them through the real
// indexer, materializer, and index store, so the evidence a test reads is
// evidence the production projection produced.
//
// Two boundaries are deliberate:
//
//   - It never writes .beads/issues.jsonl or any other Beads projection. The
//     compatibility shell must discover Manifest configuration, never a local
//     Beads file.
//   - It owns no command behavior. It builds evidence; assertions about what a
//     command does with that evidence live in the test that seeded it.
package bdfixture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// DefaultRepository is the synthetic repository coordinate every seeded index
// uses unless a spec overrides it. The pubkey is not a real identity.
const DefaultRepository = "30617:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + ":bd-tests"

// Defaults for the evidence coordinates. They are fixed rather than generated
// so two independently seeded indexes differ only where the seed differs.
const (
	DefaultRelay               = "wss://relay.example"
	DefaultFilterDigest        = "bd-read"
	DefaultScanGeneration      = "bd-read"
	DefaultMaterializerVersion = "bd-read-test"
	DefaultProtocolVersion     = "3"
)

// TaskSeed is one task's full operation chain: a title, a lifecycle
// transition, an optional priority, zero or more aliases, and an optional
// certified display alias.
type TaskSeed struct {
	// ID is the canonical task identifier.
	ID string
	// Title is the task title set by the first operation.
	Title string
	// Description, when set, is written after the lifecycle transition.
	Description string
	// Status is the repository-defined workflow status, e.g. "in_progress".
	Status string
	// Category is the lifecycle category the status belongs to.
	Category protocol.StatusCategory
	// IssueType and ParentID set the existing scalar hierarchy fields.
	IssueType, ParentID string
	// Priority, when non-nil, is written as the task's priority field.
	Priority *int32
	// Labels are added as set members in the order given.
	Labels []string
	// Aliases are added as set members in the order given. An alias shared by
	// two tasks and certified by neither must resolve ambiguously.
	Aliases []string
	// DisplayAlias, when set, is certified as the presentation identifier.
	DisplayAlias string
	// Base is the created_at of the first operation. Subsequent operations in
	// the chain are placed at deterministic offsets from it, so two tasks must
	// not share a base.
	Base int64
}

// DependencySeed is one dependency edge added to its source task's chain.
type DependencySeed struct {
	EdgeID string
	Source string
	Target string
	// Type is the dependency relation, e.g. "blocks".
	Type string
	// GateMode is optional and defaults to the policy's own default.
	GateMode string
	// CreatedAt is the operation's created_at.
	CreatedAt int64
}

// CommentSeed is one comment or note appended to a task.
type CommentSeed struct {
	TaskID string
	Body   string
	// Mode selects comment or note; empty means comment.
	Mode protocol.CommentMode
	// CreatedAt is the operation's created_at.
	CreatedAt int64
}

// MemorySeed is one durable memory append. The memory ID is derived from the
// canonical identity rather than supplied, because the protocol rejects any
// other value.
type MemorySeed struct {
	Key   string
	Title string
	Body  string
	// Scope defaults to repository.
	Scope protocol.MemoryScope
	// ScopeRef defaults to the repository coordinate for repository scope and
	// must be supplied for agent and team scope.
	ScopeRef string
	Tags     []string
	// CreatedAt is the operation's created_at.
	CreatedAt int64
}

// SeedSpec is the complete, declarative description of one index. Every field
// that could vary between runs is fixed here, so a seeded index is a pure
// function of its spec.
type SeedSpec struct {
	// Repository defaults to DefaultRepository.
	Repository string
	// Relay, FilterDigest, ScanGeneration, MaterializerVersion, and
	// ProtocolVersion default to the Default* constants.
	Relay               string
	FilterDigest        string
	ScanGeneration      string
	MaterializerVersion string
	ProtocolVersion     string

	// Capabilities are the authority capabilities granted to every seeded
	// operation. SharedSeedSpec grants mutation and coordination, because
	// display-alias certification requires coordination authority and a fixture
	// that cannot certify exercises the alias-fallback path instead of the
	// certification it claims to seed.
	//
	// A caller that wants to observe an unprivileged projection sets this to
	// mutation only; the refused operation is then reported in Fixture.Rejected
	// rather than silently materialized.
	Capabilities []materializer.AuthorityCapability

	// Complete records proven coverage for the seeded range. Without it a read
	// is legitimately unproven and the compatibility shell must qualify or
	// withhold it.
	Complete bool
	// Reversed ingests the built events in reverse order. Materialized output
	// must not depend on it.
	Reversed bool

	// ReceivedAt is the ingestion timestamp stamped on every envelope.
	ReceivedAt time.Time
	// ObservedAt is the coverage observation timestamp.
	ObservedAt time.Time
	// LowerBound and UpperBound are the proven coverage window.
	LowerBound int64
	UpperBound int64

	Tasks        []TaskSeed
	Dependencies []DependencySeed
	Comments     []CommentSeed
	Memories     []MemorySeed
}

// TaskEvidence is the canonical identity a seeded task ended up with, so an
// assertion can name a task without re-deriving event identifiers.
type TaskEvidence struct {
	CanonicalID  string
	DisplayAlias string
	Aliases      []string
	// EventIDs are the task's operation event IDs in construction order.
	EventIDs []string
	// HeadEventID is the last operation in the task's chain, which is the
	// revision a follow-on operation must parent onto.
	HeadEventID string
}

// RejectedOperation is one seeded operation the projection refused. Refusal is
// reported rather than fatal, because a fixture may deliberately seed an
// operation whose authority is not granted.
type RejectedOperation struct {
	EventID string
	Status  indexer.IngestStatus
	Reason  indexstore.ReasonCode
}

// Fixture is one seeded index plus everything a caller needs to read it.
type Fixture struct {
	// IndexPath is the SQLite index file.
	IndexPath string
	// Repository is the repository coordinate the index was seeded for.
	Repository string
	// Env is the environment a bd or manifest invocation needs to find the
	// index. It contains no secrets.
	Env map[string]string
	// Tasks maps canonical task ID to its evidence.
	Tasks map[string]TaskEvidence
	// MemoryIDs maps a seeded memory's normalized key to its canonical ID.
	MemoryIDs map[string]string
	// Rejected lists operations the projection refused, in ingestion order. A
	// caller that requires every operation to land asserts it is empty.
	Rejected []RejectedOperation
}

// RejectionError reports refused operations for a caller that requires every
// seeded operation to have materialized.
func (f Fixture) RejectionError() error {
	if len(f.Rejected) == 0 {
		return nil
	}
	parts := make([]string, 0, len(f.Rejected))
	for _, rejected := range f.Rejected {
		parts = append(parts, fmt.Sprintf("%s (%s: %s)", rejected.EventID, rejected.Status, rejected.Reason))
	}
	return fmt.Errorf("bdfixture: %d seeded operations were refused: %s",
		len(f.Rejected), strings.Join(parts, ", "))
}

// Task returns the evidence for one canonical task ID.
func (f Fixture) Task(id string) (TaskEvidence, bool) {
	evidence, ok := f.Tasks[id]
	return evidence, ok
}

// SharedSeedSpec is the canonical compatibility fixture: one task with a
// certified display alias and a hierarchical alias, one closed task, and one
// pair sharing an uncertified alias that must therefore resolve ambiguously.
//
// It is shared so the cmd/bd unit tests and the workflow corpus certify the
// same evidence, and so a change to the fixture is a single visible edit.
func SharedSeedSpec(complete bool) SeedSpec {
	return SeedSpec{
		Complete: complete,
		// task-alpha certifies bd-a3f8 as its permanent display alias, which is
		// a coordinated operation. Without coordination authority that one
		// operation is refused and the fixture silently exercises alias
		// fallback, so the grant is part of the shared spec rather than
		// something each caller remembers to add.
		Capabilities: []materializer.AuthorityCapability{
			materializer.CapabilityMutation, materializer.CapabilityCoordination,
		},
		Tasks: []TaskSeed{
			{
				ID: "task-alpha", Title: "Alpha task", Status: "open",
				Category: protocol.StatusUnstarted, Base: 100,
				Aliases: []string{"bd-a3f8", "bd-a3f8.1.1"}, DisplayAlias: "bd-a3f8",
				Priority: Int32(1),
			},
			{
				ID: "task-beta", Title: "Beta task", Status: "closed",
				Category: protocol.StatusCompleted, Base: 200, Priority: Int32(3),
			},
			{
				ID: "task-gamma", Title: "Gamma task", Status: "open",
				Category: protocol.StatusBacklog, Base: 300, Aliases: []string{"bd-dupe"},
			},
			{
				ID: "task-delta", Title: "Delta task", Status: "in_progress",
				Category: protocol.StatusStarted, Base: 400, Aliases: []string{"bd-dupe"},
			},
		},
	}
}

// Int32 returns a pointer to v, for the optional priority field.
func Int32(v int32) *int32 { return &v }

// Seed builds the index described by spec at path and returns the fixture.
//
// Every operation is a real signed protocol operation ingested through the
// real indexer, so the resulting projection is the one production code would
// produce for the same history.
func Seed(ctx context.Context, path string, spec SeedSpec) (Fixture, error) {
	spec = spec.withDefaults()
	if err := spec.validate(); err != nil {
		return Fixture{}, err
	}

	builder := &builder{
		spec: spec, heads: map[string]string{},
		evidence: map[string]TaskEvidence{}, memories: map[string]string{},
	}
	if err := builder.build(); err != nil {
		return Fixture{}, err
	}

	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		return Fixture{}, fmt.Errorf("open index %s: %w", path, err)
	}
	defer func() { _ = store.Close() }()

	idx, err := indexer.New(store, authorizer{capabilities: spec.Capabilities}, nil, indexer.Options{
		Materializer: materializer.Config{
			ProtocolVersion:     spec.ProtocolVersion,
			MaterializerVersion: spec.MaterializerVersion,
		},
	})
	if err != nil {
		return Fixture{}, fmt.Errorf("build indexer: %w", err)
	}

	var rejected []RejectedOperation
	events := builder.events
	if spec.Reversed {
		for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
			events[left], events[right] = events[right], events[left]
		}
	}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			return Fixture{}, fmt.Errorf("encode event %s: %w", event.ID.Hex(), err)
		}
		result, err := idx.Ingest(ctx, indexer.SourceEnvelope{
			Relay: spec.Relay, Event: event, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: indexstore.RelayStreamOperations,
			FilterDigest: spec.FilterDigest, ScanGeneration: spec.ScanGeneration,
			ReceivedAt: spec.ReceivedAt,
		})
		if err != nil {
			return Fixture{}, fmt.Errorf("ingest %s: %w", event.ID.Hex(), err)
		}
		// A silently dropped operation would let a test pass for the wrong
		// reason, so refusal is recorded rather than discarded. Reversed
		// ingestion legitimately parks operations on missing parents, so only
		// terminal outcomes count as rejections.
		switch result.Status {
		case indexer.IngestRejected, indexer.IngestQuarantined:
			rejected = append(rejected, RejectedOperation{
				EventID: event.ID.Hex(), Status: result.Status, Reason: result.Reason,
			})
		}
	}

	if spec.Complete {
		if err := writeCoverage(ctx, store, spec); err != nil {
			return Fixture{}, err
		}
	}
	if err := store.Close(); err != nil {
		return Fixture{}, fmt.Errorf("close index: %w", err)
	}

	return Fixture{
		IndexPath:  path,
		Repository: spec.Repository,
		Env: map[string]string{
			"MANIFEST_REPO_ADDR": spec.Repository,
			"MANIFEST_INDEX_DB":  path,
		},
		Tasks:     builder.evidence,
		MemoryIDs: builder.memories,
		Rejected:  rejected,
	}, nil
}

func (spec SeedSpec) withDefaults() SeedSpec {
	if strings.TrimSpace(spec.Repository) == "" {
		spec.Repository = DefaultRepository
	}
	if strings.TrimSpace(spec.Relay) == "" {
		spec.Relay = DefaultRelay
	}
	if strings.TrimSpace(spec.FilterDigest) == "" {
		spec.FilterDigest = DefaultFilterDigest
	}
	if strings.TrimSpace(spec.ScanGeneration) == "" {
		spec.ScanGeneration = DefaultScanGeneration
	}
	if strings.TrimSpace(spec.MaterializerVersion) == "" {
		spec.MaterializerVersion = DefaultMaterializerVersion
	}
	if strings.TrimSpace(spec.ProtocolVersion) == "" {
		spec.ProtocolVersion = DefaultProtocolVersion
	}
	if spec.ReceivedAt.IsZero() {
		spec.ReceivedAt = time.Unix(100, 0).UTC()
	}
	if spec.ObservedAt.IsZero() {
		spec.ObservedAt = time.Unix(1000, 0).UTC()
	}
	if spec.UpperBound == 0 {
		spec.UpperBound = 1000
	}
	return spec
}

func (spec SeedSpec) validate() error {
	if len(spec.Tasks) == 0 {
		return errors.New("bdfixture: a seed spec must declare at least one task")
	}
	seenTasks := map[string]bool{}
	seenBases := map[int64]bool{}
	for _, task := range spec.Tasks {
		if strings.TrimSpace(task.ID) == "" {
			return errors.New("bdfixture: every task needs a canonical ID")
		}
		if seenTasks[task.ID] {
			return fmt.Errorf("bdfixture: duplicate task %q", task.ID)
		}
		seenTasks[task.ID] = true
		if task.Base <= 0 {
			return fmt.Errorf("bdfixture: task %q needs a positive base timestamp", task.ID)
		}
		// Chains are laid out at fixed offsets from Base, so two tasks sharing
		// a base would produce colliding, order-dependent timestamps.
		if seenBases[task.Base] {
			return fmt.Errorf("bdfixture: task %q reuses base timestamp %d", task.ID, task.Base)
		}
		seenBases[task.Base] = true
		if strings.TrimSpace(task.Status) == "" {
			return fmt.Errorf("bdfixture: task %q needs a status", task.ID)
		}
	}
	for _, dependency := range spec.Dependencies {
		if !seenTasks[dependency.Source] {
			return fmt.Errorf("bdfixture: dependency %q sources unknown task %q", dependency.EdgeID, dependency.Source)
		}
		if strings.TrimSpace(dependency.EdgeID) == "" || strings.TrimSpace(dependency.Target) == "" ||
			strings.TrimSpace(dependency.Type) == "" {
			return fmt.Errorf("bdfixture: dependency %q needs an id, target, and type", dependency.EdgeID)
		}
	}
	for _, comment := range spec.Comments {
		if !seenTasks[comment.TaskID] {
			return fmt.Errorf("bdfixture: comment targets unknown task %q", comment.TaskID)
		}
		if strings.TrimSpace(comment.Body) == "" {
			return errors.New("bdfixture: a comment needs a body")
		}
	}
	for _, memory := range spec.Memories {
		if strings.TrimSpace(memory.Key) == "" || strings.TrimSpace(memory.Body) == "" {
			return errors.New("bdfixture: a memory needs a key and a body")
		}
	}
	return nil
}

// builder accumulates the operation chain. Parent linkage is explicit so the
// materializer sees one causal chain per task rather than a set of roots.
type builder struct {
	spec     SeedSpec
	events   []*gonostr.Event
	heads    map[string]string
	evidence map[string]TaskEvidence
	memories map[string]string
}

func (b *builder) build() error {
	for _, task := range b.spec.Tasks {
		if err := b.buildTask(task); err != nil {
			return err
		}
	}
	for _, dependency := range b.spec.Dependencies {
		edge := protocol.DependencyEdge{
			ID: dependency.EdgeID, Source: dependency.Source,
			Target: dependency.Target, Type: dependency.Type, GateMode: dependency.GateMode,
		}
		if err := b.appendTaskOperation(dependency.Source, dependency.CreatedAt, protocol.Operation{
			Op: protocol.OpDependencyAdd, Edge: &edge,
		}); err != nil {
			return err
		}
	}
	for _, comment := range b.spec.Comments {
		mode := comment.Mode
		if mode == "" {
			mode = protocol.CommentModeComment
		}
		payload, err := json.Marshal(protocol.CommentAppendPayload{
			Action: protocol.CommentActionCreate, Mode: mode,
			Body: comment.Body, Format: protocol.CommentFormatPlain,
		})
		if err != nil {
			return fmt.Errorf("bdfixture: encode comment payload: %w", err)
		}
		if err := b.appendTaskOperation(comment.TaskID, comment.CreatedAt, protocol.Operation{
			Domain: protocol.DomainComment, Op: protocol.OpCommentAppend, Value: payload,
		}); err != nil {
			return err
		}
	}
	for _, memory := range b.spec.Memories {
		if err := b.buildMemory(memory); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) buildTask(task TaskSeed) error {
	evidence := TaskEvidence{CanonicalID: task.ID, DisplayAlias: task.DisplayAlias, Aliases: task.Aliases}

	if err := b.appendTaskOperation(task.ID, task.Base, protocol.Operation{
		Op: protocol.OpFieldSet, Field: "title", Value: mustEncode(task.Title),
	}); err != nil {
		return err
	}
	lifecycle, err := json.Marshal(materializer.LifecycleTransitionPayload{
		Status: task.Status, StatusCategory: task.Category,
	})
	if err != nil {
		return fmt.Errorf("bdfixture: encode lifecycle payload: %w", err)
	}
	if err := b.appendTaskOperation(task.ID, task.Base+1, protocol.Operation{
		Op: protocol.OpLifecycleTransition, Value: lifecycle,
	}); err != nil {
		return err
	}
	if task.Priority != nil {
		if err := b.appendTaskOperation(task.ID, task.Base+2, protocol.Operation{
			Op: protocol.OpFieldSet, Field: "priority", Value: mustEncode(*task.Priority),
		}); err != nil {
			return err
		}
	}
	for index, alias := range task.Aliases {
		if err := b.appendTaskOperation(task.ID, task.Base+3+int64(index), protocol.Operation{
			Op: protocol.OpSetAdd, Field: "aliases", ElementID: alias, Value: mustEncode(alias),
		}); err != nil {
			return err
		}
	}
	if task.DisplayAlias != "" {
		if err := b.appendTaskOperation(task.ID, task.Base+20, protocol.Operation{
			Op:    protocol.OpFieldSet,
			Field: "metadata/" + protocol.DisplayAliasMetadataKey,
			Value: mustEncode(task.DisplayAlias),
		}); err != nil {
			return err
		}
	}
	if task.Description != "" {
		if err := b.appendTaskOperation(task.ID, task.Base+21, protocol.Operation{
			Op: protocol.OpFieldSet, Field: "description", Value: mustEncode(task.Description),
		}); err != nil {
			return err
		}
	}
	for index, label := range task.Labels {
		if err := b.appendTaskOperation(task.ID, task.Base+22+int64(index), protocol.Operation{
			Op: protocol.OpSetAdd, Field: "labels", ElementID: label, Value: mustEncode(label),
		}); err != nil {
			return err
		}
	}

	for i, field := range []struct{ name, value string }{
		{"issue_type", task.IssueType}, {"parent_id", task.ParentID},
	} {
		if field.value != "" {
			if err := b.appendTaskOperation(task.ID, task.Base+22+int64(len(task.Labels)+i), protocol.Operation{
				Op: protocol.OpFieldSet, Field: field.name, Value: mustEncode(field.value),
			}); err != nil {
				return err
			}
		}
	}

	evidence.HeadEventID = b.heads[task.ID]
	evidence.EventIDs = b.eventIDsFor(task.ID)
	b.evidence[task.ID] = evidence
	return nil
}

func (b *builder) buildMemory(memory MemorySeed) error {
	scope := memory.Scope
	if scope == "" {
		scope = protocol.MemoryScopeRepository
	}
	key, err := protocol.NormalizeMemoryKey(memory.Key)
	if err != nil {
		return fmt.Errorf("bdfixture: memory key %q: %w", memory.Key, err)
	}
	secret := secretFor(memory.CreatedAt, len(memory.Key))
	payload := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: key, Scope: scope, ScopeRef: memory.ScopeRef, Owner: secret.Public().Hex(),
		Title: memory.Title, Body: memory.Body, Tags: memory.Tags,
		Sensitivity: protocol.MemorySensitivityInternal,
	}
	// Repository scope anchors on the repository coordinate itself, so the
	// default reference is not something a caller should have to restate.
	if scope == protocol.MemoryScopeRepository && payload.ScopeRef == "" {
		payload.ScopeRef = b.spec.Repository
	}
	// The memory ID is the canonical identity of the payload, so it is derived
	// here rather than supplied: any other value is refused by the protocol.
	memoryID, err := protocol.MemoryID(b.spec.Repository, payload)
	if err != nil {
		return fmt.Errorf("bdfixture: derive memory id for %q: %w", key, err)
	}
	payload.MemoryID = memoryID

	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("bdfixture: encode memory payload: %w", err)
	}
	event, err := b.sign(secret, memory.CreatedAt, "", protocol.Operation{
		Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend, Value: encoded,
	})
	if err != nil {
		return err
	}
	b.events = append(b.events, event)
	b.memories[key] = memoryID
	return nil
}

// appendTaskOperation links one operation onto the task's current chain head
// and advances it.
func (b *builder) appendTaskOperation(taskID string, createdAt int64, operation protocol.Operation) error {
	if head := b.heads[taskID]; head != "" {
		operation.Parents = []string{head}
	}
	event, err := b.sign(secretFor(createdAt, len(taskID)), createdAt, taskID, operation)
	if err != nil {
		return err
	}
	b.events = append(b.events, event)
	b.heads[taskID] = event.ID.Hex()
	if evidence, ok := b.evidence[taskID]; ok {
		evidence.HeadEventID = event.ID.Hex()
		evidence.EventIDs = append(evidence.EventIDs, event.ID.Hex())
		b.evidence[taskID] = evidence
	}
	return nil
}

// sign renders one operation as a signed event. Tag order is fixed so an event
// ID is a pure function of the operation, not of map iteration.
func (b *builder) sign(secret gonostr.SecretKey, createdAt int64, taskID string,
	operation protocol.Operation) (*gonostr.Event, error) {
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, b.spec.Repository, "current")
	if err != nil {
		return nil, fmt.Errorf("bdfixture: policy d value: %w", err)
	}
	operation.Schema = protocol.SchemaOperationV1
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	operation.Repository = b.spec.Repository
	operation.TaskID = taskID
	operation.Policy = "30910:" + strings.Repeat("b", 64) + ":" + policyD
	operation.PolicyEventID = strings.Repeat("c", 64)
	sort.Strings(operation.Parents)

	content, err := json.Marshal(operation)
	if err != nil {
		return nil, fmt.Errorf("bdfixture: encode operation: %w", err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation),
		Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, operation.Schema},
			{protocol.TagTopic, operation.Domain.Topic()},
			{protocol.TagOp, string(operation.Op)},
			{protocol.TagAddress, operation.Repository},
			{protocol.TagAddress, operation.Policy},
		},
	}
	if err := event.Sign(secret); err != nil {
		return nil, fmt.Errorf("bdfixture: sign event: %w", err)
	}
	return event, nil
}

func (b *builder) eventIDsFor(taskID string) []string {
	ids := make([]string, 0, 4)
	for _, event := range b.events {
		var operation struct {
			TaskID string `json:"task_id"`
		}
		if json.Unmarshal([]byte(event.Content), &operation) != nil {
			continue
		}
		if operation.TaskID == taskID {
			ids = append(ids, event.ID.Hex())
		}
	}
	return ids
}

func writeCoverage(ctx context.Context, store indexstore.Store, spec SeedSpec) error {
	key := indexstore.CursorKey{
		Relay: spec.Relay, Repository: spec.Repository,
		Stream: indexstore.RelayStreamOperations, FilterDigest: spec.FilterDigest,
	}
	err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: spec.ScanGeneration,
			LowerBound: spec.LowerBound, UpperBound: spec.UpperBound,
			Cursor: indexstore.RelayCursor{
				Key: key, ScanGeneration: spec.ScanGeneration,
				LowerBound: spec.LowerBound, UpperBound: spec.UpperBound,
				LastSuccessAt: spec.ObservedAt,
			},
			ObservedAt: spec.ObservedAt,
		})
	})
	if err != nil {
		return fmt.Errorf("bdfixture: record coverage: %w", err)
	}
	return nil
}

// secretFor derives the deterministic signing key for one operation. No real
// identity is involved: the fixture proves projection behavior, not authority.
func secretFor(createdAt int64, width int) gonostr.SecretKey {
	return gonostr.SecretKey{byte(createdAt), byte(width)}
}

func mustEncode(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		// Every call site encodes a string or an int32, so this is unreachable
		// without a programming error in this package.
		panic(fmt.Sprintf("bdfixture: encode %T: %v", value, err))
	}
	return raw
}

// authorizer resolves every seeded event to the spec's granted capabilities.
// Authorization policy has its own tests; a read fixture must not restate them,
// but it must not grant authority a real signer would lack either, so the
// capability set is explicit.
type authorizer struct {
	capabilities []materializer.AuthorityCapability
}

func (a authorizer) result() indexer.AuthorizationResult {
	granted := a.capabilities
	if len(granted) == 0 {
		granted = []materializer.AuthorityCapability{materializer.CapabilityMutation}
	}
	// The engine requires a sorted, unique capability list.
	sorted := append([]materializer.AuthorityCapability(nil), granted...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	unique := sorted[:0]
	for index, capability := range sorted {
		if index == 0 || capability != sorted[index-1] {
			unique = append(unique, capability)
		}
	}
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: unique,
		},
	}
}

func (a authorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

func (a authorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

// The memory domain resolves through its own optional seam. Without these the
// indexer fails closed and quarantines every memory operation, which would
// look like a missing projection rather than a missing resolver.
func (a authorizer) DecideMemoryOperation(context.Context, indexer.AuthorizedEvent, protocol.MemoryAppendPayload) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

func (a authorizer) DecideMemorySnapshot(context.Context, indexer.AuthorizedEvent, protocol.MemorySnapshotV1) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}
