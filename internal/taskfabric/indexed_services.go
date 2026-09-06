package taskfabric

import (
	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/viewquery"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// IndexedReadServices are the readers one index store provides.
//
// They are returned rather than only attached because a caller that also
// prepares mutations must take its compare-and-swap basis from the same reader
// the read surface answers from: a get and the update that follows it cannot be
// allowed to see different revisions.
type IndexedReadServices struct {
	Store             indexstore.Store
	Projects          IndexstoreProjectStateRepository
	Customers         IndexstoreCustomerStateRepository
	Conversations     IndexstoreConversationStateRepository
	SLAPolicies       IndexstoreSLAPolicyStateRepository
	Identities        IndexstoreIdentityStateRepository
	RoutingRules      IndexstoreRoutingRulesStateRepository
	Cycles            IndexstoreCycleStateRepository
	SavedViews        IndexstoreSavedViewStateRepository
	Dashboards        IndexstoreDashboardStateRepository
	AppRegistrations  IndexstoreAppRegistrationStateRepository
	ViewIntents       IndexstoreViewUserIntentStateRepository
	Intakes           IndexstoreIntakeStateRepository
	Templates         IndexstoreTemplateStateRepository
	Workflows         IndexstoreWorkflowConfigurationStateRepository
	NotificationState IndexstoreNotificationStateRepository
	SavedViewRunner   viewquery.Runner
}

// AttachIndexedReadServices attaches every read service one index store
// provides to a handler.
//
// It exists so the coordinator and the integration API answer reads from
// exactly one composition. Copying this wiring into a second binary is how a
// read comes to behave differently depending on which process served it --
// which is precisely the divergence the facade is not allowed to introduce.
func AttachIndexedReadServices(handler *Handler, store indexstore.Store) IndexedReadServices {
	services := IndexedReadServices{
		Store:             store,
		Projects:          IndexstoreProjectStateRepository{Store: store},
		Customers:         IndexstoreCustomerStateRepository{Store: store},
		Conversations:     IndexstoreConversationStateRepository{Store: store},
		SLAPolicies:       IndexstoreSLAPolicyStateRepository{Store: store},
		Identities:        IndexstoreIdentityStateRepository{Store: store},
		RoutingRules:      IndexstoreRoutingRulesStateRepository{Store: store},
		Cycles:            IndexstoreCycleStateRepository{Store: store},
		SavedViews:        IndexstoreSavedViewStateRepository{Store: store},
		Dashboards:        IndexstoreDashboardStateRepository{Store: store},
		AppRegistrations:  IndexstoreAppRegistrationStateRepository{Store: store},
		ViewIntents:       IndexstoreViewUserIntentStateRepository{Store: store},
		Intakes:           IndexstoreIntakeStateRepository{Store: store},
		Templates:         IndexstoreTemplateStateRepository{Store: store},
		Workflows:         IndexstoreWorkflowConfigurationStateRepository{Store: store},
		NotificationState: IndexstoreNotificationStateRepository{Store: store},
		SavedViewRunner:   viewquery.Runner{Store: store},
	}
	if handler == nil || store == nil {
		return services
	}
	handler.TaskReads = store
	handler.Projects = services.Projects
	handler.Customers = services.Customers
	handler.Conversations = services.Conversations
	handler.SLAPolicies = services.SLAPolicies
	handler.Identities = services.Identities
	handler.RoutingRules = services.RoutingRules
	handler.ProjectGraph = project.IndexStoreSnapshotSource{Store: store}
	handler.Cycles = services.Cycles
	handler.SavedViews = services.SavedViews
	handler.Dashboards = services.Dashboards
	handler.Apps = services.AppRegistrations
	handler.ViewIntents = services.ViewIntents
	handler.Intakes = services.Intakes
	handler.Templates = services.Templates
	handler.WorkflowConfigurations = services.Workflows
	handler.NotificationState = services.NotificationState
	handler.Inboxes = IndexstoreInboxAssembler{Store: store}
	handler.TeamPolicyQueries = &teampolicy.ReadService{Store: store}
	// The runner both executes a view and derives membership evidence between
	// two generations. One runner serves both so a run and a delta can never be
	// taken against different index state.
	handler.SavedViewRuns, handler.SavedViewDeltas = services.SavedViewRunner, services.SavedViewRunner
	// A resolver that cannot be built leaves its reader nil, and a nil reader
	// refuses rather than reporting that a repository has nothing.
	if resolver, err := project.NewResolver(store); err == nil {
		handler.ProjectResolver = resolver
	}
	if resolver, err := cycle.NewResolver(store); err == nil {
		handler.CycleResolver = resolver
	}
	if resolver, err := workflow.NewResolver(store); err == nil {
		handler.WorkflowResolver = resolver
	}
	return services
}
