package importinterchange

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	githubapi "github.com/chebizarro/nostrig/internal/github"
	gitlabapi "github.com/chebizarro/nostrig/internal/gitlab"
)

const maximumSnapshotPages = 1000

type GitHubIssueReader interface {
	ListIssues(context.Context, githubapi.RepositoryKey, string, githubapi.PageOptions) (githubapi.IssuePage, error)
	ListIssueComments(context.Context, githubapi.RepositoryKey, int64, githubapi.PageOptions) (githubapi.IssueCommentPage, error)
}

type GitLabIssueReader interface {
	ListIssues(context.Context, gitlabapi.RepositoryKey, gitlabapi.PageOptions) (gitlabapi.IssuePage, error)
	ListIssueNotes(context.Context, gitlabapi.RepositoryKey, int64, gitlabapi.PageOptions) (gitlabapi.IssueNotePage, error)
}

// FetchGitHubSnapshot is a read-only, bounded snapshot fetch. It follows the
// existing client's pagination and transport policy, translates every page to
// canonical interchange data, and performs no remote or manifest mutation.
func FetchGitHubSnapshot(ctx context.Context, client GitHubIssueReader, owner, repository, state string, mapping Mapping) (VendorResult, error) {
	owner, repository = strings.TrimSpace(owner), strings.TrimSpace(repository)
	if client == nil || owner == "" || repository == "" {
		return VendorResult{}, fmt.Errorf("GitHub issue snapshot requires a client and owner/repository")
	}
	key := githubapi.RepositoryKey{Owner: owner, Repo: repository}
	scope := owner + "/" + repository
	doc := Document{Schema: Schema, Source: GitHubSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}
	projects := map[string]bool{}
	for page, count := 1, 0; page != 0; count++ {
		if count >= maximumSnapshotPages {
			return VendorResult{}, fmt.Errorf("GitHub issue snapshot exceeds %d pages", maximumSnapshotPages)
		}
		result, err := client.ListIssues(ctx, key, state, githubapi.PageOptions{Page: page, Limit: githubapi.MaximumPageLimit})
		if err != nil {
			return VendorResult{}, err
		}
		for _, issue := range result.Issues {
			originalID := scope + "#" + strconv.FormatInt(issue.Number, 10)
			task := Task{OriginalID: originalID, Title: issue.Title, Description: issue.Body, State: issue.State, Priority: 0,
				CreatedAt: formatVendorTime(issue.CreatedAt), UpdatedAt: formatVendorTime(issue.UpdatedAt)}
			for _, label := range issue.Labels {
				task.Labels = append(task.Labels, label.Name)
			}
			if issue.Assignee != nil && strings.TrimSpace(issue.Assignee.Login) != "" {
				task.Assignee = "github-user:" + strings.TrimSpace(issue.Assignee.Login)
				if _, ok := doc.Principals[task.Assignee]; !ok {
					doc.Principals[task.Assignee] = Principal{Placeholder: task.Assignee}
				}
			}
			if issue.Milestone != nil {
				projectID := "github:" + scope + ":milestone:" + strconv.FormatInt(issue.Milestone.Number, 10)
				task.Project = projectID
				if !projects[projectID] {
					projects[projectID] = true
					doc.Projects = append(doc.Projects, Project{OriginalID: projectID, Name: issue.Milestone.Title, Description: issue.Milestone.Description})
				}
			}
			comments, err := fetchGitHubComments(ctx, client, key, issue.Number, originalID)
			if err != nil {
				return VendorResult{}, err
			}
			task.Comments = comments
			doc.Tasks = append(doc.Tasks, task)
		}
		if result.NextPage == page {
			return VendorResult{}, fmt.Errorf("GitHub issue pagination did not advance from page %d", page)
		}
		page = result.NextPage
	}
	return VendorResult{Document: normalize(doc), Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}, nil
}

func fetchGitHubComments(ctx context.Context, client GitHubIssueReader, key githubapi.RepositoryKey, number int64, taskID string) ([]Comment, error) {
	var out []Comment
	for page, count := 1, 0; page != 0; count++ {
		if count >= maximumSnapshotPages {
			return nil, fmt.Errorf("GitHub comments for %s exceed %d pages", taskID, maximumSnapshotPages)
		}
		result, err := client.ListIssueComments(ctx, key, number, githubapi.PageOptions{Page: page, Limit: githubapi.MaximumPageLimit})
		if err != nil {
			return nil, err
		}
		for _, comment := range result.Comments {
			out = append(out, Comment{OriginalID: taskID + "/comment-" + strconv.FormatInt(comment.ID, 10), Body: comment.Body,
				Author: comment.User.Login, CreatedAt: formatVendorTime(comment.CreatedAt)})
		}
		if result.NextPage == page {
			return nil, fmt.Errorf("GitHub comment pagination did not advance from page %d", page)
		}
		page = result.NextPage
	}
	return out, nil
}

// FetchGitLabSnapshot is the GitLab counterpart to FetchGitHubSnapshot. IIDs
// are scoped by project path before becoming imported aliases, preventing two
// projects' identical local issue numbers from sharing deterministic task IDs.
func FetchGitLabSnapshot(ctx context.Context, client GitLabIssueReader, project string, mapping Mapping) (VendorResult, error) {
	project = strings.Trim(strings.TrimSpace(project), "/")
	if client == nil || project == "" {
		return VendorResult{}, fmt.Errorf("GitLab issue snapshot requires a client and project")
	}
	key := gitlabapi.RepositoryKey{Project: project}
	doc := Document{Schema: Schema, Source: GitLabSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}
	projects := map[string]bool{}
	cursor := ""
	for count := 0; ; count++ {
		if count >= maximumSnapshotPages {
			return VendorResult{}, fmt.Errorf("GitLab issue snapshot exceeds %d pages", maximumSnapshotPages)
		}
		result, err := client.ListIssues(ctx, key, gitlabapi.PageOptions{Cursor: cursor, Limit: gitlabapi.MaximumPageLimit})
		if err != nil {
			return VendorResult{}, err
		}
		for _, issue := range result.Issues {
			originalID := project + "#" + strconv.FormatInt(issue.IID, 10)
			task := Task{OriginalID: originalID, Title: issue.Title, Description: issue.Description, State: issue.State, Priority: 0,
				Labels: append([]string(nil), issue.Labels...), CreatedAt: formatVendorTime(issue.CreatedAt), UpdatedAt: formatVendorTime(issue.UpdatedAt)}
			if issue.Assignee != nil && strings.TrimSpace(issue.Assignee.Username) != "" {
				task.Assignee = "gitlab-user:" + strings.TrimSpace(issue.Assignee.Username)
				if _, ok := doc.Principals[task.Assignee]; !ok {
					doc.Principals[task.Assignee] = Principal{Placeholder: task.Assignee}
				}
			}
			if issue.Milestone != nil {
				projectID := "gitlab:" + project + ":milestone:" + strconv.FormatInt(issue.Milestone.IID, 10)
				task.Project = projectID
				if !projects[projectID] {
					projects[projectID] = true
					doc.Projects = append(doc.Projects, Project{OriginalID: projectID, Name: issue.Milestone.Title, Description: issue.Milestone.Description})
				}
			}
			comments, err := fetchGitLabNotes(ctx, client, key, issue.IID, originalID)
			if err != nil {
				return VendorResult{}, err
			}
			task.Comments = comments
			doc.Tasks = append(doc.Tasks, task)
		}
		if result.NextCursor == "" {
			break
		}
		if result.NextCursor == cursor {
			return VendorResult{}, fmt.Errorf("GitLab issue pagination did not advance from %q", cursor)
		}
		cursor = result.NextCursor
	}
	return VendorResult{Document: normalize(doc), Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}, nil
}

func fetchGitLabNotes(ctx context.Context, client GitLabIssueReader, key gitlabapi.RepositoryKey, iid int64, taskID string) ([]Comment, error) {
	var out []Comment
	cursor := ""
	for count := 0; ; count++ {
		if count >= maximumSnapshotPages {
			return nil, fmt.Errorf("GitLab notes for %s exceed %d pages", taskID, maximumSnapshotPages)
		}
		result, err := client.ListIssueNotes(ctx, key, iid, gitlabapi.PageOptions{Cursor: cursor, Limit: gitlabapi.MaximumPageLimit})
		if err != nil {
			return nil, err
		}
		for _, note := range result.Notes {
			author := strings.TrimSpace(note.Author.Username)
			if author == "" {
				author = strings.TrimSpace(note.Author.Name)
			}
			out = append(out, Comment{OriginalID: taskID + "/note-" + strconv.FormatInt(note.ID, 10), Body: note.Body,
				Author: author, CreatedAt: formatVendorTime(note.CreatedAt)})
		}
		if result.NextCursor == "" {
			break
		}
		if result.NextCursor == cursor {
			return nil, fmt.Errorf("GitLab note pagination did not advance from %q", cursor)
		}
		cursor = result.NextCursor
	}
	return out, nil
}

func formatVendorTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}
