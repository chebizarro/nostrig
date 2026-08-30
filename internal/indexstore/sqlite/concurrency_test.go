package sqlite

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestConcurrentWritersAreSerialized(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	const writers = 16
	var wg sync.WaitGroup
	errorsChannel := make(chan error, writers)
	digests := make([]string, writers)
	for i := range writers {
		i := i
		raw := []byte(fmt.Sprintf("rejected-%d", i))
		digests[i] = indexstore.DigestBytes(raw)
		wg.Add(1)
		go func() {
			defer wg.Done()
			errorsChannel <- store.Write(ctx, func(tx indexstore.WriteTx) error {
				_, err := tx.PutRejectedInput(ctx, indexstore.RejectedInputRecord{
					RawDigest: digests[i], Raw: raw, RawLength: int64(len(raw)),
					Stage:    indexstore.RejectStageNIP01Signature,
					Reason:   indexstore.ReasonInvalidSignature,
					Encoding: indexstore.RawEncodingExactRelayWire, FirstSeen: time.Now().UTC(),
				})
				return err
			})
		}()
	}
	wg.Wait()
	close(errorsChannel)
	for err := range errorsChannel {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		for _, digest := range digests {
			if _, found, err := tx.RejectedInput(ctx, digest); err != nil || !found {
				return fmt.Errorf("rejected input %s: found=%v err=%w", digest, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadersKeepOldActiveGenerationDuringStagingWrite(t *testing.T) {
	store, err := Open(context.Background(), t.TempDir()+"/index.db", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
	oldGeneration := indexstore.GenerationRecord{
		Repository: "repo", GenerationID: "old", Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("old")), StartedAt: time.Now().UTC(),
	}
	newGeneration := oldGeneration
	newGeneration.GenerationID = "new"
	newGeneration.InputSetDigest = indexstore.DigestBytes([]byte("new"))
	oldTask := minimalTask(key, "old", "old")
	newTask := minimalTask(key, "new", "new")
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, oldGeneration); err != nil {
			return err
		}
		if err := tx.CreateGeneration(ctx, newGeneration); err != nil {
			return err
		}
		if _, err := tx.ReplaceTaskProjection(ctx, oldTask, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, "repo", "old", "")
	}); err != nil {
		t.Fatal(err)
	}

	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- store.Write(ctx, func(tx indexstore.WriteTx) error {
			if _, err := tx.ReplaceTaskProjection(ctx, newTask, 0); err != nil {
				return err
			}
			close(writeStarted)
			<-releaseWrite
			return nil
		})
	}()
	<-writeStarted
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, err := tx.ActiveGeneration(ctx, "repo")
		if err != nil || !found || active != "old" {
			return fmt.Errorf("active during staging = %q found=%v err=%w", active, found, err)
		}
		if _, found, err := tx.Task(ctx, key, "old"); err != nil || !found {
			return fmt.Errorf("old task during staging: found=%v err=%w", found, err)
		}
		if _, found, err := tx.Task(ctx, key, "new"); err != nil || found {
			return fmt.Errorf("uncommitted staging task visible: found=%v err=%w", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseWrite)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
}

func minimalTask(key indexstore.TaskKey, generation, value string) indexstore.TaskRecord {
	return indexstore.TaskRecord{
		Key: key, ProjectionGeneration: generation,
		CheckpointJSON:           []byte(fmt.Sprintf(`{"value":%q}`, value)),
		ReplayBasisJSON:          []byte(`{"version":"v1"}`),
		MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion:          "v3", MaterializerVersion: "m1",
	}
}
