package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/workspace"
)

const (
	inboxSyncResultSchema  = "manifest.inbox-sync-result.v1"
	inboxWatchResultSchema = "manifest.inbox-watch-result.v1"
	defaultInboxLookback   = 24 * time.Hour
)

func newInboxSyncCmd() *cobra.Command {
	var opts inboxSyncOptions
	cmd := &cobra.Command{
		Use: "sync", Short: "Catch up your private notification inbox from relays", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runInboxSync(cmd, opts)
		},
	}
	addInboxSyncFlags(cmd, &opts)
	return cmd
}

func newInboxWatchCmd() *cobra.Command {
	var opts inboxSyncOptions
	cmd := &cobra.Command{
		Use: "watch", Short: "Continuously watch for private notifications", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runInboxWatch(cmd, opts)
		},
	}
	addInboxSyncFlags(cmd, &opts)
	return cmd
}

type inboxSyncOptions struct {
	signing       signingOptions
	workspace     workspaceFlagValues
	policy        string
	policyEventID string
	maxEvents     int
	lookback      time.Duration
	record        bool
	inboxRelays   []string
}

func addInboxSyncFlags(cmd *cobra.Command, opts *inboxSyncOptions) {
	cmd.Flags().StringVar(&opts.workspace.repositoryAddr, "repo-addr", "", "Repository coordinate; falls back to the workspace")
	cmd.Flags().StringVar(&opts.workspace.indexPath, "index-db", "", "SQLite index path; falls back to the workspace")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Repository policy coordinate derivations are pinned to")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Exact repository policy revision; falls back to notification_policy_pin")
	cmd.Flags().IntVar(&opts.maxEvents, "max-events", notificationworker.DefaultMaxEvents, "Maximum events accepted per relay backfill")
	cmd.Flags().DurationVar(&opts.lookback, "lookback", defaultInboxLookback, "NIP-59 lookback window applied to the resumption cursor")
	cmd.Flags().BoolVar(&opts.record, "record", false, "Record derived notifications into the local inbox")
	cmd.Flags().StringSliceVar(&opts.inboxRelays, "inbox-relay", nil, "Inbox relay websocket URL (repeatable); defaults to notification publish relays and workspace relays")
	addSigningFlags(cmd, &opts.signing)
}

func runInboxSync(cmd *cobra.Command, opts inboxSyncOptions) error {
	resolved, err := resolveWorkspaceFlags(cmd, opts.workspace, true)
	if err != nil {
		return exitError(exitUsage, err)
	}
	repository := strings.TrimSpace(resolved.RepositoryAddr)
	if repository == "" || strings.TrimSpace(resolved.IndexPath) == "" {
		return exitError(exitUsage, fmt.Errorf("--repo-addr and --index-db are required"))
	}

	signer, _, err := signerFromOptions(cmd.Context(), opts.signing, true)
	if err != nil {
		return err
	}
	owner, err := publicKeyFromSigner(cmd.Context(), signer)
	if err != nil {
		return err
	}
	decryptor, ok := signer.(nip34.NotificationDeliveryDecryptor)
	if !ok {
		return exitError(exitUsage, fmt.Errorf("signer does not support NIP-59 decryption; use --signer-bunker-url or --private-key"))
	}

	policy := strings.TrimSpace(opts.policy)
	policyEventID := strings.TrimSpace(opts.policyEventID)
	if policy == "" || policyEventID == "" {
		policyEventID = resolved.NotificationPolicyPin
		if strings.TrimSpace(policyEventID) == "" {
			return exitError(exitUsage, fmt.Errorf("--policy and --policy-event-id (or notification_policy_pin) are required"))
		}
		if policy == "" {
			return exitError(exitUsage, fmt.Errorf("--policy is required when notification_policy_pin is set"))
		}
	}

	relays := resolveInboxRelays(resolved, opts.inboxRelays)
	if len(relays) == 0 {
		return exitError(exitUsage, fmt.Errorf("at least one inbox relay is required; use --inbox-relay or configure notification_relay_publish_urls"))
	}

	ctx := cmd.Context()
	store, err := indexsqlite.Open(ctx, resolved.IndexPath, indexsqlite.Options{})
	if err != nil {
		return fmt.Errorf("open inbox sync index: %w", err)
	}
	defer store.Close()

	var relaySource indexer.RelaySource = indexer.NewDefaultNostrSource()
	authorizer := localindex.NewIndexedPolicyAuthorizer(resolved.Relays, store)

	idx, err := indexer.New(store, authorizer, relaySource, indexer.Options{
		MaxBackfillEvents: opts.maxEvents,
		Materializer:      materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "inbox-sync"},
	})
	if err != nil {
		return err
	}

	receiver, err := nip34.NewNotificationDeliveryReceiver(decryptor)
	if err != nil {
		return fmt.Errorf("create notification receiver: %w", err)
	}
	recv := &notificationworker.Receiver{Receiver: receiver, Ingestor: idx}

	lookback := opts.lookback
	if lookback <= 0 {
		lookback = defaultInboxLookback
	}
	lookbackSec := int64(lookback / time.Second)

	bounds := indexer.QueryBounds{}
	querySet, err := indexer.NotificationGiftWrapFilters(owner, bounds)
	if err != nil {
		return exitError(exitUsage, err)
	}
	upperBound := time.Now().UTC().Unix()

	envelope := inboxSyncEnvelope{
		Schema: inboxSyncResultSchema, Repository: repository, Owner: owner,
		Relays: relays, LookbackSec: lookbackSec,
	}
	generation := fmt.Sprintf("inbox-sync-%d", upperBound)

	for _, relay := range relays {
		normalized := gonostr.NormalizeURL(relay)
		key := indexstore.CursorKey{
			Repository: repository, Relay: normalized, Stream: querySet.Stream, FilterDigest: querySet.Digest,
		}
		cursor, _, err := readRelayCursor(store, ctx, key)
		if err != nil {
			return err
		}
		since := cursor.BoundarySecond - lookbackSec
		if since < 0 {
			since = 0
		}

		result, err := relaySource.Backfill(ctx, indexer.BackfillRequest{
			Relay: normalized, Repository: repository, Query: querySet,
			LowerBound: since, UpperBound: upperBound, ScanGeneration: generation, MaxEvents: opts.maxEvents,
		})
		if err != nil {
			cov := indexstore.Coverage{
				Key: key, NetworkState: indexstore.CompletenessStale, SemanticState: indexstore.CompletenessStale,
				Reason: indexstore.ReasonRelayUnreachable, ScanGeneration: generation,
				LowerBound: since, UpperBound: upperBound, Cursor: cursor, ObservedAt: time.Now().UTC(),
			}
			_ = persistCoverage(store, ctx, cov, cursor, key, true)
			envelope.RelayResults = append(envelope.RelayResults, inboxSyncRelayResult{
				Relay: relay, Error: err.Error(),
			})
			continue
		}

		wraps := make([]*gonostr.Event, 0, len(result.Events))
		for _, env := range result.Events {
			if env.Event != nil && int(env.Event.Kind) == protocol.KindGiftWrap {
				wraps = append(wraps, env.Event)
			}
		}
		recvResult, recvErr := recv.Receive(ctx, wraps)
		if recvErr != nil {
			_ = persistCoverage(store, ctx, indexstore.Coverage{
				Key: key, NetworkState: indexstore.CompletenessStale, SemanticState: indexstore.CompletenessStale,
				Reason: indexstore.ReasonSubscriptionLost, ScanGeneration: generation,
				LowerBound: since, UpperBound: upperBound, Cursor: cursor, ObservedAt: time.Now().UTC(),
			}, cursor, key, true)
			envelope.RelayResults = append(envelope.RelayResults, inboxSyncRelayResult{
				Relay: relay, Error: fmt.Sprintf("receive: %v", recvErr),
			})
			continue
		}

		for _, env := range result.Events {
			if env.Event != nil {
				advanceCursorLocal(&cursor, env.Event)
			}
		}
		networkState := indexstore.CompletenessComplete
		reason := indexstore.ReasonCode("")
		if result.Session.Truncated {
			networkState = indexstore.CompletenessBoundedIncomplete
			reason = result.Session.Reason
		} else if result.Session.Err != nil {
			networkState = indexstore.CompletenessStale
			reason = indexstore.ReasonSubscriptionLost
		}
		cursor.Key = key
		cursor.ScanGeneration = generation
		cursor.LowerBound = since
		cursor.UpperBound = upperBound
		if networkState == indexstore.CompletenessComplete {
			cursor.LastSuccessAt = time.Now().UTC()
		}
		cov := indexstore.Coverage{
			Key: key, NetworkState: networkState, SemanticState: networkState,
			Reason: reason, ScanGeneration: generation,
			LowerBound: since, UpperBound: upperBound, Cursor: cursor, ObservedAt: time.Now().UTC(),
		}
		if persistErr := persistCoverage(store, ctx, cov, cursor, key, networkState == indexstore.CompletenessComplete); persistErr != nil {
			envelope.RelayResults = append(envelope.RelayResults, inboxSyncRelayResult{
				Relay: relay, Error: fmt.Sprintf("persist coverage: %v", persistErr),
			})
			continue
		}

		envelope.Wraps += recvResult.Wraps
		envelope.Accepted += recvResult.Accepted
		envelope.Refused += recvResult.Refused
		envelope.RelayResults = append(envelope.RelayResults, inboxSyncRelayResult{
			Relay: relay, Wraps: recvResult.Wraps, Accepted: recvResult.Accepted, Refused: recvResult.Refused,
			Since: since, CursorBoundary: cursor.BoundarySecond,
		})
	}

	if envelope.Accepted > 0 || opts.record {
		identity := owner
		_, derived, incomplete, skipped, deriveErr := runInboxDerivation(ctx, store, owner, identity, repository, policy, policyEventID, opts.maxEvents, opts.record)
		envelope.DeriveErr = deriveErr
		envelope.Derived = len(derived)
		envelope.Incomplete = incomplete
		envelope.Skipped = skipped
	}

	envelope.Recorded = opts.record
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), envelope)
	}
	for _, rr := range envelope.RelayResults {
		if rr.Error != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "inbox-sync\t%s\t%s\terror\t%d\t%d\t%d\n",
				rr.Relay, rr.Error, rr.Wraps, rr.Accepted, rr.Refused)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "inbox-sync\t%s\tok\t%d\t%d\t%d\n",
				rr.Relay, rr.Wraps, rr.Accepted, rr.Refused)
		}
	}
	return nil
}

func runInboxWatch(cmd *cobra.Command, opts inboxSyncOptions) error {
	resolved, err := resolveWorkspaceFlags(cmd, opts.workspace, true)
	if err != nil {
		return exitError(exitUsage, err)
	}
	repository := strings.TrimSpace(resolved.RepositoryAddr)
	if repository == "" || strings.TrimSpace(resolved.IndexPath) == "" {
		return exitError(exitUsage, fmt.Errorf("--repo-addr and --index-db are required"))
	}

	signer, _, err := signerFromOptions(cmd.Context(), opts.signing, true)
	if err != nil {
		return err
	}
	owner, err := publicKeyFromSigner(cmd.Context(), signer)
	if err != nil {
		return err
	}
	decryptor, ok := signer.(nip34.NotificationDeliveryDecryptor)
	if !ok {
		return exitError(exitUsage, fmt.Errorf("signer does not support NIP-59 decryption; use --signer-bunker-url or --private-key"))
	}

	relays := resolveInboxRelays(resolved, opts.inboxRelays)
	if len(relays) == 0 {
		return exitError(exitUsage, fmt.Errorf("at least one inbox relay is required"))
	}

	ctx := cmd.Context()
	store, err := indexsqlite.Open(ctx, resolved.IndexPath, indexsqlite.Options{})
	if err != nil {
		return fmt.Errorf("open inbox watch index: %w", err)
	}
	defer store.Close()

	var relaySource indexer.RelaySource = indexer.NewDefaultNostrSource()
	authorizer := localindex.NewIndexedPolicyAuthorizer(resolved.Relays, store)

	idx, err := indexer.New(store, authorizer, relaySource, indexer.Options{
		MaxBackfillEvents:      opts.maxEvents,
		SubscriptionBufferSize: 512,
		Materializer:           materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "inbox-watch"},
	})
	if err != nil {
		return err
	}

	receiver, err := nip34.NewNotificationDeliveryReceiver(decryptor)
	if err != nil {
		return fmt.Errorf("create notification receiver: %w", err)
	}
	recv := &notificationworker.Receiver{Receiver: receiver, Ingestor: idx}

	lookback := opts.lookback
	if lookback <= 0 {
		lookback = defaultInboxLookback
	}
	lookbackSec := int64(lookback / time.Second)

	fmt.Fprintf(cmd.OutOrStdout(), "inbox-watch\tstart\towner=%s\trelays=%s\tlookback=%s\n",
		owner, strings.Join(relays, ","), lookback)

	var wg sync.WaitGroup
	for _, relay := range relays {
		wg.Add(1)
		go func(relay string) {
			defer wg.Done()
			runInboxWatchRelay(ctx, cmd.OutOrStdout(), store, relaySource, recv, repository, owner, lookbackSec, relay)
		}(relay)
	}
	wg.Wait()

	fmt.Fprintf(cmd.OutOrStdout(), "inbox-watch\tstop\treason=%v\n", ctx.Err())
	return ctx.Err()
}

func runInboxWatchRelay(ctx context.Context, out io.Writer, store indexstore.Store, relaySource indexer.RelaySource, recv *notificationworker.Receiver, repository, owner string, lookbackSec int64, relay string) {
	normalized := gonostr.NormalizeURL(relay)
	querySet, err := indexer.NotificationGiftWrapFilters(owner, indexer.QueryBounds{})
	if err != nil {
		fmt.Fprintf(out, "inbox-watch\t%v\tfilter_error\t%s\n", normalized, err)
		return
	}
	key := indexstore.CursorKey{
		Repository: repository, Relay: normalized, Stream: querySet.Stream, FilterDigest: querySet.Digest,
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		generation := fmt.Sprintf("inbox-watch-%d", time.Now().UTC().Unix())
		upperBound := time.Now().UTC().Unix()
		cursor, _, cerr := readRelayCursor(store, ctx, key)
		if cerr != nil {
			fmt.Fprintf(out, "inbox-watch\t%v\tcursor_read_error\t%s\n", normalized, cerr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		since := cursor.BoundarySecond - lookbackSec
		if since < 0 {
			since = 0
		}

		if backfill, bErr := relaySource.Backfill(ctx, indexer.BackfillRequest{
			Relay: normalized, Repository: repository, Query: querySet,
			LowerBound: since, UpperBound: upperBound, ScanGeneration: generation, MaxEvents: notificationworker.DefaultMaxEvents,
		}); bErr == nil {
			for _, envelope := range backfill.Events {
				if envelope.Event == nil || int(envelope.Event.Kind) != protocol.KindGiftWrap {
					continue
				}
				advanceCursorLocal(&cursor, envelope.Event)
				if _, rErr := recv.Receive(ctx, []*gonostr.Event{envelope.Event}); rErr != nil {
					fmt.Fprintf(out, "inbox-watch\t%v\treceive_error\t%s\n", normalized, rErr)
				}
			}
		}

		sub, subErr := relaySource.Subscribe(ctx, indexer.SubscribeRequest{
			Relay: normalized, Repository: repository, Query: querySet,
			ScanGeneration: generation, BufferSize: 512,
		})
		if subErr != nil {
			fmt.Fprintf(out, "inbox-watch\t%v\tsubscribe_error\t%s\n", normalized, subErr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}

		sessionWraps, sessionAccepted := 0, 0
		func() {
			defer sub.Close()
			for envelope := range sub.Events() {
				if envelope.Event == nil || int(envelope.Event.Kind) != protocol.KindGiftWrap {
					continue
				}
				sessionWraps++
				advanceCursorLocal(&cursor, envelope.Event)
				rr, rerr := recv.Receive(ctx, []*gonostr.Event{envelope.Event})
				if rerr != nil {
					fmt.Fprintf(out, "inbox-watch\t%v\treceive_error\t%s\n", normalized, rerr)
					continue
				}
				sessionAccepted += rr.Accepted
			}
		}()

		cursor.Key = key
		cursor.ScanGeneration = generation
		cursor.LowerBound = since
		cursor.UpperBound = upperBound
		cursor.LastSuccessAt = time.Now().UTC()
		cov := indexstore.Coverage{
			Key: key, NetworkState: indexstore.CompletenessStale, SemanticState: indexstore.CompletenessStale,
			Reason: indexstore.ReasonSubscriptionLost, ScanGeneration: generation,
			LowerBound: since, UpperBound: upperBound, Cursor: cursor, ObservedAt: time.Now().UTC(),
		}
		if pErr := persistCoverage(store, ctx, cov, cursor, key, true); pErr != nil {
			fmt.Fprintf(out, "inbox-watch\t%v\tcover_error\t%s\n", normalized, pErr)
		}
		fmt.Fprintf(out, "inbox-watch\t%v\tsession\twraps=%d\taccepted=%d\n",
			normalized, sessionWraps, sessionAccepted)

		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func resolveInboxRelays(resolved workspace.Resolved, flagRelays []string) []string {
	if len(flagRelays) > 0 {
		return flagRelays
	}
	seen := map[string]bool{}
	result := make([]string, 0)
	add := func(rs []string) {
		for _, r := range rs {
			normalized := gonostr.NormalizeURL(r)
			if normalized != "" && !seen[normalized] {
				seen[normalized] = true
				result = append(result, normalized)
			}
		}
	}
	add(resolved.NotificationRelayPublishURLs)
	add(resolved.Relays)
	return result
}

func readRelayCursor(store indexstore.Store, ctx context.Context, key indexstore.CursorKey) (indexstore.RelayCursor, bool, error) {
	var cursor indexstore.RelayCursor
	var found bool
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var txErr error
		cursor, found, txErr = tx.Cursor(ctx, key)
		return txErr
	})
	cursor.Key = key
	return cursor, found, err
}

func persistCoverage(store indexstore.Store, ctx context.Context, coverage indexstore.Coverage, cursor indexstore.RelayCursor, key indexstore.CursorKey, persistCursor bool) error {
	return store.Write(ctx, func(tx indexstore.WriteTx) error {
		if persistCursor {
			if err := tx.PutCursor(ctx, cursor); err != nil {
				return err
			}
		}
		return tx.PutCoverage(ctx, coverage)
	})
}

func advanceCursorLocal(cursor *indexstore.RelayCursor, event *gonostr.Event) {
	if cursor == nil || event == nil {
		return
	}
	createdAt := int64(event.CreatedAt)
	id := event.ID.Hex()
	if createdAt > cursor.BoundarySecond {
		cursor.BoundarySecond = createdAt
		cursor.BoundaryIDs = []string{id}
	} else if createdAt == cursor.BoundarySecond {
		cursor.BoundaryIDs = append(cursor.BoundaryIDs, id)
	}
	cursor.BoundaryIDs = indexstore.SortedUniqueStrings(cursor.BoundaryIDs)
}

type inboxSyncEnvelope struct {
	Schema       string                 `json:"schema"`
	Repository   string                 `json:"repository"`
	Owner        string                 `json:"owner"`
	Relays       []string               `json:"relays"`
	LookbackSec  int64                  `json:"lookback_sec"`
	Wraps        int                    `json:"wraps"`
	Accepted     int                    `json:"accepted"`
	Refused      int                    `json:"refused"`
	Derived      int                    `json:"derived"`
	Incomplete   int                    `json:"incomplete"`
	Skipped      int                    `json:"skipped"`
	Recorded     bool                   `json:"recorded"`
	DeriveErr    error                  `json:"derive_err,omitempty"`
	RelayResults []inboxSyncRelayResult `json:"relay_results"`
}

type inboxSyncRelayResult struct {
	Relay          string `json:"relay"`
	Wraps          int    `json:"wraps"`
	Accepted       int    `json:"accepted"`
	Refused        int    `json:"refused"`
	Since          int64  `json:"since"`
	CursorBoundary int64  `json:"cursor_boundary"`
	Error          string `json:"error,omitempty"`
}

func runInboxDerivation(ctx context.Context, store indexstore.Store, owner, identity, repository, policy, policyEventID string, maxEvents int, record bool) (string, []inboxDerivedNotification, int, int, error) {
	idx, err := indexer.New(store, nil, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "derive"},
	})
	if err != nil {
		return "", nil, 0, 0, err
	}
	ownerKey, err := cliapp.ResolvePrivateKey("")
	if err != nil {
		return "", nil, 0, 0, err
	}
	facts := notificationworker.IndexFactRepository{
		Store: store, Roots: notificationworker.SelfRootResolver{},
		Authority: notificationworker.OwnPrincipalReadAuthority{Principal: owner},
	}
	if ownerKey != "" {
		sk, err := gonostr.SecretKeyFromHex(ownerKey)
		if err != nil {
			return "", nil, 0, 0, fmt.Errorf("resolve owner key: %w", err)
		}
		facts.OwnerSecret = &sk
	}
	feed := notificationworker.IndexSourceFeed{Store: store}
	generation, ok, err := feed.ActiveGeneration(ctx, repository)
	if err != nil {
		return "", nil, 0, 0, err
	}
	if !ok {
		return "", nil, 0, 0, fmt.Errorf("repository %s has no active generation", repository)
	}
	sources, err := feed.ScanSemantic(ctx, repository, generation,
		indexstore.NotificationSourceCursor{}, maxDeriveSources(maxEvents))
	if err != nil {
		return "", nil, 0, 0, err
	}
	now := time.Now().UTC()
	notifications := make([]inboxDerivedNotification, 0)
	incomplete, skipped := 0, 0
	for _, source := range sources {
		input, inputErr := facts.BuildEvaluationInput(ctx, notificationworker.FactRequest{
			Repository: repository, Generation: generation, Source: source,
			Policy:      notification.PolicyPin{Coordinate: policy, EventID: policyEventID},
			EvaluatedAt: now.Unix(),
		})
		if inputErr != nil {
			skipped++
			continue
		}
		evaluation, evalErr := notification.Evaluate(input)
		if evalErr != nil {
			incomplete++
			continue
		}
		for _, candidate := range evaluation.Candidates {
			if candidate.Recipient != owner {
				continue
			}
			delivery, delErr := candidate.Delivery(identity)
			if delErr != nil {
				return "", nil, 0, 0, delErr
			}
			if record {
				if _, recErr := idx.RecordDerivedNotification(ctx, delivery, now.Unix()); recErr != nil {
					return "", nil, 0, 0, recErr
				}
			}
			notifications = append(notifications, inboxDerivedNotification{
				IdempotencyKey: candidate.IdempotencyKey, Rule: candidate.Rule,
				Channel: candidate.Channel, Subject: candidate.Subject,
				SourceEventID: candidate.SourceEventID, OccurredAt: candidate.SourceCreatedAt,
				RuleRevision: candidate.RuleRevision,
			})
		}
	}
	return generation, notifications, incomplete, skipped, nil
}
