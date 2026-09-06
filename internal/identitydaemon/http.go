package identitydaemon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	gonostr "fiatjaf.com/nostr"
)

// Handler exposes only the bridge ceremony. It creates no login cookie or web
// session: successful OIDC identification merely queues a caller-signed bind.
func (r *Runtime) Handler() http.Handler {
	mux := http.NewServeMux()
	if r.scim != nil {
		mux.Handle("/scim/", r.scim.Handler())
	}
	mux.HandleFunc("POST /v1/identity/bind/start", func(w http.ResponseWriter, req *http.Request) {
		var event json.RawMessage
		d := json.NewDecoder(io.LimitReader(req.Body, 128<<10))
		d.DisallowUnknownFields()
		var body struct {
			ChallengeEvent json.RawMessage `json:"challenge_event"`
		}
		if d.Decode(&body) != nil || len(body.ChallengeEvent) == 0 {
			writeHTTPError(w, http.StatusBadRequest, errors.New("a signed challenge_event is required"))
			return
		}
		event = body.ChallengeEvent
		var nostrEvent gonostr.Event
		if json.Unmarshal(event, &nostrEvent) != nil {
			writeHTTPError(w, http.StatusBadRequest, errors.New("challenge_event is invalid"))
			return
		}
		result, err := r.Begin(req.Context(), &nostrEvent)
		if err != nil {
			writeHTTPError(w, http.StatusUnauthorized, err)
			return
		}
		writeHTTPJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, req *http.Request) {
		binding, err := r.Callback(req.Context(), req.URL.Query().Get("state"), req.URL.Query().Get("code"))
		if err != nil {
			writeHTTPError(w, http.StatusUnauthorized, err)
			return
		}
		writeHTTPJSON(w, http.StatusAccepted, map[string]any{"schema": "manifest.identity-daemon-result.v1", "status": "binding-submitted", "subject_hash": binding.SubjectHash, "pubkey": binding.PubKey})
	})
	return mux
}

func writeHTTPError(w http.ResponseWriter, status int, err error) {
	writeHTTPJSON(w, status, map[string]any{"schema": "manifest.identity-daemon-error.v1", "error": err.Error()})
}
func writeHTTPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
