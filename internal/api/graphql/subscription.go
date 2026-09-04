package graphql

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Subscription record kinds. They are a closed vocabulary because a client's
// recovery behaviour is chosen by them: a kind a client does not recognize
// would be a state it silently treats as ordinary.
const (
	// GenerationCurrent reports the repository's active generation. It is a
	// statement about now, never about what happened in between.
	GenerationCurrent = "current"
	// GenerationRecoveryRequired reports that the client's cursor names a
	// generation that is no longer active. It is emitted before the current
	// record, so a stream can never look fresh to a client whose data is stale.
	GenerationRecoveryRequired = "recovery-required"
	// GenerationUnavailable reports that this repository has no readable active
	// generation. It carries no cursor: inventing one would let a client resume
	// from a position that never existed.
	GenerationUnavailable = "unavailable"
)

// Subscription transport bounds.
const (
	DefaultGenerationPollInterval = 2 * time.Second
	MaxGenerationPollInterval     = 30 * time.Second
	DefaultHeartbeatInterval      = 15 * time.Second
	DefaultStreamWriteTimeout     = 10 * time.Second
	DefaultMaxConcurrentStreams   = 64
	// GenerationCursorVersion is the only cursor version this build accepts.
	GenerationCursorVersion = "manifest.api.generation-cursor.v1"
	costSubscription        = 25
)

// SubscriptionConfig bounds the generation stream.
type SubscriptionConfig struct {
	PollInterval      time.Duration
	HeartbeatInterval time.Duration
	WriteTimeout      time.Duration
	MaxStreams        int
}

func (c SubscriptionConfig) withDefaults() SubscriptionConfig {
	if c.PollInterval <= 0 || c.PollInterval > MaxGenerationPollInterval {
		c.PollInterval = DefaultGenerationPollInterval
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = DefaultStreamWriteTimeout
	}
	if c.MaxStreams <= 0 {
		c.MaxStreams = DefaultMaxConcurrentStreams
	}
	return c
}

// GenerationCursorV1 is the resumable position of one generation stream.
//
// It names the input set as well as the generation because a rebuild that
// produces the same generation identifier from different durable input is a
// different projection, and a client resuming across one would believe it had
// missed nothing.
type GenerationCursorV1 struct {
	Version        string `json:"v"`
	Repository     string `json:"repository"`
	GenerationID   string `json:"generation_id"`
	InputSetDigest string `json:"input_set_digest"`
}

// GenerationRecordV1 is one observation of a repository's active generation.
type GenerationRecordV1 struct {
	Kind       string
	Repository string
	// Cursor is the position to resume from. It is empty on an unavailable
	// record, because there is no position to resume from.
	Cursor         string
	GenerationID   string
	InputSetDigest string
	ObservedAt     Long
	// Recovery marks a record that tells the client its data is stale. This
	// service never claims to replay the generations in between: it has no
	// ordered log of them, so a client refetches its queries at the reported
	// generation instead.
	Recovery bool
	// Terminal marks a record after which the stream closes.
	Terminal bool
	Evidence IndexEvidenceV1
}

// generationFraming is the SSE framing for one record. It is queued alongside
// the record rather than parsed back out of the rendered response, so the
// framing cannot depend on which fields the client happened to select.
type generationFraming struct {
	kind     string
	cursor   string
	terminal bool
}

// generationStream carries the framing queue for one connection.
type generationStream struct {
	mu          sync.Mutex
	framing     []generationFraming
	lastEventID string
}

type generationStreamKey struct{}

func withGenerationStream(ctx context.Context, lastEventID string) (context.Context, *generationStream) {
	stream := &generationStream{lastEventID: strings.TrimSpace(lastEventID)}
	return context.WithValue(ctx, generationStreamKey{}, stream), stream
}

func generationStreamFrom(ctx context.Context) *generationStream {
	stream, _ := ctx.Value(generationStreamKey{}).(*generationStream)
	return stream
}

func (s *generationStream) push(framing generationFraming) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.framing = append(s.framing, framing)
}

// pop takes the framing for the next rendered response. Records and responses
// are one-to-one and ordered, so the queue stays aligned.
func (s *generationStream) pop() (generationFraming, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.framing) == 0 {
		return generationFraming{}, false
	}
	next := s.framing[0]
	s.framing = s.framing[1:]
	return next, true
}

type indexGenerationArgs struct {
	Repository string
}

// IndexGeneration observes a repository's active projection generation.
//
// It reports observations, never semantic deltas: this service has no ordered
// log of generation transitions, so claiming to have replayed them would be a
// claim it cannot support. A client that learns its cursor is stale refetches
// its queries at the reported generation.
func (r *queryResolver) IndexGeneration(ctx context.Context, args indexGenerationArgs) (<-chan *GenerationRecordV1, error) {
	state, err := requestFrom(ctx)
	if err != nil {
		return nil, err
	}
	if state.probing("indexGeneration", false) {
		return nil, errProbeOnly
	}
	if err := state.cost.charge(costSubscription); err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(args.Repository)
	if repository == "" {
		return nil, badInput("repository is required")
	}
	if r.deps.Secrets == nil {
		return nil, apiError(CodeUnavailable, "this deployment cannot sign subscription cursors")
	}
	// Observing a repository's projection generation is a fact about the
	// repository as a whole, so it takes repository-wide read authority rather
	// than any narrower grant.
	authorization, err := state.authorizer.Authorize(ctx, AuthorizationRequest{
		Method: "task/list", Repository: repository, RequireRepositoryWide: true,
		Params: map[string]any{"repo_addr": repository},
	})
	if err != nil {
		return nil, classify(err)
	}
	if strings.TrimSpace(authorization.RootPrincipal) == "" {
		return nil, apiError(CodeIncompleteAuthorization, "the authorizer resolved no root principal for this request")
	}

	stream := generationStreamFrom(ctx)
	if stream == nil {
		return nil, apiError(CodeBadUserInput,
			"subscriptions are served over the event-stream transport; send a GET with Accept: text/event-stream")
	}
	records := make(chan *GenerationRecordV1)
	go r.runGenerationStream(ctx, repository, stream, records)
	return records, nil
}

// runGenerationStream emits the opening records and then polls.
func (r *queryResolver) runGenerationStream(ctx context.Context, repository string, stream *generationStream, records chan<- *GenerationRecordV1) {
	defer close(records)
	config := r.deps.Subscriptions.withDefaults()

	send := func(record *GenerationRecordV1) bool {
		stream.push(generationFraming{kind: record.Kind, cursor: record.Cursor, terminal: record.Terminal})
		select {
		case records <- record:
			return !record.Terminal
		case <-ctx.Done():
			return false
		}
	}

	resumed, cursorErr := r.deps.Secrets.decodeGenerationCursor(stream.lastEventID)
	if cursorErr != nil {
		// A cursor this service cannot authenticate is a position it cannot
		// honour. The stream closes without reporting current state, because
		// answering would tell a client its tampered position was accepted.
		send(&GenerationRecordV1{
			Kind: GenerationRecoveryRequired, Repository: repository, Recovery: true, Terminal: true,
			ObservedAt: Long(r.now().Unix()),
		})
		return
	}
	if resumed != nil && resumed.Repository != repository {
		send(&GenerationRecordV1{
			Kind: GenerationRecoveryRequired, Repository: repository, Recovery: true, Terminal: true,
			ObservedAt: Long(r.now().Unix()),
		})
		return
	}

	observed, err := r.observeGeneration(ctx, repository)
	if err != nil {
		if !send(unavailableRecord(repository, r.now())) {
			return
		}
	} else {
		if resumed != nil && !resumed.matches(observed) {
			// Recovery is emitted before current, always. A client that saw
			// current first would have a moment in which its stale data looked
			// confirmed.
			if !send(r.recoveryRecord(repository, observed)) {
				return
			}
		}
		if !send(r.currentRecord(repository, observed)) {
			return
		}
	}

	ticker := time.NewTicker(config.PollInterval)
	defer ticker.Stop()
	last := observed
	lastFailed := err != nil
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		current, err := r.observeGeneration(ctx, repository)
		if err != nil {
			if !lastFailed {
				lastFailed = true
				if !send(unavailableRecord(repository, r.now())) {
					return
				}
			}
			continue
		}
		if lastFailed || !last.equals(current) {
			// A generation change is a recovery event even when this connection
			// saw every step: the client's already-fetched data is from the
			// previous projection, and nothing here replayed the difference.
			if !send(r.recoveryRecord(repository, current)) {
				return
			}
			if !send(r.currentRecord(repository, current)) {
				return
			}
			last, lastFailed = current, false
		}
	}
}

// observedGeneration is one snapshot of a repository's active generation.
type observedGeneration struct {
	generationID   string
	inputSetDigest string
	evidence       IndexEvidenceV1
}

func (o observedGeneration) equals(other observedGeneration) bool {
	return o.generationID == other.generationID && o.inputSetDigest == other.inputSetDigest
}

func (c *GenerationCursorV1) matches(observed observedGeneration) bool {
	return c != nil && c.GenerationID == observed.generationID && c.InputSetDigest == observed.inputSetDigest
}

// observeGeneration reads the active generation and its evidence in one store
// snapshot, so the generation reported and the evidence beside it always
// describe the same projection.
func (r *queryResolver) observeGeneration(ctx context.Context, repository string) (observedGeneration, error) {
	snapshot, err := r.guard.Begin(ctx, repository)
	if err != nil {
		return observedGeneration{}, err
	}
	evidence, err := renderEvidence(snapshot, ResultEvidence{})
	if err != nil {
		// Evidence that cannot prove its own provenance is still reported: the
		// stream's job is to say what is true, and "this generation cannot name
		// its input set" is true.
		evidence.Authoritative = false
	}
	return observedGeneration{
		generationID: snapshot.GenerationID, inputSetDigest: snapshot.Record.InputSetDigest, evidence: evidence,
	}, nil
}

func (r *queryResolver) currentRecord(repository string, observed observedGeneration) *GenerationRecordV1 {
	cursor, _ := r.deps.Secrets.encodeGenerationCursor(GenerationCursorV1{
		Version: GenerationCursorVersion, Repository: repository,
		GenerationID: observed.generationID, InputSetDigest: observed.inputSetDigest,
	})
	return &GenerationRecordV1{
		Kind: GenerationCurrent, Repository: repository, Cursor: cursor,
		GenerationID: observed.generationID, InputSetDigest: observed.inputSetDigest,
		ObservedAt: Long(r.now().Unix()), Evidence: observed.evidence,
	}
}

func (r *queryResolver) recoveryRecord(repository string, observed observedGeneration) *GenerationRecordV1 {
	record := r.currentRecord(repository, observed)
	record.Kind, record.Recovery = GenerationRecoveryRequired, true
	return record
}

func unavailableRecord(repository string, now time.Time) *GenerationRecordV1 {
	return &GenerationRecordV1{
		Kind: GenerationUnavailable, Repository: repository, ObservedAt: Long(now.Unix()),
		Evidence: IndexEvidenceV1{Repository: repository, OpenGaps: []IndexGapV1{}},
	}
}

func (r *queryResolver) now() time.Time {
	if r.deps.Now != nil {
		return r.deps.Now().UTC()
	}
	return time.Now().UTC()
}

// ------------------------------------------------------------ cursor coding

func (k *SecretKeyring) encodeGenerationCursor(cursor GenerationCursorV1) (string, error) {
	if k == nil {
		return "", apiError(CodeUnavailable, "this deployment cannot sign subscription cursors")
	}
	body, err := json.Marshal(cursor)
	if err != nil {
		return "", classify(err)
	}
	tag := k.Sign(purposeGenerationCursor, body)
	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(tag), nil
}

// decodeGenerationCursor authenticates a resumption position.
//
// An absent cursor is the start of a stream and not an error. Everything else
// that fails to authenticate is refused: honouring a position this service
// cannot verify would let a client choose which generation it is told it is on.
func (k *SecretKeyring) decodeGenerationCursor(encoded string) (*GenerationCursorV1, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, nil
	}
	if k == nil {
		return nil, apiError(CodeUnavailable, "this deployment cannot verify subscription cursors")
	}
	encodedBody, encodedTag, found := strings.Cut(encoded, ".")
	if !found {
		return nil, badInput("the subscription cursor is malformed")
	}
	body, err := base64.RawURLEncoding.DecodeString(encodedBody)
	if err != nil {
		return nil, badInput("the subscription cursor is malformed")
	}
	tag, err := base64.RawURLEncoding.DecodeString(encodedTag)
	if err != nil {
		return nil, badInput("the subscription cursor is malformed")
	}
	if !k.Verify(purposeGenerationCursor, body, tag) {
		return nil, apiError(CodeForbidden, "the subscription cursor is not authentic")
	}
	var cursor GenerationCursorV1
	if err := json.Unmarshal(body, &cursor); err != nil {
		return nil, badInput("the subscription cursor is malformed")
	}
	if cursor.Version != GenerationCursorVersion {
		return nil, badInput("the subscription cursor version is not supported by this service")
	}
	return &cursor, nil
}

// ------------------------------------------------------------ SSE transport

// serveEventStream serves one generation subscription over Server-Sent Events.
//
// SSE rather than WebSocket: the whole content of this stream is "the
// projection moved, refetch", which is one direction, resumable by an
// identifier the protocol already carries, and survives an ordinary HTTP proxy.
// A WebSocket would add a second framing, a second keepalive, and a second
// authentication moment for no capability this stream has.
func (s *Server) serveEventStream(writer http.ResponseWriter, httpRequest *http.Request, identity RequestIdentity) {
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeResponse(writer, http.StatusInternalServerError,
			errorResponse(apiError(CodeInternal, "this transport cannot stream")))
		return
	}
	query := strings.TrimSpace(httpRequest.URL.Query().Get("query"))
	if query == "" {
		writeResponse(writer, http.StatusBadRequest,
			errorResponse(apiError(CodeBadUserInput, "a GraphQL document is required in the query parameter")))
		return
	}
	if len(query) > s.config.MaxDocumentBytes {
		writeResponse(writer, http.StatusBadRequest, errorResponse(apiError(CodeBadUserInput,
			fmt.Sprintf("GraphQL document of %d bytes exceeds the %d byte maximum", len(query), s.config.MaxDocumentBytes))))
		return
	}
	variables := map[string]any{}
	if raw := strings.TrimSpace(httpRequest.URL.Query().Get("variables")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &variables); err != nil {
			writeResponse(writer, http.StatusBadRequest,
				errorResponse(apiError(CodeBadUserInput, "the variables parameter is not a JSON object")))
			return
		}
	}
	if !s.streams.acquire() {
		writeResponse(writer, http.StatusServiceUnavailable,
			errorResponse(apiError(CodeUnavailable, "this service is at its subscription connection limit")))
		return
	}
	defer s.streams.release()

	config := s.deps.Subscriptions.withDefaults()
	ctx, cancel := context.WithCancel(httpRequest.Context())
	defer cancel()
	ctx = WithRequestState(ctx, s.authorizerFor(identity), s.config.CostBudget, s.deps.Now())
	ctx, stream := withGenerationStream(ctx, httpRequest.Header.Get("Last-Event-ID"))

	responses, err := s.schema.Subscribe(ctx, query, httpRequest.URL.Query().Get("operationName"), variables)
	if err != nil {
		writeResponse(writer, http.StatusBadRequest, errorResponse(classifyToAPIError(err)))
		return
	}

	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Connection", "keep-alive")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.WriteHeader(http.StatusOK)
	flusher.Flush()

	heartbeat := time.NewTicker(config.HeartbeatInterval)
	defer heartbeat.Stop()
	controller := http.NewResponseController(writer)
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			// A comment keeps an idle connection alive through proxies without
			// being mistaken for a record.
			if err := writeStreamChunk(controller, writer, flusher, config.WriteTimeout, ": heartbeat\n\n"); err != nil {
				return
			}
		case response, open := <-responses:
			if !open {
				return
			}
			framing, _ := stream.pop()
			payload, err := json.Marshal(response)
			if err != nil {
				return
			}
			chunk := renderServerSentEvent(framing, payload)
			if err := writeStreamChunk(controller, writer, flusher, config.WriteTimeout, chunk); err != nil {
				// A client that cannot keep up is disconnected rather than
				// buffered: its missed interval is recovered by the cursor
				// comparison on its next connection, which is exactly what the
				// cursor is for.
				return
			}
			if framing.terminal {
				return
			}
		}
	}
}

func renderServerSentEvent(framing generationFraming, payload []byte) string {
	var builder strings.Builder
	if framing.cursor != "" {
		builder.WriteString("id: " + framing.cursor + "\n")
	}
	if framing.kind != "" {
		builder.WriteString("event: " + framing.kind + "\n")
	}
	builder.WriteString("data: " + string(payload) + "\n\n")
	return builder.String()
}

func writeStreamChunk(controller *http.ResponseController, writer http.ResponseWriter, flusher http.Flusher, timeout time.Duration, chunk string) error {
	// A write deadline is what turns a stalled client into a closed connection
	// instead of a goroutine this process holds forever.
	_ = controller.SetWriteDeadline(time.Now().Add(timeout))
	if _, err := writer.Write([]byte(chunk)); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

// streamLimiter bounds concurrent subscription connections.
type streamLimiter struct {
	slots chan struct{}
}

func newStreamLimiter(limit int) *streamLimiter {
	if limit <= 0 {
		limit = DefaultMaxConcurrentStreams
	}
	return &streamLimiter{slots: make(chan struct{}, limit)}
}

func (l *streamLimiter) acquire() bool {
	select {
	case l.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l *streamLimiter) release() { <-l.slots }
