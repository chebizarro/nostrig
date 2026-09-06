package taskfabric

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// This purity guard makes the identification/authorization boundary reviewable:
// normal method and grant resolution may not import or call binding projections.
func TestAuthorizationResolutionDoesNotConsultIdentityBindings(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(here), "..", ".."))
	paths := []string{
		filepath.Join(filepath.Dir(here), "signed_authz.go"),
		filepath.Join(root, "internal", "teampolicy", "resolver.go"),
		filepath.Join(root, "internal", "coordination", "authorizer.go"),
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		for _, forbidden := range []string{"IdentityBinding(", "ListIdentityBindings(", "IdentityBindingRevision("} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("authorization path %s consults identity bindings through %s", path, forbidden)
			}
		}
	}
}
