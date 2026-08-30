package materializer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"math/rand"
	"sort"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func FuzzMixedOperationPermutationConvergence(f *testing.F) {
	f.Add([]byte("manifest"))
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte("causal-or-set-dots"))
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 256 {
			input = input[:256]
		}
		titleValue, _ := json.Marshal("fuzz-" + string(input))
		title := scalarSetEvent(t, "f-title", 10, "title", string(titleValue))
		lifecycle := payloadEvent(t, "f-lifecycle", 20, protocol.DomainTask, protocol.OpLifecycleTransition,
			LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
		descriptionParent := title.ID.Hex()
		if len(input) > 0 && input[0]&1 == 1 {
			descriptionParent = lifecycle.ID.Hex()
		}
		descriptionValue, _ := json.Marshal(string(input))
		description := scalarSetEvent(t, "f-description", 20, "description", string(descriptionValue), descriptionParent)
		left := setAddEvent(t, "f-set-left", 30, "labels", "fuzz", `"left"`, lifecycle.ID.Hex())
		right := setAddEvent(t, "f-set-right", 30, "labels", "fuzz", `"right"`, lifecycle.ID.Hex())
		observed, removeParents := []string{left.ID.Hex()}, []string{left.ID.Hex()}
		if len(input) > 1 && input[1]&1 == 1 {
			observed, removeParents = []string{left.ID.Hex(), right.ID.Hex()}, []string{left.ID.Hex(), right.ID.Hex()}
			sort.Strings(observed)
			sort.Strings(removeParents)
		}
		remove := setRemoveEvent(t, "f-set-remove", 40, "labels", "fuzz", observed, removeParents)
		edge := dependencyAddEvent(t, "f-edge", 30, protocol.DependencyEdge{
			ID: "fuzz-edge", Source: testCoordinate(t).TaskID, Target: "task-fuzz", Type: "blocks",
		}, description.ID.Hex())
		events := []*gonostr.Event{title, lifecycle, description, left, right, remove, edge}
		baseline := replayView(t, events, 0)
		permutation := append([]*gonostr.Event(nil), events...)
		digest := sha256.Sum256(input)
		rng := newDeterministicRand(digest[:])
		rng.Shuffle(len(permutation), func(i, j int) { permutation[i], permutation[j] = permutation[j], permutation[i] })
		requireEquivalentView(t, baseline, replayView(t, permutation, 2), "fuzzed operation order")
	})
}

func FuzzReplayBasisEncodeDecode(f *testing.F) {
	f.Add(byte(0), []byte("valid"))
	f.Add(byte(1), []byte("version"))
	f.Add(byte(2), []byte("coordinate"))
	f.Add(byte(3), []byte("node"))
	f.Fuzz(func(t *testing.T, selector byte, payload []byte) {
		if len(payload) > 128 {
			payload = payload[:128]
		}
		full, _, _ := publishableHistory(t)
		checkpoint, err := full.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		basis, err := full.ExportReplayBasis()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(basis)
		if err != nil {
			t.Fatal(err)
		}
		var decoded ReplayBasis
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		mutation := selector % 5
		switch mutation {
		case 1:
			decoded.Version += string(payload) + "x"
		case 2:
			decoded.Coordinate.TaskID += string(payload) + "x"
		case 3:
			decoded.CheckpointDigest = "corrupt"
		case 4:
			if len(decoded.Nodes) != 0 {
				decoded.Nodes[0].Fingerprint = "corrupt"
			}
		}
		restored, restoreErr := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), &decoded, allowMutation())
		if mutation != 0 {
			if restoreErr == nil {
				t.Fatal("corrupted replay basis was accepted")
			}
			return
		}
		if restoreErr != nil {
			t.Fatal(restoreErr)
		}
		requireEquivalentView(t, viewOfMaterializer(t, full), viewOfMaterializer(t, restored), "replay basis JSON round trip")
	})
}

func newDeterministicRand(seed []byte) *rand.Rand {
	var bytes [8]byte
	copy(bytes[:], seed)
	return rand.New(rand.NewSource(int64(binary.LittleEndian.Uint64(bytes[:]))))
}
