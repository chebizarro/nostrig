package protocol

import (
	"strings"
	"testing"
)

func hexID(seed byte) string { return strings.Repeat(string([]byte{seed}), 64) }

func validCompactionRecord() CompactionRecordV1 {
	return CompactionRecordV1{
		Schema:                 SchemaCompactionRecordV1,
		Repository:             "30617:" + hexID('a') + ":manifest",
		RetentionPolicyEventID: hexID('b'),
		BasisCheckpoints:       []string{hexID('c')},
		PrunedEvents:           []string{hexID('d'), hexID('e')},
		ProjectionDigest:       hexID('f'),
		CompactedAt:            1_700_000_000,
	}
}

// The accepted vector. Without it every refusal below could pass vacuously by
// refusing everything.
func TestCompactionRecordAcceptsACanonicalVector(t *testing.T) {
	if err := ValidateCompactionRecord(validCompactionRecord()); err != nil {
		t.Fatalf("a canonical compaction record was refused: %v", err)
	}
	digest, err := CompactionRecordDigest(validCompactionRecord())
	if err != nil || len(digest) != 64 {
		t.Fatalf("digest=%q err=%v", digest, err)
	}
}

// The refused vectors, one per rule, each named by the harm it prevents.
func TestCompactionRecordRefusesUnsafeVectors(t *testing.T) {
	for name, mutate := range map[string]func(*CompactionRecordV1){
		// A record that names nothing asserts a projection digest nobody proved
		// anything about.
		"no pruned events": func(r *CompactionRecordV1) { r.PrunedEvents = nil },
		// Unbounded deletion sets would not fit one signed event, so a record
		// could silently carry only part of what it claims.
		"too many pruned events": func(r *CompactionRecordV1) {
			r.PrunedEvents = make([]string, MaxCompactionPrunedEvents+1)
			for i := range r.PrunedEvents {
				r.PrunedEvents[i] = strings.Repeat("0", 60) + padHex(i)
			}
		},
		// Unsorted or duplicated sets make two encodings of one record differ, so
		// a digest over them would mean nothing.
		"unsorted pruned events": func(r *CompactionRecordV1) {
			r.PrunedEvents = []string{hexID('e'), hexID('d')}
		},
		"duplicate pruned events": func(r *CompactionRecordV1) {
			r.PrunedEvents = []string{hexID('d'), hexID('d')}
		},
		"unsorted basis checkpoints": func(r *CompactionRecordV1) {
			r.BasisCheckpoints = []string{hexID('e'), hexID('c')}
		},
		// A record with no basis cites no reason its deletion was safe.
		"no basis checkpoints": func(r *CompactionRecordV1) { r.BasisCheckpoints = nil },
		// Pruning a cited checkpoint removes the basis the record itself names as
		// the reason the pruning was safe.
		"prunes its own basis checkpoint": func(r *CompactionRecordV1) {
			r.BasisCheckpoints = []string{hexID('d')}
		},
		// A digest that is not a digest cannot be compared against anything.
		"projection digest is not a digest": func(r *CompactionRecordV1) { r.ProjectionDigest = "short" },
		"uppercase projection digest":       func(r *CompactionRecordV1) { r.ProjectionDigest = strings.ToUpper(hexID('f')) },
		"policy pin is not an event id":     func(r *CompactionRecordV1) { r.RetentionPolicyEventID = "nope" },
		"unset compaction instant":          func(r *CompactionRecordV1) { r.CompactedAt = 0 },
		"negative compaction instant":       func(r *CompactionRecordV1) { r.CompactedAt = -1 },
		"wrong schema":                      func(r *CompactionRecordV1) { r.Schema = "manifest.compaction-record.v2" },
		"repository is not a coordinate":    func(r *CompactionRecordV1) { r.Repository = "manifest" },
	} {
		record := validCompactionRecord()
		mutate(&record)
		if err := ValidateCompactionRecord(record); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

// The operation envelope carries the record, and the two must agree.
func TestCompactionRecordOperationBindsToItsEnvelope(t *testing.T) {
	record := validCompactionRecord()
	policy := "30910:" + hexID('a') + ":policy:" + record.Repository + ":current"
	operation, err := BuildCompactionRecordOperation(record, policy, hexID('b'))
	if err != nil {
		t.Fatal(err)
	}
	if operation.Domain != DomainRetention || operation.Op != OpRetentionCompact {
		t.Fatalf("operation=%+v", operation)
	}
	// A compaction record is about a repository, never a task. A task_id would
	// suggest the authority is scoped to that task when the deletion set
	// routinely spans every task a window admitted.
	if operation.TaskID != "" {
		t.Fatal("the envelope names a task")
	}
	tampered := operation
	tampered.Repository = "30617:" + hexID('9') + ":other"
	if _, _, err := CanonicalCompactionRecordPayload(&tampered); err == nil {
		t.Fatal("an envelope naming a different repository than its payload was accepted")
	}
	withTask := operation
	withTask.TaskID = "task-1"
	if _, _, err := CanonicalCompactionRecordPayload(&withTask); err == nil {
		t.Fatal("a task-scoped compaction record was accepted")
	}
}

// The retention domain and operation are wired into the closed vocabulary in
// both directions, and no new event kind was introduced to carry them.
func TestRetentionDomainIsInTheClosedVocabulary(t *testing.T) {
	if !DomainRetention.Valid() {
		t.Fatal("the retention domain is not valid, so every record fails closed")
	}
	domain, ok := OpRetentionCompact.Domain()
	if !ok || domain != DomainRetention {
		t.Fatalf("domain=%q ok=%v", domain, ok)
	}
	family, ok := OpRetentionCompact.Family()
	if !ok || family != FamilyRetention {
		t.Fatalf("family=%q ok=%v", family, ok)
	}
	if ops := DomainOperations(DomainRetention); len(ops) != 2 || ops[0] != OpRetentionBlobSweep || ops[1] != OpRetentionCompact {
		t.Fatalf("retention operations=%v", ops)
	}
	if DomainRetention.Topic() != "manifest:retention" {
		t.Fatalf("topic=%q", DomainRetention.Topic())
	}
}

func validEntityRevisionCompactionRecord() CompactionRecordV1 {
	return CompactionRecordV1{
		Schema:                 SchemaCompactionRecordV1,
		Repository:             "30617:" + hexID('a') + ":manifest",
		RetentionPolicyEventID: hexID('b'),
		PrunedEvents:           []string{hexID('d'), hexID('e')},
		ProjectionDigest:       hexID('f'),
		CompactedAt:            1_700_000_000,
		EntityFamily:           RetentionFamilyEntityRevision,
		EntityTypes:            []EntityType{EntityNotificationPreferences},
		SupersededBy: map[string]string{
			hexID('d'): hexID('1'),
			hexID('e'): hexID('2'),
		},
	}
}

func TestEntityRevisionCompactionRecordAcceptsACanonicalVector(t *testing.T) {
	if err := ValidateCompactionRecord(validEntityRevisionCompactionRecord()); err != nil {
		t.Fatalf("a canonical entity-revision compaction record was refused: %v", err)
	}
	digest, err := CompactionRecordDigest(validEntityRevisionCompactionRecord())
	if err != nil || len(digest) != 64 {
		t.Fatalf("digest=%q err=%v", digest, err)
	}
}

func TestEntityRevisionCompactionRecordRefusesInvalidVectors(t *testing.T) {
	for name, mutate := range map[string]func(*CompactionRecordV1){
		"wrong entity family": func(r *CompactionRecordV1) {
			r.EntityFamily = RetentionFamilyTaskOperation
		},
		"no entity types": func(r *CompactionRecordV1) {
			r.EntityTypes = nil
		},
		"invalid entity type": func(r *CompactionRecordV1) {
			r.EntityTypes = []EntityType{"bogus-type"}
		},
		"empty superseded_by": func(r *CompactionRecordV1) {
			r.SupersededBy = nil
		},
		"superseded_by key not in pruned": func(r *CompactionRecordV1) {
			r.SupersededBy = map[string]string{hexID('3'): hexID('1')}
		},
		"superseded_by winner is pruned": func(r *CompactionRecordV1) {
			r.SupersededBy = map[string]string{hexID('d'): hexID('d')}
		},
		"superseded_by key not lowercase": func(r *CompactionRecordV1) {
			r.SupersededBy = map[string]string{strings.ToUpper(hexID('d')): hexID('1')}
		},
		"entity record with basis checkpoints cross-declares": func(r *CompactionRecordV1) {
			r.BasisCheckpoints = []string{hexID('c')}
		},
	} {
		record := validEntityRevisionCompactionRecord()
		mutate(&record)
		if err := ValidateCompactionRecord(record); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func padHex(i int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[(i>>0)&15], digits[(i>>4)&15], digits[(i>>8)&15], digits[(i>>12)&15]})
}
