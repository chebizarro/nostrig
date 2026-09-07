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
		nostrEvent, err := decodeChallengeEventBody(req)
		if err != nil {
			writeHTTPError(w, http.StatusBadRequest, err)
			return
		}
		result, err := r.Begin(req.Context(), nostrEvent)
		if err != nil {
			writeHTTPError(w, http.StatusUnauthorized, err)
			return
		}
		writeHTTPJSON(w, http.StatusOK, result)
	})
	// The SAML endpoints are mounted only when SAML is configured, so a
	// daemon without it serves exactly the routes it served before.
	if r.saml != nil {
		mux.HandleFunc("POST /v1/identity/bind/saml/start", func(w http.ResponseWriter, req *http.Request) {
			event, err := decodeChallengeEventBody(req)
			if err != nil {
				writeHTTPError(w, http.StatusBadRequest, err)
				return
			}
			result, err := r.BeginSAML(req.Context(), event)
			if err != nil {
				writeHTTPError(w, http.StatusUnauthorized, err)
				return
			}
			writeHTTPJSON(w, http.StatusOK, result)
		})
		mux.HandleFunc("POST /saml/acs", func(w http.ResponseWriter, req *http.Request) {
			req.Body = http.MaxBytesReader(w, req.Body, 4*MaxSAMLAssertionBytes)
			if err := req.ParseForm(); err != nil {
				writeHTTPError(w, http.StatusBadRequest, errors.New("SAML assertion form is invalid"))
				return
			}
			// RelayState carries the flow state. It is the correlation value,
			// never a credential: it names a flow row whose challenge is
			// re-verified before anything else is believed.
			assertion, err := DecodeSAMLAssertionPayload(req.PostFormValue("SAMLResponse"))
			if err != nil {
				writeHTTPError(w, http.StatusBadRequest, err)
				return
			}
			binding, err := r.CallbackSAML(req.Context(), req.PostFormValue("RelayState"), assertion)
			if err != nil {
				writeHTTPError(w, http.StatusUnauthorized, err)
				return
			}
			writeHTTPJSON(w, http.StatusAccepted, map[string]any{"schema": "manifest.identity-daemon-result.v1", "status": "binding-submitted", "subject_hash": binding.SubjectHash, "pubkey": binding.PubKey})
		})
	}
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

// decodeChallengeEventBody reads the signed challenge event both bind-start
// endpoints take. Sharing it keeps the SAML entry point from drifting into a
// second, more permissive reading of the same request body.
func decodeChallengeEventBody(req *http.Request) (*gonostr.Event, error) {
	decoder := json.NewDecoder(io.LimitReader(req.Body, 128<<10))
	decoder.DisallowUnknownFields()
	var body struct {
		ChallengeEvent json.RawMessage `json:"challenge_event"`
	}
	if decoder.Decode(&body) != nil || len(body.ChallengeEvent) == 0 {
		return nil, errors.New("a signed challenge_event is required")
	}
	var event gonostr.Event
	if json.Unmarshal(body.ChallengeEvent, &event) != nil {
		return nil, errors.New("challenge_event is invalid")
	}
	return &event, nil
}
