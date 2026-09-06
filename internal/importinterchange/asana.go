package importinterchange

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const maximumAsanaExportBytes int64 = 512 << 20

type asanaExport struct {
	Tasks    []asanaTask    `json:"tasks"`
	Projects []asanaProject `json:"projects"`
	Users    []asanaUser    `json:"users"`
}
type asanaProject struct {
	GID   string `json:"gid"`
	Name  string `json:"name"`
	Notes string `json:"notes"`
}
type asanaUser struct {
	GID   string `json:"gid"`
	Name  string `json:"name"`
	Email string `json:"email"`
}
type asanaTask struct {
	GID        string `json:"gid"`
	Name       string `json:"name"`
	Notes      string `json:"notes"`
	Completed  bool   `json:"completed"`
	CreatedAt  string `json:"created_at"`
	ModifiedAt string `json:"modified_at"`
	Parent     *struct {
		GID string `json:"gid"`
	} `json:"parent"`
	Assignee *asanaUser `json:"assignee"`
	Projects []struct {
		GID  string `json:"gid"`
		Name string `json:"name"`
	} `json:"projects"`
	Tags []struct {
		Name string `json:"name"`
	} `json:"tags"`
	Stories []struct {
		GID             string     `json:"gid"`
		Type            string     `json:"type"`
		ResourceSubtype string     `json:"resource_subtype"`
		Text            string     `json:"text"`
		CreatedAt       string     `json:"created_at"`
		CreatedBy       *asanaUser `json:"created_by"`
	} `json:"stories"`
}

// DecodeAsanaJSON translates Asana export files. It accepts the current
// resource-export JSON Lines form (one object with resource_type per line),
// including its gzip container. Task gids are original IDs, first project
// membership is retained, parent gids preserve
// nesting, tags become labels, and comment stories become imported notes.
func DecodeAsanaJSON(r io.Reader, source string, mapping Mapping) (VendorResult, error) {
	buffered := bufio.NewReader(r)
	input := io.Reader(buffered)
	if magic, err := buffered.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		compressed, err := gzip.NewReader(buffered)
		if err != nil {
			return VendorResult{}, fmt.Errorf("decode Asana JSON export gzip: %w", err)
		}
		defer compressed.Close()
		input = compressed
	}
	raw, err := io.ReadAll(io.LimitReader(input, maximumAsanaExportBytes+1))
	if err != nil {
		return VendorResult{}, fmt.Errorf("decode Asana JSON export: %w", err)
	}
	if int64(len(raw)) > maximumAsanaExportBytes {
		return VendorResult{}, fmt.Errorf("Asana JSON export exceeds %d bytes", maximumAsanaExportBytes)
	}
	if err := ValidUTF8(raw); err != nil {
		return VendorResult{}, err
	}
	export, err := decodeAsanaExport(bytes.NewReader(raw))
	if err != nil {
		return VendorResult{}, err
	}
	doc := Document{Schema: Schema, Source: AsanaSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}
	projects := map[string]bool{}
	addProject := func(project asanaProject) {
		project.GID = strings.TrimSpace(project.GID)
		if project.GID == "" || projects[project.GID] {
			return
		}
		projects[project.GID] = true
		doc.Projects = append(doc.Projects, Project{OriginalID: project.GID, Name: strings.TrimSpace(project.Name), Description: project.Notes})
	}
	for _, project := range export.Projects {
		addProject(project)
	}
	for _, user := range export.Users {
		addAsanaPlaceholder(doc.Principals, user.GID, firstVendor(user.Email, user.Name))
	}
	for _, sourceTask := range export.Tasks {
		state := "open"
		if sourceTask.Completed {
			state = "completed"
		}
		task := Task{OriginalID: strings.TrimSpace(sourceTask.GID), Title: strings.TrimSpace(sourceTask.Name), Description: sourceTask.Notes,
			State: state, Priority: 0, CreatedAt: normalizeVendorTime(sourceTask.CreatedAt), UpdatedAt: normalizeVendorTime(sourceTask.ModifiedAt)}
		if sourceTask.Parent != nil {
			task.Parent = strings.TrimSpace(sourceTask.Parent.GID)
		}
		if len(sourceTask.Projects) != 0 {
			task.Project = strings.TrimSpace(sourceTask.Projects[0].GID)
			addProject(asanaProject{GID: sourceTask.Projects[0].GID, Name: sourceTask.Projects[0].Name})
		}
		if sourceTask.Assignee != nil && strings.TrimSpace(sourceTask.Assignee.GID) != "" {
			task.Assignee = "asana-user:" + strings.TrimSpace(sourceTask.Assignee.GID)
			addAsanaPlaceholder(doc.Principals, sourceTask.Assignee.GID, firstVendor(sourceTask.Assignee.Email, sourceTask.Assignee.Name))
		}
		for _, tag := range sourceTask.Tags {
			if name := strings.TrimSpace(tag.Name); name != "" {
				task.Labels = append(task.Labels, name)
			}
		}
		for _, story := range sourceTask.Stories {
			storyType := strings.ToLower(strings.TrimSpace(firstVendor(story.ResourceSubtype, story.Type)))
			if storyType != "comment" && storyType != "comment_added" {
				continue
			}
			author := ""
			if story.CreatedBy != nil {
				author = strings.TrimSpace(story.CreatedBy.Name)
			}
			task.Comments = append(task.Comments, Comment{OriginalID: strings.TrimSpace(story.GID), Body: story.Text, Author: author, CreatedAt: normalizeVendorTime(story.CreatedAt)})
		}
		doc.Tasks = append(doc.Tasks, task)
	}
	return VendorResult{Document: normalize(doc), Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}, nil
}

func decodeAsanaExport(r io.Reader) (asanaExport, error) {
	dec := json.NewDecoder(r)
	var first json.RawMessage
	if err := dec.Decode(&first); err != nil {
		return asanaExport{}, fmt.Errorf("decode Asana JSON export: %w", err)
	}
	out := asanaExport{Tasks: []asanaTask{}, Projects: []asanaProject{}, Users: []asanaUser{}}
	for record := first; len(record) != 0; {
		var kind struct {
			ResourceType string `json:"resource_type"`
		}
		if err := json.Unmarshal(record, &kind); err != nil {
			return asanaExport{}, fmt.Errorf("decode Asana JSON export: %w", err)
		}
		switch strings.TrimSpace(kind.ResourceType) {
		case "task":
			var task asanaTask
			if err := json.Unmarshal(record, &task); err != nil {
				return asanaExport{}, fmt.Errorf("decode Asana task: %w", err)
			}
			out.Tasks = append(out.Tasks, task)
		case "project":
			var project asanaProject
			if err := json.Unmarshal(record, &project); err != nil {
				return asanaExport{}, fmt.Errorf("decode Asana project: %w", err)
			}
			out.Projects = append(out.Projects, project)
		case "user":
			var user asanaUser
			if err := json.Unmarshal(record, &user); err != nil {
				return asanaExport{}, fmt.Errorf("decode Asana user: %w", err)
			}
			out.Users = append(out.Users, user)
		default:
			return asanaExport{}, fmt.Errorf("decode Asana JSON export: unsupported resource_type %q", kind.ResourceType)
		}
		record = nil
		if err := dec.Decode(&record); err != nil {
			if err == io.EOF {
				break
			}
			return asanaExport{}, fmt.Errorf("decode Asana JSON export: %w", err)
		}
	}
	return out, nil
}

func addAsanaPlaceholder(principals map[string]Principal, gid, label string) {
	gid = strings.TrimSpace(gid)
	if gid == "" {
		return
	}
	key := "asana-user:" + gid
	if _, exists := principals[key]; !exists {
		principals[key] = Principal{Placeholder: "asana-user:" + firstVendor(label, gid)}
	}
}

// DecodeShortcutJSON is the named follow-up skeleton for
// nostrig-5109-shortcut-export. Shortcut workspace exports require a separate
// join across stories, epics, iterations, members, and comment files; treating
// one file as complete would silently lose references.
func DecodeShortcutJSON(io.Reader, string, Mapping) (VendorResult, error) {
	return VendorResult{}, fmt.Errorf("shortcut-json is deferred to follow-up nostrig-5109-shortcut-export: a complete workspace export join is required")
}
