package materializer

import (
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type operationNode struct {
	context       OperationContext
	fingerprint   string
	parents       []string
	ancestors     map[string]struct{}
	authority     AuthorizationDecision
	trustedReplay bool
}

type pendingRecord struct {
	event       *gonostr.Event
	context     OperationContext
	authority   AuthorizationDecision
	fingerprint string
}

type rejectedRecord struct {
	fingerprint string
	rejection   Rejection
}

func (m *TaskMaterializer) newNode(context OperationContext, fingerprint string, authority AuthorizationDecision, trustedReplay bool) *operationNode {
	ancestors := make(map[string]struct{})
	for _, parentID := range context.Operation.Parents {
		ancestors[parentID] = struct{}{}
		if parent := m.nodes[parentID]; parent != nil {
			for ancestorID := range parent.ancestors {
				ancestors[ancestorID] = struct{}{}
			}
		}
	}
	return &operationNode{
		context: cloneContext(context), fingerprint: fingerprint,
		parents: append([]string(nil), context.Operation.Parents...), ancestors: ancestors,
		authority: cloneAuthorization(authority), trustedReplay: trustedReplay,
	}
}

func (m *TaskMaterializer) missingParents(parents []string) []string {
	missing := make([]string, 0)
	for _, parentID := range parents {
		if _, exists := m.nodes[parentID]; exists {
			continue
		}
		if _, seed := m.seedAnchors[parentID]; seed {
			continue
		}
		missing = append(missing, parentID)
	}
	return missing
}

func (m *TaskMaterializer) validateSeedCoverage(node *operationNode) *Rejection {
	if !m.boundedRestore || len(m.seedAnchors) == 0 {
		return nil
	}
	for seed := range m.seedAnchors {
		if _, covered := node.ancestors[seed]; !covered {
			rejection := reject(CodeInvalidCausalReference, false, "operation does not cover checkpoint frontier member %s", seed)
			return &rejection
		}
	}
	return nil
}

func (m *TaskMaterializer) validateSeedProvenance(operation protocol.Operation) *Rejection {
	if !m.boundedRestore {
		return nil
	}
	if operation.Op == protocol.OpSetRemove {
		for _, dot := range operation.ObservedAdds {
			if m.nodes[dot] == nil {
				rejection := reject(CodeMissingSeedProvenance, true, "set add dot %s predates the checkpoint replay basis", dot)
				return &rejection
			}
		}
	}
	if operation.Op == protocol.OpCommentAppend {
		payload, _, err := protocol.CanonicalCommentAppendPayload(&operation)
		if err == nil {
			for _, commentID := range []string{payload.CommentID, payload.ParentID} {
				if commentID != "" && m.comments[commentID] == nil {
					rejection := reject(CodeMissingSeedProvenance, true, "comment create %s predates the checkpoint replay basis", commentID)
					return &rejection
				}
			}
		}
	}
	if operation.Op == protocol.OpDependencyRemove || operation.Op == protocol.OpDependencyAdd {
		edgeID := operation.EdgeID
		if operation.Edge != nil {
			edgeID = operation.Edge.ID
		}
		if m.dependencies[edgeID] == nil {
			for _, dependency := range m.baseTask.Dependencies {
				if dependency.EdgeID == edgeID {
					rejection := reject(CodeMissingSeedProvenance, true, "dependency edge %s predates the checkpoint replay basis", edgeID)
					return &rejection
				}
			}
		}
	}
	return nil
}

func (m *TaskMaterializer) rejectedParent(parents []string) (string, bool) {
	for _, parentID := range parents {
		if _, rejected := m.rejected[parentID]; rejected {
			return parentID, true
		}
	}
	return "", false
}

func causalReferences(operation protocol.Operation) []string {
	references := append([]string(nil), operation.Parents...)
	if operation.Op == protocol.OpSetRemove {
		references = append(references, operation.ObservedAdds...)
	}
	sort.Strings(references)
	output := references[:0]
	for _, reference := range references {
		if len(output) == 0 || output[len(output)-1] != reference {
			output = append(output, reference)
		}
	}
	return output
}

func (m *TaskMaterializer) missingReferences(operation protocol.Operation) []string {
	return m.missingParents(causalReferences(operation))
}

func (m *TaskMaterializer) rejectedReference(operation protocol.Operation) (string, bool) {
	return m.rejectedParent(causalReferences(operation))
}

func (m *TaskMaterializer) updateFrontier(node *operationNode) {
	frontier := make([]string, 0, len(m.frontier)+1)
	for _, eventID := range m.frontier {
		if _, ancestor := node.ancestors[eventID]; !ancestor {
			frontier = append(frontier, eventID)
		}
	}
	frontier = append(frontier, node.context.EventID)
	sort.Strings(frontier)
	m.frontier = frontier
}

func (m *TaskMaterializer) wouldCreatePendingCycle(eventID string, parents []string) bool {
	seen := make(map[string]struct{})
	var reaches func(string) bool
	reaches = func(current string) bool {
		if current == eventID {
			return true
		}
		if _, visited := seen[current]; visited {
			return false
		}
		seen[current] = struct{}{}
		pending := m.pending[current]
		if pending == nil {
			return false
		}
		for _, parentID := range pending.context.Operation.Parents {
			if reaches(parentID) {
				return true
			}
		}
		return false
	}
	for _, parentID := range parents {
		if reaches(parentID) {
			return true
		}
	}
	return false
}

func sortPending(records []*pendingRecord) {
	sort.Slice(records, func(i, j int) bool {
		left, right := records[i].context, records[j].context
		if left.CreatedAt != right.CreatedAt {
			return left.CreatedAt < right.CreatedAt
		}
		return left.EventID < right.EventID
	})
}
