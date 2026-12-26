package taskfabric

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/durable"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const commandJournalVersion = 7

const defaultCommandRetention = 30 * 24 * time.Hour

type CommandPhase string

const (
	CommandReceived            CommandPhase = "received"
	CommandBundlePrepared      CommandPhase = "bundle_prepared"
	CommandOperationsQuorum    CommandPhase = "operations_quorum"
	CommandMaterialized        CommandPhase = "materialized"
	CommandCheckpointQuorum    CommandPhase = "checkpoint_quorum"
	CommandCompatibilityQuorum CommandPhase = "compatibility_quorum"
	CommandAuxiliaryQuorum     CommandPhase = "auxiliary_quorum"
	CommandResponsePending     CommandPhase = "response_pending"
	CommandComplete            CommandPhase = "complete"
)

// BundleProgress is the command journal's durable view of an outbox receipt.
// Event IDs make reconciliation exact while counters make operator inspection
// useful without reopening the immutable mutation bundle.
type BundleProgress struct {
	BundleID             string   `json:"bundle_id"`
	OperationEventIDs    []string `json:"operation_event_ids,omitempty"`
	OperationsQuorum     int      `json:"operations_quorum"`
	OperationsTotal      int      `json:"operations_total"`
	CheckpointEventID    string   `json:"checkpoint_event_id,omitempty"`
	CheckpointQuorum     bool     `json:"checkpoint_quorum,omitempty"`
	ProjectionEventID    string   `json:"projection_event_id,omitempty"`
	ProjectionQuorum     bool     `json:"projection_quorum,omitempty"`
	EntityEventID        string   `json:"entity_event_id,omitempty"`
	EntityQuorum         bool     `json:"entity_quorum,omitempty"`
	CompatibilityEventID string   `json:"compatibility_event_id,omitempty"`
	CompatibilityQuorum  bool     `json:"compatibility_quorum,omitempty"`
	AuxiliaryEventIDs    []string `json:"auxiliary_event_ids,omitempty"`
	AuxiliaryQuorum      int      `json:"auxiliary_quorum"`
	AuxiliaryTotal       int      `json:"auxiliary_total"`
}

// MutationReceipt is the durable, publication-derived input for the eventual
// command ACK. It contains identities and result digests, never fresh events.
type MutationReceipt struct {
	BundleID              string               `json:"bundle_id"`
	Repository            string               `json:"repository"`
	ResourceKind          MutationResourceKind `json:"resource_kind,omitempty"`
	ResourceID            string               `json:"resource_id,omitempty"`
	TaskID                string               `json:"task_id,omitempty"`
	OperationEventIDs     []string             `json:"operation_event_ids,omitempty"`
	CheckpointEventID     string               `json:"checkpoint_event_id,omitempty"`
	ProjectionEventID     string               `json:"projection_event_id,omitempty"`
	EntityEventID         string               `json:"entity_event_id,omitempty"`
	CompatibilityEventID  string               `json:"compatibility_event_id,omitempty"`
	AuxiliaryEventIDs     []string             `json:"auxiliary_event_ids,omitempty"`
	SnapshotDigest        string               `json:"snapshot_digest,omitempty"`
	CompatibilityRevision string               `json:"compatibility_revision,omitempty"`
	Frontier              []string             `json:"frontier,omitempty"`
	ResultJSON            json.RawMessage      `json:"result_json,omitempty"`
}

var (
	ErrReplayExpired          = errors.New("command is older than the durable replay window")
	ErrLegacyInFlightJournal  = errors.New("legacy command journal contains incomplete records")
	ErrCommandPhaseConflict   = errors.New("command journal phase compare-and-swap conflict")
	ErrIllegalPhaseTransition = errors.New("illegal command journal phase transition")
)

type BundleFingerprintConflictError struct {
	EventID             string
	ExistingFingerprint string
	IncomingFingerprint string
}

func (e *BundleFingerprintConflictError) Error() string {
	return fmt.Sprintf("command %s mutation bundle fingerprint conflicts with durable bundle", e.EventID)
}

type CommandPhaseConflictError struct {
	EventID  string
	Expected CommandPhase
	Actual   CommandPhase
}

func (e *CommandPhaseConflictError) Error() string {
	return fmt.Sprintf("%v for command %s: expected %s, found %s", ErrCommandPhaseConflict, e.EventID, e.Expected, e.Actual)
}

func (e *CommandPhaseConflictError) Unwrap() error { return ErrCommandPhaseConflict }

type CommandCursor struct {
	CreatedAt gonostr.Timestamp `json:"created_at"`
	EventID   string            `json:"event_id"`
}

func (c CommandCursor) Before(event *gonostr.Event) bool {
	if event == nil {
		return false
	}
	if event.CreatedAt != c.CreatedAt {
		return event.CreatedAt > c.CreatedAt
	}
	return event.ID.Hex() > c.EventID
}

type MutationWorkflowError struct {
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

// IntakeConversionReservation is the durable compare-and-set for turning one
// intake frontier into one task. It lives beside the command journal rather
// than in the lagging intake projection: SaveIntakeConversionGroup records the
// reservation and every immutable child in one file-locked write, so another
// coordinator sharing the journal can never make a second task publishable.
//
// Reservations are intentionally permanent. Once any child of a task-first
// conversion may have reached a relay, releasing its frontier would permit a
// later command to manufacture the duplicate this record exists to prevent.
type IntakeConversionReservation struct {
	Repository     string `json:"repository"`
	Intake         string `json:"intake"`
	FrontierDigest string `json:"frontier_digest"`
	CommandEventID string `json:"command_event_id"`
	TaskID         string `json:"task_id"`
}

type CommandRecord struct {
	EventID              string                             `json:"event_id"`
	SourceEventID        string                             `json:"source_event_id"`
	CommandEventIDs      []string                           `json:"command_event_ids,omitempty"`
	SourceEventIDs       []string                           `json:"source_event_ids,omitempty"`
	RequestKey           string                             `json:"request_key,omitempty"`
	RequestID            json.RawMessage                    `json:"request_id,omitempty"`
	Fingerprint          string                             `json:"fingerprint"`
	Wrapped              bool                               `json:"wrapped,omitempty"`
	Source               gonostr.Event                      `json:"source"`
	Command              gonostr.Event                      `json:"command"`
	Response             *gonostr.Event                     `json:"response,omitempty"`
	ResponseDraft        *gonostr.Event                     `json:"response_draft,omitempty"`
	ResponseJSON         string                             `json:"response_json,omitempty"`
	MutationBundle       *MutationBundle                    `json:"mutation_bundle,omitempty"`
	BundleFingerprint    string                             `json:"bundle_fingerprint,omitempty"`
	BundleProgress       BundleProgress                     `json:"bundle_progress,omitempty"`
	MutationReceipt      *MutationReceipt                   `json:"mutation_receipt,omitempty"`
	MutationBundles      []*MutationBundle                  `json:"mutation_bundles,omitempty"`
	BundleFingerprints   []string                           `json:"bundle_fingerprints,omitempty"`
	BundleProgresses     []BundleProgress                   `json:"bundle_progresses,omitempty"`
	MutationReceipts     []*MutationReceipt                 `json:"mutation_receipts,omitempty"`
	BundleReleasedFlags  []bool                             `json:"bundle_released_flags,omitempty"`
	ActiveBundleIndex    int                                `json:"active_bundle_index,omitempty"`
	GroupKind            MutationGroupKind                  `json:"group_kind,omitempty"`
	GroupID              string                             `json:"group_id,omitempty"`
	GroupPlanDigest      string                             `json:"group_plan_digest,omitempty"`
	GroupProof           *dependency.ValidatedMutationGroup `json:"group_proof,omitempty"`
	OrderedBundleIDs     []string                           `json:"ordered_bundle_ids,omitempty"`
	GroupComplete        bool                               `json:"group_complete,omitempty"`
	GroupCleanupComplete bool                               `json:"group_cleanup_complete,omitempty"`
	WorkflowError        *MutationWorkflowError             `json:"workflow_error,omitempty"`
	BundleReleased       bool                               `json:"bundle_released,omitempty"`
	PreparedAt           time.Time                          `json:"prepared_at,omitempty"`
	Phase                CommandPhase                       `json:"phase"`
	ReceivedAt           time.Time                          `json:"received_at"`
	UpdatedAt            time.Time                          `json:"updated_at"`
	CompletedAt          time.Time                          `json:"completed_at,omitempty"`
}

type commandJournalDisk struct {
	Version           int                           `json:"version"`
	RejectBefore      time.Time                     `json:"reject_before,omitempty"`
	Cursor            CommandCursor                 `json:"cursor"`
	GiftWrapCursor    CommandCursor                 `json:"gift_wrap_cursor,omitempty"`
	IncomingEvents    map[string]gonostr.Event      `json:"incoming_events,omitempty"`
	Commands          []*CommandRecord              `json:"commands"`
	IntakeConversions []IntakeConversionReservation `json:"intake_conversions,omitempty"`
}

type CommandJournal struct {
	mu        sync.Mutex
	file      durable.JSONFile[commandJournalDisk]
	retention time.Duration
}

type RequestIDConflictError struct {
	RequestID       string
	ExistingEventID string
	IncomingEventID string
}

func (e *RequestIDConflictError) Error() string {
	return fmt.Sprintf("json-rpc request id %s was reused with different command content", e.RequestID)
}

func OpenCommandJournal(path string, retention time.Duration) (*CommandJournal, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("command journal path is required")
	}
	if retention <= 0 {
		retention = defaultCommandRetention
	}
	// The journal's memory must outlast the history the coordinator re-scans.
	// A restart re-fetches stored gift wraps from giftWrapTimestampWindow
	// before its cursor, because a wrap's created_at is randomized into the
	// past and a narrower scan silently skips pending commands. Every wrap
	// that scan returns is admitted or skipped by whether the journal still
	// holds it, so a retention shorter than that window would re-fetch
	// commands the journal had already forgotten and answer each of them with
	// replay_expired instead of the response it had computed.
	if retention < giftWrapTimestampWindow {
		retention = giftWrapTimestampWindow
	}
	j := &CommandJournal{
		retention: retention,
		file: durable.JSONFile[commandJournalDisk]{
			Path: path,
			New: func() commandJournalDisk {
				return commandJournalDisk{Version: commandJournalVersion, Commands: []*CommandRecord{}}
			},
		},
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	j.pruneLocked(&disk, time.Now().UTC())
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *CommandJournal) Begin(source, command *gonostr.Event, wrapped bool, now time.Time) (*CommandRecord, bool, error) {
	if source == nil || command == nil || source.ID == gonostr.ZeroID || command.ID == gonostr.ZeroID {
		return nil, false, fmt.Errorf("source and command event IDs are required")
	}
	now = now.UTC()
	requestID, requestKey, fingerprint, err := commandIdentity(command)
	if err != nil {
		return nil, false, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, false, err
	}
	j.pruneLocked(&disk, now)
	commandTime := time.Unix(int64(command.CreatedAt), 0).UTC()
	if !disk.RejectBefore.IsZero() && !commandTime.After(disk.RejectBefore) {
		if err := j.file.Store(disk); err != nil {
			return nil, false, err
		}
		return nil, false, ErrReplayExpired
	}
	for _, existing := range disk.Commands {
		if existing.EventID == command.ID.Hex() || existing.SourceEventID == source.ID.Hex() ||
			contains(existing.CommandEventIDs, command.ID.Hex()) || contains(existing.SourceEventIDs, source.ID.Hex()) {
			if existing.Fingerprint != fingerprint {
				return nil, false, &RequestIDConflictError{RequestID: string(requestID), ExistingEventID: existing.EventID, IncomingEventID: command.ID.Hex()}
			}
			changed := appendProcessedEventIDs(existing, source.ID.Hex(), command.ID.Hex())
			if changed {
				existing.UpdatedAt = now
				if err := j.file.Store(disk); err != nil {
					return nil, false, err
				}
			}
			return cloneCommandRecord(existing), false, nil
		}
	}
	if requestKey != "" {
		for _, existing := range disk.Commands {
			if existing.RequestKey != requestKey {
				continue
			}
			if existing.Fingerprint != fingerprint {
				return nil, false, &RequestIDConflictError{RequestID: string(requestID), ExistingEventID: existing.EventID, IncomingEventID: command.ID.Hex()}
			}
			appendProcessedEventIDs(existing, source.ID.Hex(), command.ID.Hex())
			existing.UpdatedAt = now
			if err := j.file.Store(disk); err != nil {
				return nil, false, err
			}
			return cloneCommandRecord(existing), false, nil
		}
	}
	record := &CommandRecord{
		EventID:         command.ID.Hex(),
		SourceEventID:   source.ID.Hex(),
		CommandEventIDs: []string{command.ID.Hex()},
		SourceEventIDs:  []string{source.ID.Hex()},
		RequestKey:      requestKey,
		RequestID:       append(json.RawMessage(nil), requestID...),
		Fingerprint:     fingerprint,
		Wrapped:         wrapped,
		Source:          cloneNostrEvent(*source),
		Command:         cloneNostrEvent(*command),
		Phase:           CommandReceived,
		ReceivedAt:      now,
		UpdatedAt:       now,
	}
	disk.Commands = append(disk.Commands, record)
	if err := j.file.Store(disk); err != nil {
		return nil, false, err
	}
	return cloneCommandRecord(record), true, nil
}

// DependencyBundleBarrier is the newest repository dependency bundle whose
// publication/index visibility must serialize a following dependency mutation.
type DependencyBundleBarrier struct {
	EventID string
	Phase   CommandPhase
	Bundle  *MutationBundle
}

// LatestDependencyBundle returns the newest persisted dependency-changing
// bundle for a repository, excluding the caller's command identity.
func (j *CommandJournal) LatestDependencyBundle(repository, excludeEventID string) (*DependencyBundleBarrier, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	var selected *CommandRecord
	var selectedBundle *MutationBundle
	for _, record := range disk.Commands {
		if record == nil || record.EventID == excludeEventID {
			continue
		}
		ensureBundleGroup(record)
		for _, bundle := range record.MutationBundles {
			if bundle == nil || bundle.Repository != repository || bundle.DependencyValidation == nil || bundle.DependencyValidation.Delta.Empty() {
				continue
			}
			if selected == nil || record.PreparedAt.After(selected.PreparedAt) || (record.PreparedAt.Equal(selected.PreparedAt) && record.EventID > selected.EventID) {
				selected, selectedBundle = record, bundle
			}
		}
	}
	if selected == nil {
		return nil, nil
	}
	return &DependencyBundleBarrier{EventID: selected.EventID, Phase: selected.Phase, Bundle: cloneMutationBundle(selectedBundle)}, nil
}

// SaveBundle persists the fully signed immutable plan before any publication.
// Repeating the exact bundle is idempotent; changing it is a stable conflict.
func (j *CommandJournal) SaveBundle(eventID string, bundle *MutationBundle, now time.Time) (*CommandRecord, error) {
	return j.saveBundleGroup(eventID, []*MutationBundle{bundle}, nil, nil, now)
}

// SaveBundleGroup atomically journals every immutable child before any child is
// eligible for publication. Exact retries are idempotent; order is significant.
func (j *CommandJournal) SaveBundleGroup(eventID string, bundles []*MutationBundle, now time.Time) (*CommandRecord, error) {
	return j.saveBundleGroup(eventID, bundles, nil, nil, now)
}

// SaveIntakeConversionGroup atomically reserves the exact projected frontier
// and journals the task-first acceptance group. A competing coordinator sees a
// stable conflict before either of its signed children is eligible for outbox
// publication. Repeating the winning command and bytes is idempotent.
func (j *CommandJournal) SaveIntakeConversionGroup(eventID string, bundles []*MutationBundle, reservation IntakeConversionReservation, now time.Time) (*CommandRecord, error) {
	return j.saveBundleGroup(eventID, bundles, nil, &reservation, now)
}

// SaveMutationGroup atomically persists group evidence and all immutable signed
// bundles before the first bundle becomes eligible for outbox release.
func (j *CommandJournal) SaveMutationGroup(eventID string, group *MutationGroup, now time.Time) (*CommandRecord, error) {
	canonical, err := canonicalMutationGroup(group)
	if err != nil {
		return nil, err
	}
	return j.saveBundleGroup(eventID, canonical.Bundles, canonical, nil, now)
}

func (j *CommandJournal) saveBundleGroup(eventID string, bundles []*MutationBundle, group *MutationGroup, reservation *IntakeConversionReservation, now time.Time) (*CommandRecord, error) {
	if len(bundles) == 0 {
		return nil, fmt.Errorf("at least one mutation bundle is required")
	}
	bundles = cloneMutationBundles(bundles)
	if reservation != nil {
		canonical, err := canonicalIntakeConversionReservation(eventID, bundles, *reservation)
		if err != nil {
			return nil, err
		}
		reservation = &canonical
	}
	for _, bundle := range bundles {
		if bundle != nil && bundle.ResourceKind == "" && bundle.TaskID != "" {
			bundle.ResourceKind, bundle.ResourceID = ResourceKindTask, bundle.TaskID
		}
	}
	fingerprints := make([]string, len(bundles))
	seenBundleIDs := make(map[string]struct{}, len(bundles))
	for i, bundle := range bundles {
		if bundle == nil || strings.TrimSpace(bundle.BundleID) == "" {
			return nil, fmt.Errorf("mutation bundle with ID is required")
		}
		if _, exists := seenBundleIDs[bundle.BundleID]; exists {
			return nil, fmt.Errorf("duplicate mutation bundle ID %s", bundle.BundleID)
		}
		seenBundleIDs[bundle.BundleID] = struct{}{}
		fingerprint, err := mutationBundleFingerprint(bundle)
		if err != nil {
			return nil, err
		}
		fingerprints[i] = fingerprint
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	ensureBundleGroup(record)
	if reservation != nil {
		for _, existing := range disk.IntakeConversions {
			if intakeConversionReservationKey(existing) != intakeConversionReservationKey(*reservation) {
				continue
			}
			if existing.CommandEventID != eventID {
				return nil, &ConflictError{
					Resource: triageConflictResource(reservation.Intake), Reason: TriageConflictFrontierReserved,
					ExpectedEventID: eventID, ActualEventID: existing.CommandEventID,
				}
			}
			if existing != *reservation {
				return nil, fmt.Errorf("command %s intake conversion reservation conflicts with durable reservation", eventID)
			}
			reservation = nil // Exact retry; do not append the reservation twice.
			break
		}
	}
	if len(record.BundleFingerprints) > 0 {
		existing, _ := json.Marshal(record.BundleFingerprints)
		incoming, _ := json.Marshal(fingerprints)
		if string(existing) != string(incoming) {
			return nil, &BundleFingerprintConflictError{EventID: eventID, ExistingFingerprint: string(existing), IncomingFingerprint: string(incoming)}
		}
		if err := verifyJournalGroupRetry(record, group); err != nil {
			return nil, err
		}
		return cloneCommandRecord(record), nil
	}
	if record.Phase != CommandReceived {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: CommandReceived, Actual: record.Phase}
	}
	if reservation != nil {
		disk.IntakeConversions = append(disk.IntakeConversions, *reservation)
	}
	record.MutationBundles = cloneMutationBundles(bundles)
	record.BundleFingerprints = append([]string(nil), fingerprints...)
	record.BundleProgresses = make([]BundleProgress, len(bundles))
	record.MutationReceipts = make([]*MutationReceipt, len(bundles))
	record.BundleReleasedFlags = make([]bool, len(bundles))
	for i, bundle := range bundles {
		record.BundleProgresses[i] = initialBundleProgress(bundle)
	}
	record.ActiveBundleIndex = 0
	if group != nil {
		proof := group.Proof
		record.GroupKind = group.Kind
		record.GroupID = group.GroupID
		record.GroupPlanDigest = group.PlanDigest
		record.GroupProof = &proof
		record.OrderedBundleIDs = append([]string(nil), group.BundleIDs...)
	}
	record.GroupComplete = false
	allUnchanged := true
	for _, bundle := range bundles {
		if !bundle.Unchanged {
			allUnchanged = false
			break
		}
	}
	record.GroupCleanupComplete = allUnchanged
	record.BundleReleased = allUnchanged
	syncActiveBundle(record)
	record.PreparedAt = now.UTC()
	record.UpdatedAt = now.UTC()
	record.Phase = CommandBundlePrepared
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

func canonicalIntakeConversionReservation(eventID string, bundles []*MutationBundle, reservation IntakeConversionReservation) (IntakeConversionReservation, error) {
	reservation.Repository = strings.TrimSpace(reservation.Repository)
	reservation.Intake = strings.TrimSpace(reservation.Intake)
	reservation.FrontierDigest = strings.TrimSpace(reservation.FrontierDigest)
	reservation.CommandEventID = strings.TrimSpace(reservation.CommandEventID)
	reservation.TaskID = strings.TrimPrefix(strings.TrimSpace(reservation.TaskID), "task:")
	if reservation.Repository == "" || reservation.Intake == "" || reservation.TaskID == "" {
		return IntakeConversionReservation{}, fmt.Errorf("intake conversion repository, intake, and task are required")
	}
	if reservation.CommandEventID != eventID {
		return IntakeConversionReservation{}, fmt.Errorf("intake conversion command event ID must equal the journal command")
	}
	if id, err := gonostr.IDFromHex(reservation.FrontierDigest); err != nil || id.Hex() != reservation.FrontierDigest {
		return IntakeConversionReservation{}, fmt.Errorf("intake conversion frontier digest must be canonical lowercase hex")
	}
	if len(bundles) != 2 || bundles[0] == nil || bundles[1] == nil {
		return IntakeConversionReservation{}, fmt.Errorf("intake conversion reservation does not match its task-first acceptance group")
	}
	task, decision := bundles[0], bundles[1]
	if task.Repository != reservation.Repository || task.ResourceKind != ResourceKindTask || task.TaskID != reservation.TaskID ||
		decision.Repository != reservation.Repository || decision.ResourceKind != ResourceKindTriage || decision.ResourceID != reservation.Intake ||
		len(decision.Operations) != 1 {
		return IntakeConversionReservation{}, fmt.Errorf("intake conversion reservation does not match its task-first acceptance group")
	}
	operation, payload, err := validateTriageOperation(decision.Operations[0].Event)
	if err != nil || operation.Op != protocol.OpTriageAccept || payload.Intake != reservation.Intake ||
		payload.LinkedTask != reservation.TaskID || payload.PreviousFrontierDigest != reservation.FrontierDigest {
		return IntakeConversionReservation{}, fmt.Errorf("intake conversion reservation does not match its signed acceptance")
	}
	return reservation, nil
}

func intakeConversionReservationKey(reservation IntakeConversionReservation) string {
	return reservation.Repository + "\x00" + reservation.Intake + "\x00" + reservation.FrontierDigest
}

func verifyJournalGroupRetry(record *CommandRecord, group *MutationGroup) error {
	if group == nil {
		if record.GroupKind != "" || record.GroupID != "" || len(record.OrderedBundleIDs) != 0 {
			return fmt.Errorf("command %s mutation group metadata conflicts with durable group", record.EventID)
		}
		return nil
	}
	proofRaw, _ := json.Marshal(group.Proof)
	existingProof, _ := json.Marshal(record.GroupProof)
	orderedRaw, _ := json.Marshal(group.BundleIDs)
	existingOrdered, _ := json.Marshal(record.OrderedBundleIDs)
	if record.GroupKind != group.Kind || record.GroupID != group.GroupID || record.GroupPlanDigest != group.PlanDigest || string(proofRaw) != string(existingProof) || string(orderedRaw) != string(existingOrdered) {
		return fmt.Errorf("command %s mutation group metadata conflicts with durable group", record.EventID)
	}
	return nil
}

// AdvanceMutation is the only mutation-phase transition API. It requires an
// exact expected phase and permits only adjacent states in the closed sequence.
func (j *CommandJournal) AdvanceMutation(eventID string, expectedPhase, nextPhase CommandPhase, progress BundleProgress, now time.Time) (*CommandRecord, error) {
	if !legalMutationTransition(expectedPhase, nextPhase) {
		return nil, fmt.Errorf("%w: %s to %s", ErrIllegalPhaseTransition, expectedPhase, nextPhase)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	if record.Phase != expectedPhase {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: expectedPhase, Actual: record.Phase}
	}
	if record.MutationBundle == nil || progress.BundleID != record.MutationBundle.BundleID {
		return nil, fmt.Errorf("command %s bundle progress does not match durable bundle", eventID)
	}
	record.BundleProgress = cloneBundleProgress(progress)
	if record.ActiveBundleIndex < len(record.BundleProgresses) {
		record.BundleProgresses[record.ActiveBundleIndex] = cloneBundleProgress(progress)
	}
	record.Phase = nextPhase
	if nextPhase == CommandAuxiliaryQuorum && record.ActiveBundleIndex == len(record.MutationBundles)-1 {
		record.GroupComplete = true
	}
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

// ActivateNextBundle durably advances a completed child to the next prepared
// child. The next process invocation can therefore resume at the exact boundary.
func (j *CommandJournal) ActivateNextBundle(eventID string, now time.Time) (*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	ensureBundleGroup(record)
	if record.Phase != CommandAuxiliaryQuorum {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: CommandAuxiliaryQuorum, Actual: record.Phase}
	}
	if record.ActiveBundleIndex+1 >= len(record.MutationBundles) {
		return nil, fmt.Errorf("command %s has no next mutation bundle", eventID)
	}
	record.ActiveBundleIndex++
	record.Phase = CommandBundlePrepared
	record.WorkflowError = nil
	syncActiveBundle(record)
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

// SaveMutationReceipt records the exact durable input for ACK construction. It
// is idempotent only while the command is at the materialized boundary.
func (j *CommandJournal) SaveMutationReceipt(eventID string, receipt *MutationReceipt, now time.Time) (*CommandRecord, error) {
	if receipt == nil || strings.TrimSpace(receipt.BundleID) == "" {
		return nil, fmt.Errorf("mutation receipt with bundle ID is required")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	if record.Phase != CommandMaterialized {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: CommandMaterialized, Actual: record.Phase}
	}
	if record.MutationBundle == nil || receipt.BundleID != record.MutationBundle.BundleID {
		return nil, fmt.Errorf("command %s mutation receipt does not match durable bundle", eventID)
	}
	incoming := cloneMutationReceipt(receipt)
	if record.MutationReceipt != nil {
		existingJSON, _ := json.Marshal(record.MutationReceipt)
		incomingJSON, _ := json.Marshal(incoming)
		if string(existingJSON) != string(incomingJSON) {
			return nil, fmt.Errorf("command %s mutation receipt conflicts with durable receipt", eventID)
		}
		return cloneCommandRecord(record), nil
	}
	record.MutationReceipt = incoming
	if record.ActiveBundleIndex < len(record.MutationReceipts) {
		record.MutationReceipts[record.ActiveBundleIndex] = cloneMutationReceipt(incoming)
	}
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

// SaveWorkflowError records a stable recovery stop without advancing phase.
func (j *CommandJournal) SaveWorkflowError(eventID string, expectedPhase CommandPhase, workflowErr MutationWorkflowError, now time.Time) (*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	if record.Phase != expectedPhase {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: expectedPhase, Actual: record.Phase}
	}
	workflowErr.CreatedAt = now.UTC()
	record.WorkflowError = &workflowErr
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

func (j *CommandJournal) SaveResponse(eventID string, response *gonostr.Event, responseJSON string, now time.Time) (*CommandRecord, error) {
	return j.saveResponse(eventID, response, responseJSON, now, false)
}

func (j *CommandJournal) saveResponseDraft(eventID string, response *gonostr.Event, now time.Time) (*CommandRecord, error) {
	return j.saveResponse(eventID, response, response.Content, now, true)
}

func (j *CommandJournal) saveResponse(eventID string, response *gonostr.Event, responseJSON string, now time.Time, draft bool) (*CommandRecord, error) {
	if response == nil {
		return nil, fmt.Errorf("response event is required")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	// Journal-disabled/legacy mutation handling remains usable until A3 routes
	// production through bundles. Bundled commands must reach auxiliary quorum.
	expected := CommandReceived
	if record.MutationBundle != nil {
		expected = CommandAuxiliaryQuorum
	}
	if expected == CommandAuxiliaryQuorum && len(record.MutationBundles) > 1 && !record.GroupComplete {
		return nil, fmt.Errorf("command %s linked mutation group is incomplete", eventID)
	}
	if !draft && record.Response != nil && record.ResponseJSON == responseJSON && (record.Phase == CommandResponsePending || record.Phase == CommandComplete) {
		return cloneCommandRecord(record), nil
	}
	if !draft && record.Phase == CommandResponsePending && record.ResponseDraft != nil {
		expected = CommandResponsePending
	}
	if record.Phase != expected {
		if record.Phase == CommandResponsePending && record.Response != nil && record.Response.ID == response.ID && record.ResponseJSON == responseJSON {
			return cloneCommandRecord(record), nil
		}
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: expected, Actual: record.Phase}
	}
	copy := cloneNostrEvent(*response)
	if draft {
		record.ResponseDraft = &copy
	} else {
		record.Response = &copy
		record.ResponseDraft = nil
	}
	record.ResponseJSON = responseJSON
	record.Phase = CommandResponsePending
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

func (j *CommandJournal) Complete(eventID string, now time.Time) (*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	if record.Phase != CommandResponsePending && !(record.Phase == CommandReceived && record.MutationBundle == nil) {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: CommandResponsePending, Actual: record.Phase}
	}
	record.Phase = CommandComplete
	record.CompletedAt = now.UTC()
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

// MarkBundleReleased closes the final crash window between journal completion
// and deletion of the retained outbox receipt. Repeating it is idempotent.
func (j *CommandJournal) MarkBundleReleased(eventID string, now time.Time) (*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	if record.Phase != CommandComplete {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: CommandComplete, Actual: record.Phase}
	}
	return j.markBundleReleasedLocked(&disk, record, 0, now)
}

// MarkBundleReleasedAt records cleanup of one child receipt. Group cleanup is
// complete only when every changed child has been released.
func (j *CommandJournal) MarkBundleReleasedAt(eventID string, index int, now time.Time) (*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	record := findCommandRecord(&disk, eventID)
	if record == nil {
		return nil, fmt.Errorf("command %s not found", eventID)
	}
	if record.Phase != CommandComplete {
		return nil, &CommandPhaseConflictError{EventID: eventID, Expected: CommandComplete, Actual: record.Phase}
	}
	return j.markBundleReleasedLocked(&disk, record, index, now)
}

func (j *CommandJournal) markBundleReleasedLocked(disk *commandJournalDisk, record *CommandRecord, index int, now time.Time) (*CommandRecord, error) {
	ensureBundleGroup(record)
	if index < 0 || index >= len(record.BundleReleasedFlags) {
		return nil, fmt.Errorf("bundle index %d out of range", index)
	}
	record.BundleReleasedFlags[index] = true
	complete := true
	for i, bundle := range record.MutationBundles {
		if bundle != nil && !bundle.Unchanged && !record.BundleReleasedFlags[i] {
			complete = false
			break
		}
	}
	record.BundleReleased = complete
	record.GroupCleanupComplete = complete
	record.UpdatedAt = now.UTC()
	if err := j.file.Store(*disk); err != nil {
		return nil, err
	}
	return cloneCommandRecord(record), nil
}

// incomingEvents stages verified transport events before advancing the cursor.
func (j *CommandJournal) incomingEvents(event *gonostr.Event, remove bool) (map[string]gonostr.Event, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	if event == nil {
		if disk.IncomingEvents == nil {
			return make(map[string]gonostr.Event), nil
		}
		return disk.IncomingEvents, nil
	}
	id := event.ID.Hex()
	if remove {
		delete(disk.IncomingEvents, id)
	} else {
		if disk.IncomingEvents == nil {
			disk.IncomingEvents = make(map[string]gonostr.Event)
		}
		disk.IncomingEvents[id] = cloneNostrEvent(*event)
	}
	return nil, j.file.Store(disk)
}

func (j *CommandJournal) Pending() ([]*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make([]*CommandRecord, 0)
	for _, record := range disk.Commands {
		ensureBundleGroup(record)
		needsBundleCleanup := false
		if record.Phase == CommandComplete {
			for i, bundle := range record.MutationBundles {
				if bundle != nil && !bundle.Unchanged && (i >= len(record.BundleReleasedFlags) || !record.BundleReleasedFlags[i]) {
					needsBundleCleanup = true
					break
				}
			}
		}
		if record.Phase != CommandComplete || needsBundleCleanup {
			out = append(out, cloneCommandRecord(record))
		}
	}
	sort.Slice(out, func(i, k int) bool {
		if out[i].Source.CreatedAt != out[k].Source.CreatedAt {
			return out[i].Source.CreatedAt < out[k].Source.CreatedAt
		}
		return out[i].SourceEventID < out[k].SourceEventID
	})
	return out, nil
}

// RecordedSourceEventIDs reports every transport event the journal has already
// admitted as a command, including the aliases a replayed command adds.
//
// This is the coordinator's exactly-once memory, and it is identity rather than
// time. A gift wrap's created_at is randomized into the past, so it can neither
// order commands nor say which of them have been handled; the journal can, and
// already does -- Begin returns the existing record for an event it has seen,
// under any of its recorded identities.
func (j *CommandJournal) RecordedSourceEventIDs() (map[string]struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]struct{}, len(disk.Commands))
	for _, record := range disk.Commands {
		if record == nil {
			continue
		}
		if record.SourceEventID != "" {
			recorded[record.SourceEventID] = struct{}{}
		}
		for _, id := range record.SourceEventIDs {
			if id != "" {
				recorded[id] = struct{}{}
			}
		}
	}
	return recorded, nil
}

func (j *CommandJournal) Cursor() (CommandCursor, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return CommandCursor{}, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return CommandCursor{}, err
	}
	return disk.Cursor, nil
}

func (j *CommandJournal) GiftWrapCursor() (CommandCursor, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return CommandCursor{}, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return CommandCursor{}, err
	}
	return disk.GiftWrapCursor, nil
}

func (j *CommandJournal) AdvanceCursor(event *gonostr.Event) error {
	if event == nil || event.ID == gonostr.ZeroID {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return err
	}
	changed := false
	if disk.Cursor.Before(event) {
		disk.Cursor = CommandCursor{CreatedAt: event.CreatedAt, EventID: event.ID.Hex()}
		changed = true
	}
	if event.Kind == gonostr.Kind(cascadia.NIP59_GIFT_WRAP) && disk.GiftWrapCursor.Before(event) {
		disk.GiftWrapCursor = CommandCursor{CreatedAt: event.CreatedAt, EventID: event.ID.Hex()}
		changed = true
	}
	if changed {
		return j.file.Store(disk)
	}
	return nil
}

func (j *CommandJournal) update(eventID string, now time.Time, mutate func(*CommandRecord)) (*CommandRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	unlock, err := j.lockFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	disk, err := j.loadLocked()
	if err != nil {
		return nil, err
	}
	for _, record := range disk.Commands {
		if record.EventID != eventID {
			continue
		}
		mutate(record)
		record.UpdatedAt = now.UTC()
		if err := j.file.Store(disk); err != nil {
			return nil, err
		}
		return cloneCommandRecord(record), nil
	}
	return nil, fmt.Errorf("command %s not found", eventID)
}

func (j *CommandJournal) loadLocked() (commandJournalDisk, error) {
	disk, err := j.file.Load()
	if err != nil {
		return commandJournalDisk{}, err
	}
	loadedVersion := disk.Version
	if disk.Version == 0 {
		disk.Version = commandJournalVersion
	}
	if disk.Version == 1 {
		for _, record := range disk.Commands {
			if record.Phase != CommandComplete {
				return commandJournalDisk{}, fmt.Errorf("%w: command %s is at phase %s", ErrLegacyInFlightJournal, record.EventID, record.Phase)
			}
		}
		disk.Version = 2
	}
	if disk.Version == 2 {
		for _, record := range disk.Commands {
			ensureBundleGroup(record)
		}
		disk.Version = 3
	}
	if disk.Version == 3 {
		for _, record := range disk.Commands {
			ensureBundleGroup(record)
			migrateJournalRecordV4(record)
		}
		disk.Version = 4
	}
	if disk.Version == 4 {
		if loadedVersion == 4 {
			for _, record := range disk.Commands {
				if record.Phase != CommandComplete {
					return commandJournalDisk{}, fmt.Errorf("%w: command %s is at phase %s", ErrLegacyInFlightJournal, record.EventID, record.Phase)
				}
			}
		}
		disk.Version = commandJournalVersion
	}
	if disk.Version == 5 {
		// V5 has no durable intake-conversion reservation. Resuming any V5
		// mutation after a rolling handoff could publish a task that was planned
		// outside the V6 CAS boundary, so use the established journal-upgrade
		// rule: completed history migrates; in-flight work must finish on the old
		// binary or be reconciled explicitly.
		if loadedVersion == 5 {
			for _, record := range disk.Commands {
				if record.Phase != CommandComplete {
					return commandJournalDisk{}, fmt.Errorf("%w: command %s is at phase %s", ErrLegacyInFlightJournal, record.EventID, record.Phase)
				}
				reservation, found, err := legacyIntakeConversionReservation(record)
				if err != nil {
					return commandJournalDisk{}, fmt.Errorf("migrate completed V5 intake conversion %s: %w", record.EventID, err)
				}
				if !found {
					continue
				}
				alreadyPresent := false
				for _, existing := range disk.IntakeConversions {
					if intakeConversionReservationKey(existing) == intakeConversionReservationKey(reservation) {
						if existing != reservation {
							return commandJournalDisk{}, fmt.Errorf("completed V5 intake conversions conflict at %s", reservation.Intake)
						}
						alreadyPresent = true
					}
				}
				if !alreadyPresent {
					disk.IntakeConversions = append(disk.IntakeConversions, reservation)
				}
			}
		}
		disk.Version = commandJournalVersion
	}
	// V7 adds staged transport events and unsigned drafts. An old binary
	// must refuse a V7 file rather than mistake a draft for an unrun command.
	if disk.Version == 6 {
		disk.Version = commandJournalVersion
	}
	if disk.Version != commandJournalVersion {
		return commandJournalDisk{}, fmt.Errorf("unsupported command journal version %d", disk.Version)
	}
	if disk.Commands == nil {
		disk.Commands = []*CommandRecord{}
	}
	return disk, nil
}

func legacyIntakeConversionReservation(record *CommandRecord) (IntakeConversionReservation, bool, error) {
	if record == nil {
		return IntakeConversionReservation{}, false, nil
	}
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(record.Command.Content), &request); err != nil {
		return IntakeConversionReservation{}, false, nil
	}
	if request.Method != "triage/accept" {
		return IntakeConversionReservation{}, false, nil
	}
	ensureBundleGroup(record)
	if len(record.MutationBundles) != 2 || record.MutationBundles[1] == nil || len(record.MutationBundles[1].Operations) != 1 {
		return IntakeConversionReservation{}, false, fmt.Errorf("completed acceptance has no recoverable task-first group")
	}
	operation, payload, err := validateTriageOperation(record.MutationBundles[1].Operations[0].Event)
	if err != nil || operation.Op != protocol.OpTriageAccept {
		return IntakeConversionReservation{}, false, fmt.Errorf("completed acceptance has no recoverable signed decision")
	}
	reservation, err := canonicalIntakeConversionReservation(record.EventID, record.MutationBundles, IntakeConversionReservation{
		Repository: operation.Repository, Intake: payload.Intake, FrontierDigest: payload.PreviousFrontierDigest,
		CommandEventID: record.EventID, TaskID: payload.LinkedTask,
	})
	return reservation, true, err
}

func (j *CommandJournal) pruneLocked(disk *commandJournalDisk, now time.Time) {
	cutoff := now.UTC().Add(-j.retention)
	if disk.RejectBefore.Before(cutoff) {
		disk.RejectBefore = cutoff
	}
	kept := disk.Commands[:0]
	for _, record := range disk.Commands {
		if record.Phase == CommandComplete && !record.CompletedAt.IsZero() && !record.CompletedAt.After(cutoff) {
			continue
		}
		kept = append(kept, record)
	}
	disk.Commands = kept
}

func (j *CommandJournal) lockFile() (func(), error) {
	dir := filepath.Dir(j.file.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create command journal lock directory: %w", err)
	}
	file, err := os.OpenFile(j.file.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open command journal lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock command journal: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}

func findCommandRecord(disk *commandJournalDisk, eventID string) *CommandRecord {
	for _, record := range disk.Commands {
		if record.EventID == eventID {
			return record
		}
	}
	return nil
}

func mutationBundleFingerprint(bundle *MutationBundle) (string, error) {
	raw, err := json.Marshal(bundle)
	if err != nil {
		return "", fmt.Errorf("encode mutation bundle fingerprint: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func migrateJournalRecordV4(record *CommandRecord) {
	if record == nil {
		return
	}
	for i, bundle := range record.MutationBundles {
		if bundle == nil {
			continue
		}
		if bundle.ResourceKind == "" && bundle.TaskID != "" {
			bundle.ResourceKind = ResourceKindTask
		}
		if bundle.ResourceID == "" {
			bundle.ResourceID = bundle.TaskID
		}
		if i < len(record.BundleProgresses) {
			progress := &record.BundleProgresses[i]
			if progress.ProjectionEventID == "" {
				progress.ProjectionEventID = progress.CheckpointEventID
			}
			progress.ProjectionQuorum = progress.CheckpointQuorum
		}
		if i < len(record.MutationReceipts) && record.MutationReceipts[i] != nil {
			receipt := record.MutationReceipts[i]
			receipt.ResourceKind, receipt.ResourceID = bundle.ResourceKind, bundle.ResourceID
			if receipt.ProjectionEventID == "" {
				receipt.ProjectionEventID = receipt.CheckpointEventID
			}
		}
		if fingerprint, err := mutationBundleFingerprint(bundle); err == nil && i < len(record.BundleFingerprints) {
			record.BundleFingerprints[i] = fingerprint
		}
	}
	syncActiveBundle(record)
}

func initialBundleProgress(bundle *MutationBundle) BundleProgress {
	progress := BundleProgress{BundleID: bundle.BundleID, OperationsTotal: len(bundle.Operations), AuxiliaryTotal: len(bundle.AuxiliaryEvents)}
	for _, operation := range bundle.Operations {
		progress.OperationEventIDs = append(progress.OperationEventIDs, operation.Event.ID.Hex())
	}
	if bundle.CheckpointEvent != nil {
		progress.CheckpointEventID = bundle.CheckpointEvent.ID.Hex()
		progress.ProjectionEventID = progress.CheckpointEventID
	}
	if bundle.EntityEvent != nil {
		progress.EntityEventID = bundle.EntityEvent.ID.Hex()
		progress.ProjectionEventID = progress.EntityEventID
	}
	if bundle.CompatibilityEvent != nil {
		progress.CompatibilityEventID = bundle.CompatibilityEvent.ID.Hex()
	}
	for _, event := range bundle.AuxiliaryEvents {
		progress.AuxiliaryEventIDs = append(progress.AuxiliaryEventIDs, event.Event.ID.Hex())
	}
	return progress
}

func legalMutationTransition(expected, next CommandPhase) bool {
	switch expected {
	case CommandBundlePrepared:
		return next == CommandOperationsQuorum
	case CommandOperationsQuorum:
		return next == CommandMaterialized
	case CommandMaterialized:
		return next == CommandCheckpointQuorum
	case CommandCheckpointQuorum:
		return next == CommandCompatibilityQuorum
	case CommandCompatibilityQuorum:
		return next == CommandAuxiliaryQuorum
	default:
		return false
	}
}

func cloneBundleProgress(progress BundleProgress) BundleProgress {
	progress.OperationEventIDs = append([]string(nil), progress.OperationEventIDs...)
	progress.AuxiliaryEventIDs = append([]string(nil), progress.AuxiliaryEventIDs...)
	return progress
}

func cloneMutationReceipt(receipt *MutationReceipt) *MutationReceipt {
	if receipt == nil {
		return nil
	}
	out := *receipt
	out.OperationEventIDs = append([]string(nil), receipt.OperationEventIDs...)
	out.AuxiliaryEventIDs = append([]string(nil), receipt.AuxiliaryEventIDs...)
	out.Frontier = append([]string(nil), receipt.Frontier...)
	out.ResultJSON = append(json.RawMessage(nil), receipt.ResultJSON...)
	return &out
}

func commandIdentity(command *gonostr.Event) (json.RawMessage, string, string, error) {
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(command.Content), &request); err != nil {
		return nil, "", "", fmt.Errorf("decode command identity: %w", err)
	}
	requestID := append(json.RawMessage(nil), request.ID...)
	requestKey := ""
	if len(requestID) > 0 && string(requestID) != "null" {
		requestKey = command.PubKey.Hex() + "|" + string(requestID)
	}
	sum := sha256.Sum256([]byte(command.PubKey.Hex() + "\x00" + command.Content))
	return requestID, requestKey, hex.EncodeToString(sum[:]), nil
}

func ensureBundleGroup(record *CommandRecord) {
	if record == nil || len(record.MutationBundles) > 0 || record.MutationBundle == nil {
		return
	}
	record.MutationBundles = []*MutationBundle{cloneMutationBundle(record.MutationBundle)}
	record.BundleFingerprints = []string{record.BundleFingerprint}
	record.BundleProgresses = []BundleProgress{cloneBundleProgress(record.BundleProgress)}
	record.MutationReceipts = []*MutationReceipt{cloneMutationReceipt(record.MutationReceipt)}
	record.BundleReleasedFlags = []bool{record.BundleReleased}
	record.ActiveBundleIndex = 0
	record.GroupComplete = record.Phase == CommandAuxiliaryQuorum || record.Phase == CommandResponsePending || record.Phase == CommandComplete
	record.GroupCleanupComplete = record.BundleReleased
}

func syncActiveBundle(record *CommandRecord) {
	if record == nil || record.ActiveBundleIndex < 0 || record.ActiveBundleIndex >= len(record.MutationBundles) {
		return
	}
	i := record.ActiveBundleIndex
	record.MutationBundle = cloneMutationBundle(record.MutationBundles[i])
	record.BundleFingerprint = record.BundleFingerprints[i]
	record.BundleProgress = cloneBundleProgress(record.BundleProgresses[i])
	record.MutationReceipt = cloneMutationReceipt(record.MutationReceipts[i])
}

func cloneCommandRecord(record *CommandRecord) *CommandRecord {
	if record == nil {
		return nil
	}
	out := *record
	if record.ResponseDraft != nil {
		draft := cloneNostrEvent(*record.ResponseDraft)
		out.ResponseDraft = &draft
	}
	out.RequestID = append(json.RawMessage(nil), record.RequestID...)
	out.CommandEventIDs = append([]string(nil), record.CommandEventIDs...)
	out.SourceEventIDs = append([]string(nil), record.SourceEventIDs...)
	out.Source = cloneNostrEvent(record.Source)
	out.Command = cloneNostrEvent(record.Command)
	if record.Response != nil {
		response := cloneNostrEvent(*record.Response)
		out.Response = &response
	}
	out.MutationBundle = cloneMutationBundle(record.MutationBundle)
	out.BundleProgress = cloneBundleProgress(record.BundleProgress)
	out.MutationReceipt = cloneMutationReceipt(record.MutationReceipt)
	out.MutationBundles = cloneMutationBundles(record.MutationBundles)
	out.BundleFingerprints = append([]string(nil), record.BundleFingerprints...)
	out.BundleProgresses = make([]BundleProgress, len(record.BundleProgresses))
	for i := range record.BundleProgresses {
		out.BundleProgresses[i] = cloneBundleProgress(record.BundleProgresses[i])
	}
	out.MutationReceipts = make([]*MutationReceipt, len(record.MutationReceipts))
	for i := range record.MutationReceipts {
		out.MutationReceipts[i] = cloneMutationReceipt(record.MutationReceipts[i])
	}
	out.BundleReleasedFlags = append([]bool(nil), record.BundleReleasedFlags...)
	if record.WorkflowError != nil {
		workflowError := *record.WorkflowError
		out.WorkflowError = &workflowError
	}
	return &out
}

func appendProcessedEventIDs(record *CommandRecord, sourceID, commandID string) bool {
	changed := false
	if !contains(record.CommandEventIDs, commandID) {
		record.CommandEventIDs = append(record.CommandEventIDs, commandID)
		changed = true
	}
	if !contains(record.SourceEventIDs, sourceID) {
		record.SourceEventIDs = append(record.SourceEventIDs, sourceID)
		changed = true
	}
	return changed
}

func cloneNostrEvent(event gonostr.Event) gonostr.Event {
	event.Tags = append(gonostr.Tags(nil), event.Tags...)
	for i := range event.Tags {
		event.Tags[i] = append(gonostr.Tag(nil), event.Tags[i]...)
	}
	return event
}
