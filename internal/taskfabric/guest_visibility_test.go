package taskfabric

import "testing"

func TestGuestRoleIsClosedToExplicitTaskProjectReadsAndComments(t *testing.T) {
	allowed := map[string]bool{
		"task/get": true, "task/list": true, "task/search": true, "task/comment-add": true,
		"project/get": true, "project/list": true,
	}
	for _, descriptor := range methodRegistry {
		got := containsRole(descriptor.AllowedRoles, RoleGuest)
		if got != allowed[descriptor.Name] {
			t.Errorf("guest registry admission %s=%v want %v", descriptor.Name, got, allowed[descriptor.Name])
		}
	}
	// This table is the disclosure matrix: each family must refuse before its
	// dispatcher can load rows or compute a count.
	for surface, method := range map[string]string{
		"cycles": "cycle/list", "saved views": "view/list", "dashboards": "dashboard/list",
		"customers": "customer/create", "intake": "intake/list", "triage": "triage/accept",
		"administration": "grant/list", "analytics and reports": "project/rollup",
		"exports": "task/history", "roadmaps": "roadmap/list",
	} {
		descriptor, ok := methodDescriptor(method)
		if !ok {
			t.Fatalf("%s matrix method %s is not registered", surface, method)
		}
		if containsRole(descriptor.AllowedRoles, RoleGuest) {
			t.Errorf("guest can reach %s through %s", surface, method)
		}
	}
}

func TestGuestRoleCannotEnterLegacyStaticAuthorization(t *testing.T) {
	if validRole(RoleGuest) {
		t.Fatal("guest role entered local ACL authorization; it must come only from signed grants")
	}
}
