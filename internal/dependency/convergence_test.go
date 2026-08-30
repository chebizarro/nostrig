package dependency

import (
	"context"
	"encoding/json"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestReadinessConvergesAcrossInputPermutationsAndRepeatedEvaluation(t *testing.T) {
	policy := mustPolicy(t)
	at := time.Unix(1_700_000_000, 123).UTC()
	base := readinessSnapshot(policy,
		readinessTask("ready", protocol.StatusUnstarted),
		readinessTask("blocked", protocol.StatusUnstarted),
		readinessTask("child-gate", protocol.StatusUnstarted),
		readinessTask("done", protocol.StatusCompleted),
		readinessTask("open", protocol.StatusStarted),
	)
	base.Edges = []GraphEdge{
		gateEdge("block-open", "blocked", RelationBlocks, "open", GateNone, `{}`),
		gateEdge("child-open", "child-gate", RelationBlocks, "open", GateAnyChild, `{"gate_id":"children"}`),
		gateEdge("child-done", "child-gate", RelationBlocks, "done", GateAnyChild, `{"gate_id":"children"}`),
		gateEdge("advisory", "ready", RelationTracks, "missing", GateNone, `{}`),
	}
	base.Gaps = []GraphGap{{ID: "b", Relay: "wss://b", DetailsJSON: json.RawMessage(`{"b":2}`)}, {ID: "a", Relay: "wss://a", DetailsJSON: json.RawMessage(`{"a":1}`)}}

	var expected []byte
	for seed := int64(0); seed < 32; seed++ {
		snapshot := base
		snapshot.Tasks = append([]GraphTask(nil), base.Tasks...)
		snapshot.Edges = append([]GraphEdge(nil), base.Edges...)
		snapshot.Gaps = append([]GraphGap(nil), base.Gaps...)
		random := rand.New(rand.NewSource(seed))
		random.Shuffle(len(snapshot.Tasks), func(i, j int) { snapshot.Tasks[i], snapshot.Tasks[j] = snapshot.Tasks[j], snapshot.Tasks[i] })
		random.Shuffle(len(snapshot.Edges), func(i, j int) { snapshot.Edges[i], snapshot.Edges[j] = snapshot.Edges[j], snapshot.Edges[i] })
		random.Shuffle(len(snapshot.Gaps), func(i, j int) { snapshot.Gaps[i], snapshot.Gaps[j] = snapshot.Gaps[j], snapshot.Gaps[i] })
		result, err := readinessEngine(snapshot, policy).Evaluate(context.Background(), ReadinessRequest{
			Repository: testRepository, At: at, TaskIDs: []string{"ready", "child-gate", "blocked", "ready"},
		})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if expected == nil {
			expected = body
		} else if string(body) != string(expected) {
			t.Fatalf("seed %d diverged\nwant %s\n got %s", seed, expected, body)
		}
	}

	engine := readinessEngine(base, policy)
	first, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at})
	if err != nil {
		t.Fatal(err)
	}
	second, err := engine.Evaluate(context.Background(), ReadinessRequest{Repository: testRepository, At: at})
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("repeated evaluation diverged\n%s\n%s", firstJSON, secondJSON)
	}
}

func TestEngineIsSafeForConcurrentEvaluation(t *testing.T) {
	policy := mustPolicy(t)
	snapshot := readinessSnapshot(policy,
		readinessTask("source", protocol.StatusUnstarted),
		readinessTask("done", protocol.StatusCompleted),
	)
	snapshot.Edges = []GraphEdge{gateEdge("edge", "source", RelationBlocks, "done", GateAllChild, `{"gate_id":"children"}`)}
	engine := readinessEngine(snapshot, policy)
	request := ReadinessRequest{Repository: testRepository, At: time.Unix(100, 0).UTC()}

	const workers = 16
	outputs := make([]string, workers)
	errorsFound := make([]error, workers)
	var wait sync.WaitGroup
	wait.Add(workers)
	for index := 0; index < workers; index++ {
		go func(index int) {
			defer wait.Done()
			result, err := engine.Evaluate(context.Background(), request)
			errorsFound[index] = err
			if err == nil {
				body, marshalErr := json.Marshal(result)
				errorsFound[index] = marshalErr
				outputs[index] = string(body)
			}
		}(index)
	}
	wait.Wait()
	for index := range outputs {
		if errorsFound[index] != nil {
			t.Fatalf("worker %d: %v", index, errorsFound[index])
		}
		if outputs[index] != outputs[0] {
			t.Fatalf("worker %d diverged", index)
		}
	}
}
