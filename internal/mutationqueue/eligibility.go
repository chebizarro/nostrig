package mutationqueue

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// CheckEligibility reports whether a CLI operation and its parameters may be
// queued offline.
//
// The decision is delegated to the taskfabric method registry rather than
// duplicated here. The registry is the only authoritative mapping from a stable
// CLI operation to a ContextVM method and its mutation behaviour, so a queue
// package that kept its own allowlist would drift the moment a method changed.
func CheckEligibility(operation string, params map[string]any) error {
	return taskfabric.QueueEligibilityForCLIOperation(operation, params)
}

// IneligibleError reports whether an error is an offline-queue refusal.
func IneligibleError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, taskfabric.ErrQueueIneligible)
}

var (
	descriptorOnce  sync.Once
	descriptorIndex map[string]taskfabric.MethodDescriptor
)

func descriptorFor(operation string) (taskfabric.MethodDescriptor, bool) {
	descriptorOnce.Do(func() {
		descriptors := taskfabric.MethodDescriptors()
		descriptorIndex = make(map[string]taskfabric.MethodDescriptor, len(descriptors))
		for _, descriptor := range descriptors {
			if descriptor.CLIOperation == "" {
				continue
			}
			descriptorIndex[descriptor.CLIOperation] = descriptor
		}
	})
	descriptor, ok := descriptorIndex[strings.TrimSpace(operation)]
	return descriptor, ok
}

// ResourceFor derives the reconciliation target of a queueable mutation.
//
// It reads the mutation kind from the registry so the queue cannot invent a
// resource classification the method surface does not declare, and it records
// the index keys a later flush uses to prove materialization.
func ResourceFor(operation string, params map[string]any) (MutationResource, error) {
	descriptor, ok := descriptorFor(operation)
	if !ok {
		return MutationResource{}, fmt.Errorf("%w: unknown CLI operation %q", ErrIntegrity, operation)
	}
	resource := MutationResource{Kind: string(descriptor.Mutation)}
	switch descriptor.Mutation {
	case taskfabric.MutationTask, taskfabric.MutationComment:
		taskID := stringParam(params, "task_id")
		if taskID == "" {
			return MutationResource{}, fmt.Errorf("%w: %s requires task_id", ErrIntegrity, operation)
		}
		resource.ResourceID = taskID
		resource.IndexKeys = []string{"task:" + taskID}
	case taskfabric.MutationMemory:
		identifier := stringParam(params, "identifier")
		resource.ResourceID = identifier
		if identifier != "" {
			resource.IndexKeys = []string{"memory:" + identifier}
		}
	default:
		return MutationResource{}, fmt.Errorf("%w: mutation kind %q is not queueable",
			ErrIntegrity, descriptor.Mutation)
	}
	return resource, nil
}

func stringParam(params map[string]any, key string) string {
	value, ok := params[key]
	if !ok || value == nil {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}
