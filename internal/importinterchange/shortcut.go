package importinterchange

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Shortcut identifier namespaces.
//
// Shortcut numbers stories, epics, iterations, and legacy projects on four
// INDEPENDENT integer sequences, so epic 42 and iteration 42 and story 42 can
// all exist in one workspace. The canonical document keeps a single original-ID
// space across tasks, projects, and cycles and refuses duplicates, so an
// unprefixed integer would collide -- and the collision would be silent in the
// worst way, binding a story's cycle to an epic that merely shares its number.
//
// Stories use Shortcut's own short reference (sc-123): it is the identifier the
// product itself puts in branch names and commit messages, which is what makes
// an imported alias useful to a human afterwards. The other three are prefixed
// by kind because Shortcut gives them no short form.
const (
	shortcutStoryPrefix     = "sc-"
	shortcutEpicPrefix      = "shortcut-epic:"
	shortcutIterationPrefix = "shortcut-iteration:"
	shortcutProjectPrefix   = "shortcut-project:"
	shortcutMemberPrefix    = "shortcut-user:"
	shortcutCommentPrefix   = "shortcut-comment-"
	shortcutPriorityField   = "priority"
)

type shortcutExport struct {
	Stories      []shortcutStory         `json:"stories"`
	Epics        []shortcutEpic          `json:"epics"`
	Iterations   []shortcutIteration     `json:"iterations"`
	Members      []shortcutMember        `json:"members"`
	Workflows    []shortcutWorkflow      `json:"workflows"`
	Projects     []shortcutLegacyProject `json:"projects"`
	CustomFields []shortcutCustomField   `json:"custom_fields"`
}

type shortcutStory struct {
	ID              int64                      `json:"id"`
	Name            string                     `json:"name"`
	Description     string                     `json:"description"`
	StoryType       string                     `json:"story_type"`
	WorkflowStateID int64                      `json:"workflow_state_id"`
	EpicID          *int64                     `json:"epic_id"`
	IterationID     *int64                     `json:"iteration_id"`
	ProjectID       *int64                     `json:"project_id"`
	ParentStoryID   *int64                     `json:"parent_story_id"`
	Estimate        *int64                     `json:"estimate"`
	OwnerIDs        []string                   `json:"owner_ids"`
	Labels          []shortcutLabel            `json:"labels"`
	Comments        []shortcutComment          `json:"comments"`
	StoryLinks      []shortcutStoryLink        `json:"story_links"`
	Files           []shortcutFile             `json:"files"`
	ExternalLinks   []string                   `json:"external_links"`
	CustomFields    []shortcutStoryCustomField `json:"custom_fields"`
	Archived        bool                       `json:"archived"`
	CreatedAt       string                     `json:"created_at"`
	UpdatedAt       string                     `json:"updated_at"`
}

type shortcutLabel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// shortcutComment carries `text`, not `body`; a deleted comment keeps its row
// and drops its text, which is why an empty one is skipped rather than imported
// as an empty note.
type shortcutComment struct {
	ID        int64  `json:"id"`
	Text      string `json:"text"`
	AuthorID  string `json:"author_id"`
	CreatedAt string `json:"created_at"`
	Deleted   bool   `json:"deleted"`
}

type shortcutStoryLink struct {
	ID        int64  `json:"id"`
	SubjectID int64  `json:"subject_id"`
	ObjectID  int64  `json:"object_id"`
	Verb      string `json:"verb"`
}

type shortcutFile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type shortcutStoryCustomField struct {
	FieldID string `json:"field_id"`
	ValueID string `json:"value_id"`
	Value   string `json:"value"`
}

// shortcutCustomField is the workspace catalog entry. A story's custom field
// carries only field_id and a value string -- it does not name its own field --
// so the catalog is the only thing that can say which value is a priority.
type shortcutCustomField struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type shortcutEpic struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type shortcutIteration struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
}

type shortcutLegacyProject struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type shortcutMember struct {
	ID      string `json:"id"`
	Profile struct {
		Name         string `json:"name"`
		MentionName  string `json:"mention_name"`
		EmailAddress string `json:"email_address"`
	} `json:"profile"`
}

type shortcutWorkflow struct {
	ID     int64                   `json:"id"`
	Name   string                  `json:"name"`
	States []shortcutWorkflowState `json:"states"`
}

type shortcutWorkflowState struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// DecodeShortcutJSON translates a Shortcut workspace export.
//
// The export is one JSON document whose top-level keys are the REST API v3
// resource collections -- stories, epics, iterations, members, workflows,
// projects, custom_fields. Shortcut's own admin export is CSV, so the JSON
// container is the API-collection convention rather than a first-party format;
// every entity inside it is the documented v3 entity, field for field.
//
// The join across those collections is the whole reason this mapper exists
// rather than a single-file reader. A story does not carry the NAME of its
// state: it carries workflow_state_id, an integer that means nothing without
// workflows[].states[]. It does not name its epic, iteration, owner, or comment
// author either -- those are an integer, an integer, a UUID, and a UUID. A
// reader that took one file as complete would produce tasks with empty states
// and unattributed notes, and would do it silently, which is exactly what the
// deferral skeleton refused to ship.
//
// So every reference is resolved against the export and an unresolvable one is
// a named error rather than a dropped field. Stories become tasks under their
// own sc-N identifier, parent_story_id becomes the task parent, epics become
// projects, iterations become cycles, states and priorities go through the
// mapping config, and comments become imported notes with asserted author and
// time. Priorities come from the workspace's own "Priority" custom field, which
// is the only place Shortcut records one.
func DecodeShortcutJSON(r io.Reader, source string, mapping Mapping) (VendorResult, error) {
	var export shortcutExport
	dec := json.NewDecoder(r)
	if err := dec.Decode(&export); err != nil {
		return VendorResult{}, fmt.Errorf("decode Shortcut JSON export: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return VendorResult{}, fmt.Errorf("decode Shortcut JSON export: trailing JSON")
	}

	doc := Document{Schema: Schema, Source: ShortcutSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}
	result := VendorResult{Document: doc, Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}

	// The catalogs are built first so a story can be refused by name rather
	// than quietly emitted with a hole in it.
	states := map[int64]string{}
	for _, workflow := range export.Workflows {
		for _, state := range workflow.States {
			name := strings.TrimSpace(state.Name)
			if name == "" {
				return VendorResult{}, fmt.Errorf("Shortcut workflow %d state %d has no name", workflow.ID, state.ID)
			}
			states[state.ID] = name
		}
	}
	epics := map[int64]bool{}
	for _, epic := range export.Epics {
		epics[epic.ID] = true
		result.Document.Projects = append(result.Document.Projects, Project{
			OriginalID: shortcutEpicPrefix + shortcutID(epic.ID), Name: shortcutName(epic.Name, "epic", epic.ID), Description: epic.Description,
		})
	}
	legacyProjects := map[int64]bool{}
	for _, project := range export.Projects {
		legacyProjects[project.ID] = true
		result.Document.Projects = append(result.Document.Projects, Project{
			OriginalID: shortcutProjectPrefix + shortcutID(project.ID), Name: shortcutName(project.Name, "project", project.ID), Description: project.Description,
		})
	}
	iterations := map[int64]bool{}
	for _, iteration := range export.Iterations {
		iterations[iteration.ID] = true
		result.Document.Cycles = append(result.Document.Cycles, Cycle{
			OriginalID: shortcutIterationPrefix + shortcutID(iteration.ID), Name: shortcutName(iteration.Name, "iteration", iteration.ID),
			StartsAt: shortcutTime(iteration.StartDate), EndsAt: shortcutTime(iteration.EndDate),
		})
	}
	members := map[string]string{}
	for _, member := range export.Members {
		id := strings.TrimSpace(member.ID)
		if id == "" {
			continue
		}
		label := firstVendor(member.Profile.MentionName, firstVendor(member.Profile.EmailAddress, firstVendor(member.Profile.Name, id)))
		members[id] = label
		key := shortcutMemberPrefix + id
		if _, exists := result.Document.Principals[key]; !exists {
			result.Document.Principals[key] = Principal{Placeholder: shortcutMemberPrefix + label}
		}
	}
	priorityFields := map[string]bool{}
	for _, field := range export.CustomFields {
		if strings.EqualFold(strings.TrimSpace(field.Name), shortcutPriorityField) {
			priorityFields[strings.TrimSpace(field.ID)] = true
		}
	}
	stories := map[int64]bool{}
	for _, story := range export.Stories {
		stories[story.ID] = true
	}

	priorities := map[string]int32{}
	for _, story := range export.Stories {
		id := shortcutStoryPrefix + shortcutID(story.ID)
		state, ok := states[story.WorkflowStateID]
		if !ok {
			// The join is the point. An unknown state id means the export did
			// not carry the workflow that defines it, and a task whose state
			// was invented here would be a lie the mapping config could not
			// catch.
			return VendorResult{}, fmt.Errorf("Shortcut story %s references workflow state %d, which no workflow in this export defines", id, story.WorkflowStateID)
		}
		priority, applied, err := mappedPriority(shortcutPriority(story, priorityFields), mapping)
		if err != nil {
			return VendorResult{}, fmt.Errorf("Shortcut story %s: %w", id, err)
		}
		if applied.Source != "" {
			priorities[applied.Source] = applied.Target
		}
		task := Task{
			OriginalID: id, Title: strings.TrimSpace(story.Name), Description: story.Description,
			State: state, Priority: priority, Estimate: story.Estimate,
			CreatedAt: shortcutTime(story.CreatedAt), UpdatedAt: shortcutTime(story.UpdatedAt),
		}
		for _, label := range story.Labels {
			if name := strings.TrimSpace(label.Name); name != "" {
				task.Labels = append(task.Labels, name)
			}
		}
		if story.ParentStoryID != nil {
			if !stories[*story.ParentStoryID] {
				return VendorResult{}, fmt.Errorf("Shortcut story %s names parent story %s, which is not in this export", id, shortcutStoryPrefix+shortcutID(*story.ParentStoryID))
			}
			task.Parent = shortcutStoryPrefix + shortcutID(*story.ParentStoryID)
		}
		// An epic is the project. Shortcut's legacy per-story project is the
		// fallback and only the fallback: a workspace that still uses both
		// files a story under the epic a human would name it by.
		switch {
		case story.EpicID != nil:
			if !epics[*story.EpicID] {
				return VendorResult{}, fmt.Errorf("Shortcut story %s names epic %d, which is not in this export", id, *story.EpicID)
			}
			task.Project = shortcutEpicPrefix + shortcutID(*story.EpicID)
		case story.ProjectID != nil:
			if !legacyProjects[*story.ProjectID] {
				return VendorResult{}, fmt.Errorf("Shortcut story %s names project %d, which is not in this export", id, *story.ProjectID)
			}
			task.Project = shortcutProjectPrefix + shortcutID(*story.ProjectID)
		}
		if story.IterationID != nil {
			if !iterations[*story.IterationID] {
				return VendorResult{}, fmt.Errorf("Shortcut story %s names iteration %d, which is not in this export", id, *story.IterationID)
			}
			task.Cycle = shortcutIterationPrefix + shortcutID(*story.IterationID)
		}
		// Shortcut allows several owners and the canonical task has one
		// assignee. The first owner is taken and the rest are dropped rather
		// than merged into a name nobody holds; the whole member list still
		// reaches the document as principals.
		for _, owner := range story.OwnerIDs {
			owner = strings.TrimSpace(owner)
			if owner == "" {
				continue
			}
			if _, known := members[owner]; !known {
				return VendorResult{}, fmt.Errorf("Shortcut story %s names owner %s, who is not a member in this export", id, owner)
			}
			task.Assignee = shortcutMemberPrefix + owner
			break
		}
		// A link is written from the subject's side only. Shortcut stores the
		// same link on both stories, so emitting it from each end would double
		// every relationship and invent an inverse the vocabulary does not have.
		for _, link := range story.StoryLinks {
			if link.SubjectID != story.ID {
				continue
			}
			if !stories[link.ObjectID] {
				return VendorResult{}, fmt.Errorf("Shortcut story %s links to story %s, which is not in this export", id, shortcutStoryPrefix+shortcutID(link.ObjectID))
			}
			verb := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(link.Verb), " ", "-"))
			if verb == "" {
				return VendorResult{}, fmt.Errorf("Shortcut story %s has a link to story %s with no verb", id, shortcutStoryPrefix+shortcutID(link.ObjectID))
			}
			task.Relationships = append(task.Relationships, Relationship{Type: verb, Target: shortcutStoryPrefix + shortcutID(link.ObjectID)})
		}
		for _, comment := range story.Comments {
			// A deleted comment keeps its row and loses its text. Importing it
			// would create an empty note attributed to a person who did not
			// write one.
			if comment.Deleted || strings.TrimSpace(comment.Text) == "" {
				continue
			}
			author := ""
			if id := strings.TrimSpace(comment.AuthorID); id != "" {
				label, known := members[id]
				if !known {
					return VendorResult{}, fmt.Errorf("Shortcut comment %d names author %s, who is not a member in this export", comment.ID, id)
				}
				author = label
			}
			task.Comments = append(task.Comments, Comment{
				OriginalID: shortcutCommentPrefix + shortcutID(comment.ID), Body: comment.Text,
				Author: author, CreatedAt: shortcutTime(comment.CreatedAt),
			})
		}
		// Uploaded files and external links are both attachment URLs and both
		// go through the signed conversation-origin allowlist. Nothing is
		// fetched and nothing unlisted enters task data.
		for _, file := range story.Files {
			applyAttachment(&task, id, vendorAttachment{URL: file.URL, Title: file.Name, Filename: file.Name}, mapping.AttachmentOrigins, &result.Attachments)
		}
		for _, link := range story.ExternalLinks {
			applyAttachment(&task, id, vendorAttachment{URL: link}, mapping.AttachmentOrigins, &result.Attachments)
		}
		result.Document.Tasks = append(result.Document.Tasks, task)
	}

	for source, target := range priorities {
		result.PriorityMapping = append(result.PriorityMapping, PriorityApplied{Source: source, Target: target})
	}
	sort.Slice(result.PriorityMapping, func(i, j int) bool { return result.PriorityMapping[i].Source < result.PriorityMapping[j].Source })
	result.Document = normalize(result.Document)
	sortAttachmentDecisions(result.Attachments)
	return result, nil
}

// shortcutPriority reads the workspace's own Priority custom field.
//
// Shortcut has no native priority column; a workspace records one as a custom
// field, and a story's entry names only a field_id and a value. Resolving the
// field through the catalog is what turns that into a name the mapping config
// can target. A workspace with no such field simply has no priorities, which
// mappedPriority reads as the default rather than as an error.
func shortcutPriority(story shortcutStory, priorityFields map[string]bool) string {
	for _, field := range story.CustomFields {
		if priorityFields[strings.TrimSpace(field.FieldID)] {
			if value := strings.TrimSpace(field.Value); value != "" {
				return value
			}
		}
	}
	return ""
}

func shortcutID(id int64) string { return strconv.FormatInt(id, 10) }

// shortcutName keeps a catalog entry nameable. Validate requires a name on
// every project and cycle, and an unnamed one should be reported as the entity
// it is rather than refused with a message that names no row.
func shortcutName(name, kind string, id int64) string {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return trimmed
	}
	return fmt.Sprintf("shortcut %s %d", kind, id)
}

// shortcutTime accepts Shortcut's two instants. Iteration boundaries are plain
// calendar dates (2026-01-05) while everything else is RFC3339; the date-only
// case is resolved here rather than in the shared helper so no other vendor's
// parsing changes.
func shortcutTime(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return normalizeVendorTime(v)
}
