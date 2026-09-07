package identity

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The SCIM client half of the journey: an ordinary IdP-side provisioning client
// speaking the SCIM 2.0 surface the daemon serves.
//
// It is deliberately an HTTP client rather than a direct call into the service.
// Reflecting reality is the eighth claim, and "reflects reality" means what a
// provisioning client READS OVER THE WIRE, not what an internal method returns.

type scimResponse struct {
	code int
	body []byte
	etag string
}

func (r scimResponse) decode(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("decode SCIM response: %v (%s)", err, r.body)
	}
	return out
}

// identityExtension returns the manifest extension block, which is where the
// binding and grant states this journey asserts on live.
func (r scimResponse) identityExtension(t *testing.T) map[string]any {
	t.Helper()
	body := r.decode(t)
	extension, ok := body["urn:manifest:params:scim:schemas:extension:identity:2.0:User"].(map[string]any)
	if !ok {
		t.Fatalf("SCIM user carries no identity extension: %s", r.body)
	}
	return extension
}

func (f *fixture) scim(method, path string, body any, etag string) scimResponse {
	f.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/scim+json")
	request.Header.Set("Authorization", "Bearer "+f.scimBearer)
	if etag != "" {
		request.Header.Set("If-Match", etag)
	}
	recorder := httptest.NewRecorder()
	f.scimService.Handler().ServeHTTP(recorder, request)
	return scimResponse{code: recorder.Code, body: recorder.Body.Bytes(), etag: recorder.Header().Get("ETag")}
}

// scimUser reads one user back the way a provisioning client would.
func (f *fixture) scimUser(id string) scimResponse {
	f.t.Helper()
	response := f.scim(http.MethodGet, "/scim/v2/Users/"+id, nil, "")
	if response.code != http.StatusOK {
		f.t.Fatalf("SCIM read user %s: %d %s", id, response.code, response.body)
	}
	return response
}

// requireSCIMState asserts what the SCIM resource says about a user, which is
// claim 8: the resource reflects MATERIALIZED state, never an acknowledgement.
func (f *fixture) requireSCIMState(step, id, binding, grants string) {
	f.t.Helper()
	extension := f.scimUser(id).identityExtension(f.t)
	if got, _ := extension["binding"].(string); got != binding {
		f.t.Fatalf("%s: SCIM binding=%q want %q", step, got, binding)
	}
	if got, _ := extension["grants"].(string); got != grants {
		f.t.Fatalf("%s: SCIM grants=%q want %q", step, got, grants)
	}
}
