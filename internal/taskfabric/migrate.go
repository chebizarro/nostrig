package taskfabric

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type MigrateOptions struct {
	OutDir          string
	CanonicalAuthor string
	Relays          []string
	Signer          nip34.Signer
	Publisher       EventPublisher
	DryRun          bool
	At              time.Time

	// CommentImportBatchID opts into deterministic internal V3 import plans.
	// Application composition executes these through the durable comment bundle
	// path before replacing any compatibility event that omits embedded bodies.
	CommentImportBatchID string
	CommentPolicies      map[string]PolicyReference
}

type MigrateResult struct {
	Export         *beadspb.Export
	Events         []*gonostr.Event
	CommentImports []CommentMutationRequest
	PublishedCount int
}

func LoadLocalExport(outDir string) (*beadspb.Export, error) {
	issues, err := LoadLocalIssues(outDir)
	if err != nil {
		return nil, err
	}
	epics, err := loadLocalEpics(outDir)
	if err != nil {
		return nil, err
	}
	export := &beadspb.Export{Epics: epics}
	for _, snap := range issues {
		if snap != nil {
			export.Issues = append(export.Issues, snap.ToIssue())
		}
	}
	sort.Slice(export.Issues, func(i, j int) bool { return export.Issues[i].Id < export.Issues[j].Id })
	return export, nil
}

func Migrate(ctx context.Context, opts MigrateOptions) (*MigrateResult, error) {
	export, err := LoadLocalExport(opts.OutDir)
	if err != nil {
		return nil, err
	}
	at := opts.At.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	events, err := nip34.BuildCanonicalEvents(export, opts.CanonicalAuthor, at)
	if err != nil {
		return nil, err
	}
	result := &MigrateResult{Export: export, Events: events}
	if strings.TrimSpace(opts.CommentImportBatchID) != "" {
		result.CommentImports, err = BuildLegacyCommentImportRequests(export, opts.CommentImportBatchID, at, opts.CommentPolicies)
		if err != nil {
			return nil, err
		}
	}
	if opts.DryRun || len(events) == 0 {
		return result, nil
	}
	if opts.Signer == nil {
		return nil, fmt.Errorf("migrate requires signer")
	}
	publisher := opts.Publisher
	if publisher == nil {
		publisher = nip34.NewPublisher()
	}
	relays := cleanStrings(opts.Relays)
	if len(relays) == 0 {
		return nil, fmt.Errorf("migrate requires at least one relay")
	}
	if err := publishResultError(publisher.Publish(ctx, relays, opts.Signer, events)); err != nil {
		return nil, err
	}
	result.PublishedCount = len(events)
	return result, nil
}

const LegacyCommentImportSource = "cascadia.task-state.v2"

// BuildLegacyCommentImportRequests translates frozen embedded V2 comments into
// deterministic internal-only V3 creates. BaseEventID is intentionally left for
// the durable sequential migration runner, because every accepted import
// advances the compatibility event used by the next request.
func BuildLegacyCommentImportRequests(export *beadspb.Export, batchID string, at time.Time, policies map[string]PolicyReference) ([]CommentMutationRequest, error) {
	batchID = strings.TrimSpace(batchID)
	if export == nil || batchID == "" || at.IsZero() {
		return nil, fmt.Errorf("export, comment import batch ID, and timestamp are required")
	}
	var requests []CommentMutationRequest
	for _, issue := range export.Issues {
		if issue == nil || len(issue.Comments) == 0 {
			continue
		}
		document, err := taskmodel.FromProto(issue)
		if err != nil {
			return nil, fmt.Errorf("normalize legacy task %s comments: %w", issue.Id, err)
		}
		repository := strings.TrimSpace(issue.Repository)
		if repository == "" && issue.Metadata != nil {
			repository = strings.TrimSpace(issue.Metadata.Custom["nip34.repo_addr"])
		}
		policy := policies[repository]
		if repository == "" || strings.TrimSpace(policy.Coordinate) == "" || strings.TrimSpace(policy.EventID) == "" {
			return nil, fmt.Errorf("comment import policy is required for task %s repository %s", issue.Id, repository)
		}
		for _, comment := range document.Comments {
			if strings.TrimSpace(comment.Text) == "" {
				return nil, fmt.Errorf("legacy comment %s on task %s has an empty body", comment.ID, issue.Id)
			}
			payload := protocol.CommentAppendPayload{
				Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
				Body: comment.Text, AssertedAuthor: strings.TrimSpace(comment.Author),
			}
			if strings.TrimSpace(comment.Created) != "" {
				created, err := time.Parse(time.RFC3339Nano, comment.Created)
				if err != nil || created.Unix() <= 0 {
					return nil, fmt.Errorf("legacy comment %s on task %s has invalid created_at", comment.ID, issue.Id)
				}
				seconds := created.Unix()
				payload.AssertedCreatedAt = &seconds
			}
			request := CommentMutationRequest{
				CommandID:  stableMutationID("comment-import", batchID, issue.Id, comment.ID),
				Repository: repository, TaskID: issue.Id, At: at, Policy: policy, Payload: payload,
				Import: &protocol.ImportMetadata{BatchID: batchID, Source: LegacyCommentImportSource, SourceID: comment.ID},
			}
			if _, err := CompileCommentMutation(request); err != nil {
				return nil, fmt.Errorf("compile legacy comment %s on task %s: %w", comment.ID, issue.Id, err)
			}
			requests = append(requests, request)
		}
	}
	sort.SliceStable(requests, func(i, j int) bool {
		left, right := requests[i], requests[j]
		leftAt, rightAt := left.Payload.AssertedCreatedAt, right.Payload.AssertedCreatedAt
		if (leftAt == nil) != (rightAt == nil) {
			return leftAt == nil
		}
		if leftAt != nil && *leftAt != *rightAt {
			return *leftAt < *rightAt
		}
		if left.Import.SourceID != right.Import.SourceID {
			return left.Import.SourceID < right.Import.SourceID
		}
		return left.TaskID < right.TaskID
	})
	return requests, nil
}

// AcceptedLegacyCommentImport is the rich-projection identity required before a
// migration may replace a V2 event while omitting its embedded comment bodies.
type AcceptedLegacyCommentImport struct {
	TaskID   string
	Source   string
	SourceID string
}

// ValidateLegacyCommentCutover proves that every embedded comment remains
// readable through an accepted V3 import or an explicitly retained legacy
// export source.
func ValidateLegacyCommentCutover(export *beadspb.Export, accepted []AcceptedLegacyCommentImport, retainLegacyExport bool) error {
	if export == nil {
		return fmt.Errorf("export is required")
	}
	if retainLegacyExport {
		return nil
	}
	available := make(map[string]struct{}, len(accepted))
	for _, identity := range accepted {
		if strings.TrimSpace(identity.Source) != LegacyCommentImportSource || strings.TrimSpace(identity.TaskID) == "" || strings.TrimSpace(identity.SourceID) == "" {
			return fmt.Errorf("invalid accepted legacy comment import identity")
		}
		key := strings.TrimSpace(identity.TaskID) + "\x00" + strings.TrimSpace(identity.SourceID)
		if _, duplicate := available[key]; duplicate {
			return fmt.Errorf("duplicate accepted legacy comment import %s/%s", identity.TaskID, identity.SourceID)
		}
		available[key] = struct{}{}
	}
	for _, issue := range export.Issues {
		if issue == nil {
			continue
		}
		for _, comment := range issue.Comments {
			if comment == nil {
				continue
			}
			key := strings.TrimSpace(issue.Id) + "\x00" + strings.TrimSpace(comment.Id)
			if _, ok := available[key]; !ok {
				return fmt.Errorf("legacy comment %s on task %s is not covered by an accepted V3 import", comment.Id, issue.Id)
			}
		}
	}
	return nil
}

func loadLocalEpics(outDir string) ([]*beadspb.Epic, error) {
	path := filepath.Join(strings.TrimSpace(outDir), ".beads", "epics.jsonl")
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []*beadspb.Epic
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return nil, fmt.Errorf("decode local epic %s: %w", path, err)
		}
		epic := epicFromRaw(raw)
		if strings.TrimSpace(epic.Id) != "" {
			out = append(out, epic)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Id < out[j].Id })
	return out, nil
}

func epicFromRaw(raw map[string]json.RawMessage) *beadspb.Epic {
	epic := &beadspb.Epic{Id: rawString(raw, "id"), Name: rawString(raw, "name"), Description: rawString(raw, "description"), Status: nip34.ParseStatus(rawString(raw, "status")), Metadata: &beadspb.Metadata{Custom: map[string]string{}}}
	if epic.Name == "" {
		epic.Name = epic.Id
	}
	if created, err := parseTime(firstRawString(raw, "created", "created_at")); err == nil && !created.IsZero() {
		epic.Created = timestamppb.New(created)
	}
	if updated, err := parseTime(firstRawString(raw, "updated", "updated_at")); err == nil && !updated.IsZero() {
		epic.Updated = timestamppb.New(updated)
	}
	for k, v := range rawMap(raw, "metadata") {
		epic.Metadata.Custom[k] = fmt.Sprint(v)
	}
	return epic
}
