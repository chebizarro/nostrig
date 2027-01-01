package blobretention

import (
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func BuildSweepRecord(plan Plan, graceSeconds int64) (protocol.BlobSweepRecordV1, error) {
	if graceSeconds < protocol.MinBlobSweepGraceSeconds {
		graceSeconds = protocol.MinBlobSweepGraceSeconds
	}
	sweptBlobs := make([]protocol.SweptBlobV1, len(plan.Candidates))
	for i, c := range plan.Candidates {
		sweptBlobs[i] = protocol.SweptBlobV1{
			Digest:    c.Digest,
			Signal:    c.Signal,
			RetiredAt: c.RetiredAt,
		}
	}
	record := protocol.BlobSweepRecordV1{
		Schema:                     protocol.SchemaBlobSweepRecordV1,
		Repository:                 plan.Repository,
		RetentionPolicyEventID:     plan.RepositoryPolicyEventID,
		UnreferencedAsOfGeneration: plan.Generation,
		CorpusInputSetDigest:       plan.CorpusInputSetDigest,
		SweptBlobs:                 sweptBlobs,
		GraceSeconds:               graceSeconds,
		SweptAt:                    time.Now().UTC().Unix(),
	}
	return protocol.CanonicalBlobSweepRecordV1(record)
}

func RecomputeUnreferenced(inputs []InputEvent, digests []string) (stillUnreferenced []string, regainedCitation []string) {
	cited := make(map[string]int, len(digests))
	for _, digest := range digests {
		cited[digest] = 0
	}
	for _, input := range inputs {
		if input.Pruned {
			continue
		}
		if input.Payload == nil {
			continue
		}
		for _, a := range citedArtifacts(input.Payload) {
			if _, tracked := cited[a.digest]; tracked {
				cited[a.digest]++
			}
		}
	}
	for _, digest := range digests {
		if cited[digest] == 0 {
			stillUnreferenced = append(stillUnreferenced, digest)
		} else {
			regainedCitation = append(regainedCitation, digest)
		}
	}
	return stillUnreferenced, regainedCitation
}
