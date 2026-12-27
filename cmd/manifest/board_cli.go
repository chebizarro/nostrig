package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"git.sharegap.net/cascadia/cascadia-go/board"
	"github.com/chebizarro/nostrig/internal/boardclient"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type boardConfig struct {
	relay        string
	owner, grant nostr.PubKey
}

func resolveBoardConfig() (boardConfig, error) {
	var cfg workspace.Config
	cwd, err := os.Getwd()
	if err != nil {
		return boardConfig{}, err
	}
	discovery, err := workspace.Discover(cwd)
	if err == nil {
		cfg, err = workspace.LoadConfig(discovery.ConfigPath)
	}
	if err != nil && !errors.Is(err, workspace.ErrWorkspaceNotFound) {
		return boardConfig{}, err
	}
	override := func(key, value string) string {
		if v, ok := envutil.Lookup(key); ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(value)
	}
	relay := override("MANIFEST_BOARD_RELAY_URL", cfg.BoardRelayURL)
	owner := override("MANIFEST_BOARD_OWNER_PUBKEY", cfg.BoardOwnerPubkey)
	grant := override("MANIFEST_BOARD_GRANT_PUBKEY", cfg.BoardGrantPubkey)
	if relay == "" && owner == "" && grant == "" {
		return boardConfig{}, nil
	}
	u, err := url.Parse(relay)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return boardConfig{}, fmt.Errorf("board relay URL must be ws(s) with a host and no credentials, query, or fragment")
	}
	a, ae := nostr.PubKeyFromHex(owner)
	g, ge := nostr.PubKeyFromHex(grant)
	if ae != nil || ge != nil || a == g || a == nostr.ZeroPK || g == nostr.ZeroPK {
		return boardConfig{}, fmt.Errorf("configure distinct board owner and grant hex public keys")
	}
	return boardConfig{relay: relay, owner: a, grant: g}, nil
}

func configureBoardCommands(task *cobra.Command) {
	for _, child := range task.Commands() {
		if child.Name() == "ready" {
			child.Flags().String("role", "", "Board role filter (default: caller's roles)")
		}
	}
	escalate := &cobra.Command{Use: "escalate [task-id]", Args: cobra.MaximumNArgs(1), Short: "Comment on a board task and address foreman triage",
		RunE: func(*cobra.Command, []string) error {
			return exitError(exitUsage, fmt.Errorf("escalate requires board mode"))
		}}
	escalate.Flags().String("task-id", "", "Task ID or coordinate")
	escalate.Flags().String("reason", "", "Reason for escalating")
	escalate.Flags().Duration("response-timeout", 30*time.Second, "Bound for relay acceptance")
	escalations := &cobra.Command{Use: "escalations", Args: cobra.NoArgs, Short: "List open board escalations",
		RunE: func(*cobra.Command, []string) error {
			return exitError(exitUsage, fmt.Errorf("escalations requires board mode"))
		}}
	escalations.Flags().Duration("timeout", 30*time.Second, "Bound for relay EOSE")
	task.AddCommand(escalate, escalations)

	var wrap func(*cobra.Command, string)
	wrap = func(cmd *cobra.Command, op string) {
		if legacy := cmd.RunE; legacy != nil {
			cmd.RunE = func(cmd *cobra.Command, args []string) error {
				cfg, err := resolveBoardConfig()
				if err != nil {
					return exitError(exitUsage, err)
				}
				if cfg.relay == "" {
					if cmd.Flags().Changed("role") {
						return exitError(exitUsage, fmt.Errorf("--role requires board mode"))
					}
					return legacy(cmd, args)
				}
				return runBoardTask(cmd, args, op, cfg)
			}
		}
		for _, c := range cmd.Commands() {
			wrap(c, op+" "+c.Name())
		}
	}
	for _, c := range task.Commands() {
		wrap(c, c.Name())
	}
}

var boardFlags = map[string][]string{
	"escalations": {"timeout"},
	"create":      {"task-id", "title", "description", "label", "depends-on", "response-timeout"},
	"get":         {"task-id", "timeout"}, "ready": {"role", "label", "timeout"},
	"claim":       {"task-id", "response-timeout"},
	"close":       {"task-id", "reason", "acceptance-evidence-id", "response-timeout"},
	"comment add": {"task-id", "body", "response-timeout"},
	"escalate":    {"task-id", "reason", "response-timeout"},
}

func runBoardTask(cmd *cobra.Command, args []string, op string, cfg boardConfig) error {
	allowed, ok := boardFlags[op]
	if !ok {
		return exitError(exitUsage, fmt.Errorf("task %s is not supported in board mode", op))
	}
	var badFlag string
	cmd.Flags().Visit(func(f *pflag.Flag) {
		if f.Name != "json" && !slices.Contains(allowed, f.Name) {
			badFlag = f.Name
		}
	})
	if badFlag != "" {
		return exitError(exitUsage, fmt.Errorf("--%s is not supported for board %s", badFlag, op))
	}
	str := func(name string) string { v, _ := cmd.Flags().GetString(name); return strings.TrimSpace(v) }
	list := func(name string) []string { v, _ := cmd.Flags().GetStringSlice(name); return v }
	id := str("task-id")
	if len(args) > 1 || (len(args) == 1 && (id != "" || op == "create" || op == "ready")) {
		return exitError(exitUsage, fmt.Errorf("unexpected positional arguments for board %s", op))
	}
	if len(args) == 1 {
		id = strings.TrimSpace(args[0])
	}
	if op != "ready" && op != "escalations" && id == "" {
		return exitError(exitUsage, fmt.Errorf("task ID or coordinate is required"))
	}
	role := str("role")
	if role != "" && !slices.Contains(board.Roles(), role) {
		return exitError(exitUsage, fmt.Errorf("unknown board role %q", role))
	}
	query := op == "get" || op == "ready" || op == "escalations"
	timeoutFlag := "response-timeout"
	if query {
		timeoutFlag = "timeout"
	}
	timeout, _ := cmd.Flags().GetDuration(timeoutFlag)
	if timeout <= 0 {
		return exitError(exitUsage, fmt.Errorf("--%s must be positive", timeoutFlag))
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()

	var event nostr.Event
	var err error
	if op == "create" {
		if str("title") == "" {
			return exitError(exitUsage, fmt.Errorf("--title is required"))
		}
		content := str("title")
		if d := str("description"); d != "" {
			content += "\n\n" + d
		}
		event, err = board.NewTask(nostr.Now(), id, content, list("label"), list("depends-on"))
		if err != nil {
			return exitError(exitUsage, err)
		}
	}
	note := str("body")
	if op == "escalate" {
		note = str("reason")
	}
	if (op == "comment add" || op == "escalate") && note == "" {
		return exitError(exitUsage, fmt.Errorf("a non-empty comment or escalation reason is required"))
	}
	_, _, coordinate := board.ParseAddress(id)
	if !coordinate && op != "create" && op != "ready" && (strings.Contains(id, ":") || len(id) > board.MaxTaskIDBytes) {
		return exitError(exitUsage, fmt.Errorf("invalid board task ID or coordinate"))
	}
	signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
	if err != nil {
		return err
	}
	pub, err := publicKeyFromSigner(ctx, signer)
	if err != nil {
		return err
	}
	caller, err := nostr.PubKeyFromHex(pub)
	if err != nil {
		return err
	}
	client, err := boardclient.Dial(ctx, cfg.relay, signer.SignEvent)
	if err != nil {
		if query || (!coordinate && op != "create") {
			return exitError(exitIncomplete, err)
		}
		return boardWriteError(ctx, op, err)
	}
	defer client.Close()
	ref := id
	if query || (!coordinate && op != "create") {
		events, err := client.Query(ctx, boardFilters(cfg, id, coordinate, op))
		if err != nil {
			return exitError(exitIncomplete, fmt.Errorf("board query did not reach EOSE: %w", err))
		}
		state := board.Project(events, cfg.owner, cfg.grant, nostr.Now())
		if op == "ready" {
			return boardReady(cmd, state, events, cfg.owner, caller, role, list("label"))
		}
		if op == "escalations" {
			refs := make([]string, 0, len(state.Tasks))
			for ref := range state.Tasks {
				refs = append(refs, ref)
			}
			if len(refs) > 0 {
				comments, err := client.Query(ctx, []nostr.Filter{{Kinds: []nostr.Kind{nostr.KindComment}, Tags: nostr.TagMap{"A": refs}}})
				if err != nil {
					return exitError(exitIncomplete, fmt.Errorf("board comment query did not reach EOSE: %w", err))
				}
				state = board.Project(append(events, comments...), cfg.owner, cfg.grant, nostr.Now())
			}
			return boardEscalations(cmd, state)
		}
		ref, err = resolveBoardTask(state, id, coordinate)
		if err != nil {
			return err
		}
		if op == "get" {
			if !coordinate {
				events, err = client.Query(ctx, boardFilters(cfg, ref, true, op))
				if err != nil {
					return exitError(exitIncomplete, fmt.Errorf("board query did not reach EOSE: %w", err))
				}
				state = board.Project(events, cfg.owner, cfg.grant, nostr.Now())
				if _, err = resolveBoardTask(state, ref, true); err != nil {
					return err
				}
			}
			record := boardRecord(ref, state.Tasks[ref])
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), taskEnvelope{Schema: "nostrig.task.v1", Task: record})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", ref, record.Task.Status, record.Task.Title)
			return err
		}
	}
	var grant nostr.Event
	var ack bool
	switch op {
	case "claim":
		event, grant, ack, err = client.Claim(ctx, ref, cfg.grant, caller)
	case "close":
		var tags []nostr.Tag
		for _, evidence := range list("acceptance-evidence-id") {
			tags = append(tags, nostr.Tag{"t", evidence})
		}
		event, err = board.NewStatus(nostr.Now(), nostr.KindStatusClosed, ref, str("reason"), tags...)
	case "comment add":
		event, err = board.NewComment(nostr.Now(), ref, note)
	case "escalate":
		event, err = board.NewEscalation(nostr.Now(), ref, note)
	}
	if op != "claim" {
		if err != nil {
			return exitError(exitUsage, err)
		}
		if err = signer.SignEvent(ctx, &event); err != nil {
			return err
		}
		if op == "create" {
			ref = board.Reference(event)
		}
		ack, err = client.Publish(ctx, event)
	}
	return emitBoardWrite(cmd, op, ref, event, grant, ack, boardWriteError(ctx, op, err))
}

func boardFilters(cfg boardConfig, id string, coordinate bool, op string) []nostr.Filter {
	ids := []string{}
	for _, role := range board.Roles() {
		ids = append(ids, board.RoleListID(role))
	}
	filters := []nostr.Filter{
		{Kinds: []nostr.Kind{board.ListKind}, Authors: []nostr.PubKey{cfg.owner}, Tags: nostr.TagMap{"d": ids}},
		{Kinds: []nostr.Kind{board.StateKind}, Tags: nostr.TagMap{}},
		{Kinds: []nostr.Kind{board.StateKind}, Authors: []nostr.PubKey{cfg.grant}, Tags: nostr.TagMap{}},
		{Kinds: board.StatusKinds},
	}
	if !coordinate && op != "ready" && op != "escalations" {
		filters[1].Tags["d"] = []string{id}
		return filters[:2] // Resolve only the definition; scope related events by coordinate.
	}
	if coordinate {
		author, taskID, _ := board.ParseAddress(id)
		filters[1].Authors = []nostr.PubKey{author}
		filters[1].Tags["d"] = []string{taskID}
		filters[2].Tags["d"] = []string{id}
		filters[3].Tags = nostr.TagMap{"a": {id}}
		if op == "get" {
			filters = append(filters, nostr.Filter{Kinds: []nostr.Kind{nostr.KindComment}, Tags: nostr.TagMap{"A": {id}}})
		}
	}
	return filters
}

func resolveBoardTask(state board.State, id string, coordinate bool) (string, error) {
	ref := ""
	for key := range state.Tasks {
		_, short, _ := board.ParseAddress(key)
		if (coordinate && key == id) || (!coordinate && short == id) {
			if ref != "" {
				return "", exitError(exitUsage, fmt.Errorf("task ID %q is ambiguous; use the full coordinate", id))
			}
			ref = key
		}
	}
	if ref == "" {
		return "", exitError(exitNotFound, fmt.Errorf("task %s not found", id))
	}
	return ref, nil
}

func boardRecord(ref string, v *board.TaskView) taskRecordJSON {
	owner, id, _ := board.ParseAddress(ref)
	title, description, _ := strings.Cut(v.Content, "\n\n")
	status := "open"
	switch v.Status {
	case nostr.KindStatusDraft:
		status = "draft"
	case nostr.KindStatusApplied, nostr.KindStatusClosed:
		status = "closed"
	}
	task := &taskmodel.IssueDocument{ID: id, Title: title, Description: description, Status: status, Owner: owner.Hex(), Labels: v.Labels, DependsOn: v.Dependencies, Assignee: v.Holder}
	for _, e := range v.Comments {
		task.Comments = append(task.Comments, taskmodel.CommentDocument{ID: e.ID.Hex(), IssueID: id, Author: e.PubKey.Hex(), Text: e.Content, Created: time.Unix(int64(e.CreatedAt), 0).UTC().Format(time.RFC3339)})
	}
	return taskRecordJSON{Coordinate: ref, GrantExpires: v.Expires, Task: task, EvidenceIDs: []string{}}
}

func boardReady(cmd *cobra.Command, state board.State, events []nostr.Event, owner, caller nostr.PubKey, role string, labels []string) error {
	records := []taskRecordJSON{}
	members := board.RoleMembers(owner, events)
	for _, r := range board.Roles() {
		if (role != "" && role != r) || (role == "" && caller != owner && !members[caller][r]) {
			continue
		}
		for _, ref := range state.Ready[r] {
			if containsAll(state.Tasks[ref].Labels, labels) {
				records = append(records, boardRecord(ref, state.Tasks[ref]))
			}
		}
	}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), taskListEnvelope{Schema: "nostrig.task-ready.v1", Count: len(records), Tasks: records})
	}
	for _, r := range records {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", r.Coordinate, r.Task.Title); err != nil {
			return err
		}
	}
	return nil
}

func boardWriteError(ctx context.Context, op string, err error) error {
	if err == nil {
		return nil
	}
	var incomplete boardclient.Incomplete
	var rejected boardclient.Rejection
	var lost boardclient.ClaimLost
	switch {
	case errors.As(err, &incomplete):
		return exitError(exitIncomplete, err)
	case errors.As(err, &lost):
		return exitError(exitConflict, err)
	case errors.As(err, &rejected):
		reason := string(rejected)
		if op == "claim" && strings.HasPrefix(reason, "claimed:") {
			return exitError(exitConflict, err)
		}
		if reason == "blocked: task not found" {
			return exitError(exitNotFound, err)
		}
		return exitError(exitRejected, err)
	case errors.Is(ctx.Err(), context.Canceled):
		return ctx.Err()
	default:
		return exitError(exitTimeout, fmt.Errorf("board outcome not confirmed; get the task before retrying: %w", err))
	}
}

func emitBoardWrite(cmd *cobra.Command, op, ref string, event, grant nostr.Event, ack bool, err error) error {
	if event.ID == (nostr.ID{}) {
		return err
	}
	if agentJSON(cmd) {
		env := mutationEnvelope{Schema: "nostrig.mutation.v1", Operation: "task." + strings.ReplaceAll(op, " ", "."), RequestEventID: event.ID.Hex(),
			Acknowledged: ack, Ambiguous: commandErrorExitCode(err) == exitTimeout, EvidenceIDs: []string{}, SubmittedEvidenceIDs: []string{}}
		result := map[string]any{"coordinate": ref}
		if ack {
			env.PublishedEventID = event.ID.Hex()
		}
		if grant.Kind != 0 {
			result["grant_event_id"] = grant.ID.Hex()
			result["expires_at"] = board.Expiration(grant)
		}
		env.Result, _ = json.Marshal(result)
		if err != nil {
			env.Error = err.Error()
			env.ErrorCode = commandErrorExitCode(err)
		}
		if writeErr := writeJSON(cmd.OutOrStdout(), env); writeErr != nil {
			return writeErr
		}
	} else if err == nil {
		if grant.Kind != 0 {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%d\n", ref, grant.ID.Hex(), board.Expiration(grant))
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", ref, event.ID.Hex())
		}
	}
	return err
}

func boardEscalations(cmd *cobra.Command, state board.State) error {
	type entry struct {
		Coordinate           string          `json:"coordinate"`
		OldestOpenEscalation nostr.Timestamp `json:"oldest_open_escalation"`
	}
	entries := make([]entry, 0, len(state.Escalations))
	for _, ref := range state.Escalations {
		entries = append(entries, entry{ref, *state.Tasks[ref].OldestOpenEscalation})
	}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), struct {
			Schema      string  `json:"schema"`
			Count       int     `json:"count"`
			Escalations []entry `json:"escalations"`
		}{"nostrig.task-escalations.v1", len(entries), entries})
	}
	for _, item := range entries {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%d\n", item.Coordinate, item.OldestOpenEscalation); err != nil {
			return err
		}
	}
	return nil
}
