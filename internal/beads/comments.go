package beads

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	pb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

// CommentProjectionSource supplies one completeness-qualified active-generation
// task projection. Indexer satisfies this interface directly.
type CommentProjectionSource interface {
	Comments(context.Context, indexstore.TaskKey, indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error)
}

// CommentProjectionSourceFunc adapts a function for application composition and tests.
type CommentProjectionSourceFunc func(context.Context, indexstore.TaskKey, indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error)

func (f CommentProjectionSourceFunc) Comments(ctx context.Context, key indexstore.TaskKey, query indexstore.CommentQuery) (indexstore.CommentQueryResult, bool, error) {
	return f(ctx, key, query)
}

// CommentExportOptions controls only completeness policy. Strict is the default.
type CommentExportOptions struct {
	AllowIncomplete bool
}

type commentExportCandidate struct {
	document    taskmodel.CommentDocument
	mode        protocol.CommentMode
	precedence  int
	canonicalID string
}

const (
	commentPrecedenceNative = iota + 1
	commentPrecedenceImported
	commentPrecedenceLegacy
)

func joinedCommentDocuments(ctx context.Context, issue *pb.Issue, source CommentProjectionSource, options CommentExportOptions) ([]taskmodel.CommentDocument, error) {
	candidates, err := joinedCommentCandidates(ctx, issue, source, options)
	if err != nil {
		return nil, err
	}
	comments := make([]taskmodel.CommentDocument, 0, len(candidates))
	for _, candidate := range candidates {
		comments = append(comments, candidate.document)
	}
	return comments, nil
}

// joinedCommentCandidates is the single collision/normalization seam used by
// portable embedded comments and full interchange comment records. The latter
// additionally retain the V3 note mode when the winning candidate has one.
func joinedCommentCandidates(ctx context.Context, issue *pb.Issue, source CommentProjectionSource, options CommentExportOptions) ([]commentExportCandidate, error) {
	if issue == nil {
		return nil, fmt.Errorf("issue is required")
	}
	document, err := taskmodel.FromProto(issue)
	if err != nil {
		return nil, err
	}
	candidates := make([]commentExportCandidate, 0, len(document.Comments))
	for _, comment := range document.Comments {
		candidates = append(candidates, commentExportCandidate{document: comment, mode: protocol.CommentModeComment, precedence: commentPrecedenceLegacy})
	}

	repository := strings.TrimSpace(issue.Repository)
	if repository == "" && issue.Metadata != nil {
		repository = strings.TrimSpace(issue.Metadata.Custom["nip34.repo_addr"])
	}
	if repository != "" {
		if source == nil {
			return nil, fmt.Errorf("comment projection source is required for repository task %s", issue.Id)
		}
		result, found, err := source.Comments(ctx, indexstore.TaskKey{Repository: repository, TaskID: issue.Id}, indexstore.CommentQuery{IncludeDeleted: true})
		if err != nil {
			return nil, fmt.Errorf("read comments for task %s: %w", issue.Id, err)
		}
		if !found && !options.AllowIncomplete {
			return nil, fmt.Errorf("task %s comment projection is unavailable", issue.Id)
		}
		if found {
			if !options.AllowIncomplete && (result.Completeness != indexstore.CompletenessComplete || result.MissingSeedProvenance) {
				return nil, fmt.Errorf("task %s comment projection is %s or missing seed provenance", issue.Id, result.Completeness)
			}
			for _, projection := range result.Comments {
				current := projection.Current
				if current.Deleted {
					continue
				}
				exportedID := strings.TrimSpace(current.ID)
				author := strings.TrimSpace(current.Creator)
				createdAt := current.CreatedAt
				precedence := commentPrecedenceNative
				if current.Import != nil && strings.TrimSpace(current.Import.SourceID) != "" {
					exportedID = strings.TrimSpace(current.Import.SourceID)
					precedence = commentPrecedenceImported
					if strings.TrimSpace(current.AssertedAuthor) != "" {
						author = strings.TrimSpace(current.AssertedAuthor)
					}
					if current.AssertedCreatedAt != nil {
						createdAt = *current.AssertedCreatedAt
					}
				}
				created := ""
				if createdAt > 0 {
					created = time.Unix(createdAt, 0).UTC().Format(time.RFC3339Nano)
				}
				candidates = append(candidates, commentExportCandidate{
					document: taskmodel.CommentDocument{ID: exportedID, IssueID: issue.Id, Author: author, Text: current.Body, Created: created},
					mode:     current.Mode, precedence: precedence, canonicalID: strings.TrimSpace(current.ID),
				})
			}
		}
	}
	return mergeCommentExportCandidates(issue.Id, candidates)
}

func mergeCommentCandidates(issueID string, input []commentExportCandidate) ([]taskmodel.CommentDocument, error) {
	candidates, err := mergeCommentExportCandidates(issueID, input)
	if err != nil {
		return nil, err
	}
	comments := make([]taskmodel.CommentDocument, 0, len(candidates))
	for _, candidate := range candidates {
		comments = append(comments, candidate.document)
	}
	return comments, nil
}

func mergeCommentExportCandidates(issueID string, input []commentExportCandidate) ([]commentExportCandidate, error) {
	winners := make(map[string]commentExportCandidate, len(input))
	for _, candidate := range input {
		candidate.document.ID = strings.TrimSpace(candidate.document.ID)
		candidate.document.IssueID = strings.TrimSpace(candidate.document.IssueID)
		if candidate.document.IssueID == "" {
			candidate.document.IssueID = strings.TrimSpace(issueID)
		}
		key := candidate.document.IssueID + "\x00" + candidate.document.ID
		current, exists := winners[key]
		if !exists || commentCandidateBefore(candidate, current) {
			winners[key] = candidate
		}
	}
	ordered := make([]commentExportCandidate, 0, len(winners))
	for _, candidate := range winners {
		ordered = append(ordered, candidate)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if left.document.Created != right.document.Created {
			if left.document.Created == "" {
				return true
			}
			if right.document.Created == "" {
				return false
			}
			return left.document.Created < right.document.Created
		}
		if left.document.ID != right.document.ID {
			return left.document.ID < right.document.ID
		}
		return left.canonicalID < right.canonicalID
	})
	comments := make([]taskmodel.CommentDocument, 0, len(ordered))
	for _, candidate := range ordered {
		comments = append(comments, candidate.document)
	}
	normalized, err := taskmodel.NormalizeCommentDocuments(issueID, comments)
	if err != nil {
		return nil, err
	}
	for index := range ordered {
		ordered[index].document = normalized[index]
		if ordered[index].mode == "" {
			ordered[index].mode = protocol.CommentModeComment
		}
	}
	return ordered, nil
}

func commentCandidateBefore(left, right commentExportCandidate) bool {
	if left.precedence != right.precedence {
		return left.precedence < right.precedence
	}
	if left.canonicalID != right.canonicalID {
		return left.canonicalID < right.canonicalID
	}
	if left.document.Created != right.document.Created {
		return left.document.Created < right.document.Created
	}
	if left.document.Author != right.document.Author {
		return left.document.Author < right.document.Author
	}
	return left.document.Text < right.document.Text
}
