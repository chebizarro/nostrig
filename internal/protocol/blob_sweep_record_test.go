package protocol

import (
	"strings"
	"testing"
)

func validBlobSweepRecord() BlobSweepRecordV1 {
	return BlobSweepRecordV1{
		Schema:                     SchemaBlobSweepRecordV1,
		Repository:                 "30617:" + hexID('a') + ":manifest",
		RetentionPolicyEventID:     hexID('b'),
		UnreferencedAsOfGeneration: hexID('c'),
		CorpusInputSetDigest:       hexID('d'),
		SweptBlobs: []SweptBlobV1{
			{Digest: hexID('e'), Signal: "orphaned", RetiredAt: 1_700_000_000},
			{Digest: hexID('f'), Signal: "expired", RetiredAt: 1_700_000_001},
		},
		GraceSeconds: MinBlobSweepGraceSeconds,
		SweptAt:      1_700_000_000,
	}
}

func TestBlobSweepRecordAcceptsACanonicalVector(t *testing.T) {
	if err := ValidateBlobSweepRecordV1(validBlobSweepRecord()); err != nil {
		t.Fatalf("a canonical blob sweep record was refused: %v", err)
	}
	digest, err := BlobSweepRecordDigest(validBlobSweepRecord())
	if err != nil || len(digest) != 64 {
		t.Fatalf("digest=%q err=%v", digest, err)
	}
}

func TestBlobSweepRecordRefusesUnsafeVectors(t *testing.T) {
	for name, mutate := range map[string]func(*BlobSweepRecordV1){
		"no swept blobs": func(r *BlobSweepRecordV1) { r.SweptBlobs = nil },
		"too many swept blobs": func(r *BlobSweepRecordV1) {
			r.SweptBlobs = make([]SweptBlobV1, MaxSweptBlobs+1)
			for i := range r.SweptBlobs {
				r.SweptBlobs[i] = SweptBlobV1{Digest: strings.Repeat("0", 60) + padHex(i), Signal: "orphaned", RetiredAt: 1_700_000_000}
			}
		},
		"unsorted swept blobs": func(r *BlobSweepRecordV1) {
			r.SweptBlobs = []SweptBlobV1{
				{Digest: hexID('f'), Signal: "orphaned", RetiredAt: 1},
				{Digest: hexID('e'), Signal: "orphaned", RetiredAt: 1},
			}
		},
		"duplicate swept blobs": func(r *BlobSweepRecordV1) {
			r.SweptBlobs = []SweptBlobV1{
				{Digest: hexID('e'), Signal: "orphaned", RetiredAt: 1},
				{Digest: hexID('e'), Signal: "orphaned", RetiredAt: 1},
			}
		},
		"invalid digest": func(r *BlobSweepRecordV1) {
			r.SweptBlobs[0].Digest = "short"
		},
		"invalid signal": func(r *BlobSweepRecordV1) {
			r.SweptBlobs[0].Signal = "unknown"
		},
		"unset retired_at": func(r *BlobSweepRecordV1) {
			r.SweptBlobs[0].RetiredAt = 0
		},
		"negative retired_at": func(r *BlobSweepRecordV1) {
			r.SweptBlobs[0].RetiredAt = -1
		},
		"grace too low":     func(r *BlobSweepRecordV1) { r.GraceSeconds = 0 },
		"unset swept_at":    func(r *BlobSweepRecordV1) { r.SweptAt = 0 },
		"negative swept_at": func(r *BlobSweepRecordV1) { r.SweptAt = -1 },
		"wrong schema":      func(r *BlobSweepRecordV1) { r.Schema = "manifest.blob-sweep-record.v2" },
		"repository is not a coordinate": func(r *BlobSweepRecordV1) {
			r.Repository = "manifest"
		},
		"policy pin is not an event id": func(r *BlobSweepRecordV1) {
			r.RetentionPolicyEventID = "nope"
		},
		"generation not hex": func(r *BlobSweepRecordV1) {
			r.UnreferencedAsOfGeneration = "nope"
		},
		"corpus digest not hex": func(r *BlobSweepRecordV1) {
			r.CorpusInputSetDigest = "short"
		},
	} {
		record := validBlobSweepRecord()
		mutate(&record)
		if err := ValidateBlobSweepRecordV1(record); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestBlobSweepRecordOperationBindsToItsEnvelope(t *testing.T) {
	record := validBlobSweepRecord()
	policy := "30910:" + hexID('a') + ":policy:" + record.Repository + ":current"
	operation, err := BuildBlobSweepRecordOperation(record, policy, hexID('b'))
	if err != nil {
		t.Fatal(err)
	}
	if operation.Domain != DomainRetention || operation.Op != OpRetentionBlobSweep {
		t.Fatalf("operation=%+v", operation)
	}
	if operation.TaskID != "" {
		t.Fatal("the envelope names a task")
	}
	tampered := operation
	tampered.Repository = "30617:" + hexID('9') + ":other"
	if _, _, err := CanonicalBlobSweepRecordPayload(&tampered); err == nil {
		t.Fatal("an envelope naming a different repository than its payload was accepted")
	}
	withTask := operation
	withTask.TaskID = "task-1"
	if _, _, err := CanonicalBlobSweepRecordPayload(&withTask); err == nil {
		t.Fatal("a task-scoped blob sweep record was accepted")
	}
}
