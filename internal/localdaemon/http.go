package localdaemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
)

type healthEnvelope struct {
	Schema  string   `json:"schema"`
	OK      bool     `json:"ok"`
	Reasons []string `json:"reasons,omitempty"`
}

type Handler struct {
	status *Status
}

func NewHandler(status *Status) http.Handler {
	handler := &Handler{status: status}
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", handler.livez)
	mux.HandleFunc("/readyz", handler.readyz)
	mux.HandleFunc("/status", handler.daemonStatus)
	mux.HandleFunc("/metrics", handler.metrics)
	return mux
}

func (handler *Handler) livez(writer http.ResponseWriter, request *http.Request) {
	if !requireGET(writer, request) {
		return
	}
	snapshot := handler.status.Snapshot()
	code := http.StatusOK
	if !snapshot.Responsive {
		code = http.StatusServiceUnavailable
	}
	writeHTTPJSON(writer, code, healthEnvelope{Schema: "manifest.daemon-live.v1", OK: snapshot.Responsive})
}

func (handler *Handler) readyz(writer http.ResponseWriter, request *http.Request) {
	if !requireGET(writer, request) {
		return
	}
	_ = handler.status.Refresh(request.Context())
	snapshot := handler.status.Snapshot()
	code := http.StatusOK
	if !snapshot.Ready {
		code = http.StatusServiceUnavailable
	}
	writeHTTPJSON(writer, code, healthEnvelope{Schema: "manifest.daemon-ready.v1", OK: snapshot.Ready, Reasons: snapshot.ReadinessReasons})
}

func (handler *Handler) daemonStatus(writer http.ResponseWriter, request *http.Request) {
	if !requireGET(writer, request) {
		return
	}
	_ = handler.status.Refresh(request.Context())
	writeHTTPJSON(writer, http.StatusOK, handler.status.Snapshot())
}

func (handler *Handler) metrics(writer http.ResponseWriter, request *http.Request) {
	if !requireGET(writer, request) {
		return
	}
	_ = handler.status.Refresh(request.Context())
	snapshot := handler.status.Snapshot()
	var output bytes.Buffer
	metric(&output, "manifest_daemon_up", boolMetric(snapshot.Responsive))
	metric(&output, "manifest_daemon_ready", boolMetric(snapshot.Ready))
	metric(&output, "manifest_daemon_configured_sessions", uint64(snapshot.ConfiguredSessions))
	metric(&output, "manifest_daemon_active_subscriptions", uint64(snapshot.ActiveSubscriptions))
	metric(&output, "manifest_daemon_open_gaps", uint64(snapshot.OpenGapCount))
	metric(&output, "manifest_daemon_pending_parents", uint64(snapshot.PendingParentCount))
	metric(&output, "manifest_daemon_backfills_total", snapshot.Counters.Backfills)
	metric(&output, "manifest_daemon_subscriptions_total", snapshot.Counters.Subscriptions)
	metric(&output, "manifest_daemon_subscription_terminals_total", snapshot.Counters.Terminals)
	metric(&output, "manifest_daemon_reconnects_total", snapshot.Counters.Reconnects)
	fmt.Fprintf(&output, "manifest_daemon_coverage_state{state=%s} 1\n", strconv.Quote(string(snapshot.CoverageState)))
	if snapshot.ActiveGeneration != "" {
		fmt.Fprintf(&output, "manifest_daemon_active_generation_info{generation_id=%s} 1\n", strconv.Quote(snapshot.ActiveGeneration))
	}
	writeCounterMap(&output, "manifest_daemon_ingest_outcomes_total", "status", snapshot.Counters.IngestOutcomes)
	writeCounterMap(&output, "manifest_daemon_subscription_loss_total", "reason", snapshot.Counters.SubscriptionLoss)
	for _, session := range snapshot.Sessions {
		fmt.Fprintf(&output, "manifest_daemon_session_connected{relay=%s,stream=%s,filter_digest=%s} %d\n",
			strconv.Quote(session.Relay), strconv.Quote(string(session.Stream)), strconv.Quote(session.FilterDigest), boolMetric(session.Connected))
	}
	writer.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(output.Bytes())
}

func requireGET(writer http.ResponseWriter, request *http.Request) bool {
	if request.Method == http.MethodGet {
		return true
	}
	writer.Header().Set("Allow", http.MethodGet)
	writer.WriteHeader(http.StatusMethodNotAllowed)
	return false
}

func writeHTTPJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func metric(output *bytes.Buffer, name string, value uint64) {
	fmt.Fprintf(output, "%s %d\n", name, value)
}

func boolMetric(value bool) uint64 {
	if value {
		return 1
	}
	return 0
}

func writeCounterMap(output *bytes.Buffer, name, label string, values map[string]uint64) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(output, "%s{%s=%s} %d\n", name, label, strconv.Quote(key), values[key])
	}
}
