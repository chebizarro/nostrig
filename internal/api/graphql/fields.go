package graphql

import "sort"

// QueryFieldMethods maps every root Query field this facade serves onto the
// canonical registry method it authorizes against.
//
// It is published as part of the method manifest because, without it, a client
// holding an installation cannot tell which of its admitted methods this API
// actually SERVES. The registry admits more methods than the GraphQL surface
// exposes fields for -- an app installed with a profile whose methods have no
// field here can authorize perfectly and still find nothing to call -- and a
// contract that left that implicit would be a contract that misleads.
//
// The map is declared rather than reflected, and a behavioural test executes
// every field and asserts the authorizer was asked about exactly the method
// named here. That is stronger than parsing the resolver source: it proves what
// the running server does, not what its code looks like.
//
// The two catalog fields are deliberately absent. They are this API's own
// contract rather than a repository read, so they authorize against no registry
// method at all.
func QueryFieldMethods() map[string]string {
	return map[string]string{
		"task":          "task/get",
		"tasks":         "task/list",
		"comments":      "task/get",
		"search":        "task/search",
		"taskHistory":   "task/history",
		"taskConflicts": "task/get",
		"taskGraph":     "task/graph",
		"project":       "project/get",
		"projects":      "project/list",
		"initiatives":   "initiative/list",
		"projectHealth": "project/health-list",
		"projectRollup": "project/rollup",
		"roadmap":       "roadmap/list",

		"inbox":                   "inbox/list",
		"notificationPreferences": "notify-prefs/get",

		"cycle":   "cycle/get",
		"cycles":  "cycle/list",
		"view":    "view/get",
		"views":   "view/list",
		"viewRun": "view/run",
		"intake":  "intake/show",
		"intakes": "intake/list",
	}
}

// QueryFieldsForMethod lists every root field that reaches one method, sorted.
// Several fields can share a method -- a task, its comments, and its conflicts
// are all task/get -- so the relationship is one method to many fields.
func QueryFieldsForMethod(method string) []string {
	var fields []string
	for field, candidate := range QueryFieldMethods() {
		if candidate == method {
			fields = append(fields, field)
		}
	}
	sort.Strings(fields)
	return fields
}
