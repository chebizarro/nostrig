package taskfabric

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ProjectedReadRequest is one authorized, non-mutating read of the local
// projection.
//
// Caller is the resolved root principal, never a parameter a caller supplies.
// Every visibility rule in this package -- personal saved views, intake
// quarantine -- decides against it, so a caller-supplied identity here would be
// the whole disclosure those rules exist to prevent.
type ProjectionVisibility struct {
	TaskRestricted    bool
	ProjectRestricted bool
	TaskIDs           []string
	ProjectIDs        []string
}

type ProjectedReadRequest struct {
	Method     string
	Params     map[string]any
	Caller     string
	At         time.Time
	Visibility ProjectionVisibility
}

// ProjectedReadService exposes the read half of the ContextVM method surface to
// in-process consumers that are not relay subscribers.
//
// It exists so an HTTP facade can answer a query without reimplementing the
// dispatchers that own visibility and completeness. It is deliberately not an
// authorization boundary: it refuses anything that is not a canonical,
// non-mutating registry method, and the caller must have authorized the method
// itself before calling. Making it authorize would have produced a second
// authorization path over the same methods, which is exactly the fork this
// service exists to avoid.
type ProjectedReadService struct {
	Handler *Handler
}

// ErrProjectedReadUnsupported is the sentinel every gateway refusal wraps, so a
// caller can classify the refusal without matching on message text.
var ErrProjectedReadUnsupported = fmt.Errorf("method is not answerable through the projected read gateway")

// Execute answers one projected read.
func (s ProjectedReadService) Execute(ctx context.Context, request ProjectedReadRequest) (any, error) {
	if s.Handler == nil {
		return nil, fmt.Errorf("projected read service has no handler")
	}
	method := strings.TrimSpace(request.Method)
	if !CanonicalMethodName(method) {
		// An alias is a second spelling of a capability. Accepting one here
		// would let a caller address a method by a name no grant scope may
		// name, which is how an alias becomes a way around a scope.
		if _, alias := methodDescriptor(method); alias {
			return nil, fmt.Errorf("%w: %q is a registry alias; use the canonical method name", ErrProjectedReadUnsupported, method)
		}
		return nil, fmt.Errorf("%w: %q is not a registered method", ErrProjectedReadUnsupported, method)
	}
	descriptor, _ := methodDescriptor(method)
	if descriptor.Mutation != MutationNone {
		return nil, fmt.Errorf("%w: %q declares mutation %q", ErrProjectedReadUnsupported, method, descriptor.Mutation)
	}
	if err := validateProjectedReadParams(descriptor, request.Params); err != nil {
		return nil, err
	}
	at := request.At.UTC()
	if at.IsZero() {
		return nil, fmt.Errorf("projected read requires an explicit evaluation instant")
	}
	caller := strings.ToLower(strings.TrimSpace(request.Caller))
	params := request.Params
	if params == nil {
		params = map[string]any{}
	}
	switch descriptor.Handler {
	case handleTaskQuery:
		return s.Handler.dispatchTaskQuery(ctx, descriptor, params, request.Visibility)
	case handleProjectQuery:
		return s.Handler.dispatchProjectQuery(ctx, descriptor, params, request.Visibility)
	case handleRoadmapQuery:
		return s.Handler.dispatchRoadmapQuery(ctx, params, request.Visibility)
	case handleNotificationPreferencesQuery:
		// One principal's own notification state. The caller is the resolved root
		// principal and never a parameter, and the dispatcher refuses an `owner`
		// naming anybody else -- which is what keeps this gateway from becoming a
		// way to read somebody else's inbox through a facade.
		return s.Handler.dispatchNotificationPreferencesQuery(ctx, params, caller)
	case handleInboxQuery:
		return s.Handler.dispatchInboxQuery(ctx, params, caller, at)
	case handleCycleQuery:
		return s.Handler.dispatchCycleQuery(ctx, descriptor, params, at)
	case handleSavedViewQuery:
		return s.Handler.dispatchSavedViewQuery(ctx, descriptor, params, caller, at)
	case handleIntakeQuery:
		return s.Handler.dispatchIntakeQuery(ctx, descriptor, params, caller, at)
	default:
		// Fail closed. A read family whose dispatcher needs evidence this
		// gateway cannot supply -- the signed request event, for instance --
		// must be added deliberately rather than reached by falling through.
		return nil, fmt.Errorf("%w: %q", ErrProjectedReadUnsupported, method)
	}
}

// validateProjectedReadParams refuses a parameter the method does not declare.
//
// The descriptor is the only authoritative statement of what a method reads, so
// an undeclared parameter is one the dispatcher reads nowhere: accepted,
// answered, and silently ignored. That is the defect class the bd parameter
// rules already close on the mutation surface, closed here for reads.
func validateProjectedReadParams(descriptor MethodDescriptor, params map[string]any) error {
	declared := make(map[string]struct{}, len(descriptor.Parameters.Required)+len(descriptor.Parameters.Optional))
	for _, name := range descriptor.Parameters.Required {
		declared[name] = struct{}{}
	}
	for _, name := range descriptor.Parameters.Optional {
		declared[name] = struct{}{}
	}
	unknown := make([]string, 0, 4)
	for name := range params {
		if _, ok := declared[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) != 0 {
		sort.Strings(unknown)
		return fmt.Errorf("method %s does not declare parameter(s) %s", descriptor.Name, strings.Join(unknown, ", "))
	}
	for _, name := range descriptor.Parameters.Required {
		value, present := params[name]
		if !present || value == nil {
			return fmt.Errorf("method %s requires parameter %q", descriptor.Name, name)
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			return fmt.Errorf("method %s requires parameter %q", descriptor.Name, name)
		}
	}
	return nil
}

// ProjectedReadMethods lists, in canonical order, every registry method this
// gateway answers. It is derived from the registry rather than restated, so a
// method that stops being answerable cannot keep being advertised.
func ProjectedReadMethods() []string {
	answered := map[methodHandler]bool{
		handleTaskQuery: true, handleProjectQuery: true, handleRoadmapQuery: true,
		handleCycleQuery: true, handleSavedViewQuery: true, handleIntakeQuery: true,
		handleNotificationPreferencesQuery: true, handleInboxQuery: true,
	}
	out := make([]string, 0, 24)
	for _, descriptor := range methodRegistry {
		if descriptor.Mutation != MutationNone || !answered[descriptor.Handler] {
			continue
		}
		out = append(out, descriptor.Name)
	}
	sort.Strings(out)
	return out
}
