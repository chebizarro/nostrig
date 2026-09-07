// Package importinterchange implements the canonical Phase 3 import file.
// It translates validated documents to the item-1 signed batch core; it never
// writes a projection or manufactures a Nostr event timestamp.
package importinterchange

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const (
	Schema        = "manifest.import-interchange.v1"
	MappingSchema = "manifest.import-mapping.v1"
	Source        = "manifest.import-interchange.v1"
	LinearSource  = "linear.export-file.v1"
	JiraSource    = "jira.json-export.v1"
	GitHubSource  = "github.issue-snapshot.v1"
	GitLabSource  = "gitlab.issue-snapshot.v1"
	AsanaSource   = "asana.json-export.v1"
	// ShortcutSource names the workspace export rather than a data export:
	// Shortcut's first-party admin export is CSV, so the JSON document this
	// reads is the REST v3 resource collections gathered into one file.
	ShortcutSource          = "shortcut.workspace-export.v1"
	metadataContext         = "manifest.import_interchange_context"
	metadataOriginalCreated = "manifest.import_original_created_at"
	metadataOriginalUpdated = "manifest.import_original_updated_at"
	metadataOriginalState   = "manifest.import_original_state"
	metadataPlaceholder     = "manifest.import_assignee_placeholder"
	metadataEstimate        = "manifest.import_estimate"
	metadataLinks           = "manifest.import_links"
	metadataCycle           = "manifest.import_cycle"
)

type Document struct {
	Schema            string                       `json:"schema"`
	Source            string                       `json:"source"`
	Tasks             []Task                       `json:"tasks"`
	Projects          []Project                    `json:"projects"`
	Cycles            []Cycle                      `json:"cycles"`
	Principals        map[string]Principal         `json:"principals"`
	ExportManifest    *ExportManifest              `json:"export_manifest,omitempty"`
	ProjectedEntities map[string][]json.RawMessage `json:"projected_entities,omitempty"`
}

type Task struct {
	OriginalID    string         `json:"original_id"`
	Title         string         `json:"title"`
	Description   string         `json:"description,omitempty"`
	State         string         `json:"state"`
	Priority      int32          `json:"priority"`
	Estimate      *int64         `json:"estimate,omitempty"`
	Labels        []string       `json:"labels,omitempty"`
	Assignee      string         `json:"assignee,omitempty"`
	Parent        string         `json:"parent,omitempty"`
	Project       string         `json:"project,omitempty"`
	Cycle         string         `json:"cycle,omitempty"`
	Relationships []Relationship `json:"relationships,omitempty"`
	Links         []Link         `json:"links,omitempty"`
	Comments      []Comment      `json:"comments,omitempty"`
	CreatedAt     string         `json:"created_at,omitempty"`
	UpdatedAt     string         `json:"updated_at,omitempty"`
}

type Relationship struct {
	Type   string `json:"type"`
	Target string `json:"target"`
}
type Link struct {
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}
type Comment struct {
	OriginalID string `json:"original_id"`
	Body       string `json:"body"`
	Author     string `json:"author,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
}
type Project struct {
	OriginalID  string `json:"original_id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}
type Cycle struct {
	OriginalID string `json:"original_id"`
	Name       string `json:"name"`
	StartsAt   string `json:"starts_at,omitempty"`
	EndsAt     string `json:"ends_at,omitempty"`
}
type Principal struct {
	PubKey      string `json:"pubkey,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

type Mapping struct {
	Schema            string               `json:"schema"`
	States            map[string]string    `json:"states"`
	Priorities        map[string]int32     `json:"priorities,omitempty"`
	Columns           map[string]string    `json:"columns,omitempty"`
	Principals        map[string]Principal `json:"principals,omitempty"`
	AttachmentOrigins []string             `json:"attachment_origins,omitempty"`
}

type Context struct {
	Source     string               `json:"source"`
	Projects   []Project            `json:"projects"`
	Cycles     []Cycle              `json:"cycles"`
	Principals map[string]Principal `json:"principals"`
}

type Alias struct {
	OriginalID string `json:"original_id"`
	TaskID     string `json:"task_id"`
}
type StateApplied struct {
	Source string `json:"source"`
	Target string `json:"target"`
}
type PriorityApplied struct {
	Source string `json:"source"`
	Target int32  `json:"target"`
}
type CommentPlan struct {
	TaskOriginalID string `json:"task_original_id"`
	OriginalID     string `json:"original_id"`
	Author         string `json:"author,omitempty"`
}
type AttachmentDecision struct {
	TaskOriginalID string `json:"task_original_id"`
	URL            string `json:"url"`
	Disposition    string `json:"disposition"`
	Reason         string `json:"reason,omitempty"`
}
type TaskPlan struct {
	OriginalID string `json:"original_id"`
	TaskID     string `json:"task_id"`
	Title      string `json:"title"`
	State      string `json:"state"`
	Project    string `json:"project,omitempty"`
	Cycle      string `json:"cycle,omitempty"`
}
type ExactPlan struct {
	Schema          string               `json:"schema"`
	BatchID         string               `json:"batch_id"`
	Creations       []string             `json:"creations"`
	Tasks           []TaskPlan           `json:"tasks"`
	Aliases         []Alias              `json:"aliases"`
	StateMapping    []StateApplied       `json:"state_mapping"`
	PriorityMapping []PriorityApplied    `json:"priority_mapping"`
	Comments        []CommentPlan        `json:"comments"`
	Attachments     []AttachmentDecision `json:"attachments"`
	Projects        []string             `json:"projects"`
	Cycles          []string             `json:"cycles"`
	Placeholders    []string             `json:"placeholders"`
}

type Prepared struct {
	Document Document
	Scanned  beads.ScannedImport
	Exact    ExactPlan
}

func Decode(r io.Reader) (Document, error) {
	if r == nil {
		return Document{}, fmt.Errorf("interchange reader is required")
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var doc Document
	if err := dec.Decode(&doc); err != nil {
		return Document{}, fmt.Errorf("decode %s: %w", Schema, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Document{}, fmt.Errorf("decode %s: trailing JSON", Schema)
	}
	return normalize(doc), nil
}

func DecodeMapping(r io.Reader) (Mapping, error) {
	if r == nil {
		return Mapping{}, fmt.Errorf("mapping reader is required")
	}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var m Mapping
	if err := dec.Decode(&m); err != nil {
		return Mapping{}, fmt.Errorf("decode %s: %w", MappingSchema, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Mapping{}, fmt.Errorf("decode %s: trailing JSON", MappingSchema)
	}
	if m.Schema != MappingSchema {
		return Mapping{}, fmt.Errorf("mapping schema must be %q", MappingSchema)
	}
	if m.States == nil {
		m.States = map[string]string{}
	}
	if m.Priorities == nil {
		m.Priorities = map[string]int32{}
	}
	if m.AttachmentOrigins == nil {
		m.AttachmentOrigins = []string{}
	}
	if m.Columns == nil {
		m.Columns = map[string]string{}
	}
	if m.Principals == nil {
		m.Principals = map[string]Principal{}
	}
	return m, nil
}

func Prepare(ctx context.Context, doc Document, mapping Mapping, sourceName string, limits beads.InterchangeLimits) (Prepared, error) {
	doc = normalize(doc)
	if err := Validate(doc, mapping); err != nil {
		return Prepared{}, err
	}
	stream, exact, err := toBeads(doc, mapping)
	if err != nil {
		return Prepared{}, err
	}
	scanned, err := beads.ScanImport(ctx, bytes.NewReader(stream), sourceName, limits)
	if err != nil {
		return Prepared{}, err
	}
	exact.BatchID = scanned.BatchID
	return Prepared{Document: doc, Scanned: scanned, Exact: exact}, nil
}

func Validate(doc Document, mapping Mapping) error {
	if doc.Schema != Schema {
		return fmt.Errorf("interchange schema must be %q", Schema)
	}
	if strings.TrimSpace(doc.Source) == "" {
		return fmt.Errorf("interchange source is required")
	}
	if mapping.Schema != MappingSchema {
		return fmt.Errorf("mapping schema must be %q", MappingSchema)
	}
	ids := map[string]string{}
	duplicates := map[string]struct{}{}
	commentIDs := map[string]struct{}{}
	addID := func(kind, id string) {
		if prior, ok := ids[id]; ok {
			duplicates[id] = struct{}{}
			_ = prior
		} else {
			ids[id] = kind
		}
	}
	for _, v := range doc.Tasks {
		if v.OriginalID != "" {
			addID("task", v.OriginalID)
		}
	}
	for _, v := range doc.Projects {
		if v.OriginalID != "" {
			addID("project", v.OriginalID)
		}
	}
	for _, v := range doc.Cycles {
		if v.OriginalID != "" {
			addID("cycle", v.OriginalID)
		}
	}
	if len(duplicates) != 0 {
		return fmt.Errorf("duplicate original IDs: %s", joinSet(duplicates))
	}
	unmapped := map[string]struct{}{}
	for _, task := range doc.Tasks {
		if target, ok := mapping.States[task.State]; !ok || strings.TrimSpace(target) == "" {
			unmapped[task.State] = struct{}{}
		}
	}
	if len(unmapped) != 0 {
		return fmt.Errorf("unmapped states: %s", joinSet(unmapped))
	}
	principalIDs := map[string]bool{}
	for key, value := range doc.Principals {
		principalIDs[key] = true
		pub, placeholder := strings.TrimSpace(value.PubKey), strings.TrimSpace(value.Placeholder)
		if (pub == "") == (placeholder == "") {
			return fmt.Errorf("principal %q must specify exactly one of pubkey or placeholder", key)
		}
		if pub != "" && !hex64(pub) {
			return fmt.Errorf("principal %q has invalid pubkey", key)
		}
	}
	dangling := map[string]struct{}{}
	projects, cycles := map[string]bool{}, map[string]bool{}
	for _, v := range doc.Projects {
		if v.OriginalID == "" || v.Name == "" {
			return fmt.Errorf("project original_id and name are required")
		}
		projects[v.OriginalID] = true
	}
	for _, v := range doc.Cycles {
		if v.OriginalID == "" || v.Name == "" {
			return fmt.Errorf("cycle original_id and name are required")
		}
		cycles[v.OriginalID] = true
	}
	tasks := map[string]bool{}
	for _, v := range doc.Tasks {
		tasks[v.OriginalID] = true
	}
	for _, task := range doc.Tasks {
		if task.OriginalID == "" || task.Title == "" {
			return fmt.Errorf("task original_id and title are required")
		}
		if task.Priority < 0 || task.Priority > 4 {
			return fmt.Errorf("task %q priority must be between 0 and 4", task.OriginalID)
		}
		if task.Estimate != nil && *task.Estimate < 0 {
			return fmt.Errorf("task %q estimate must be non-negative", task.OriginalID)
		}
		if task.Parent != "" && !tasks[task.Parent] {
			dangling[task.OriginalID+" parent "+task.Parent] = struct{}{}
		}
		if task.Project != "" && !projects[task.Project] {
			dangling[task.OriginalID+" project "+task.Project] = struct{}{}
		}
		if task.Cycle != "" && !cycles[task.Cycle] {
			dangling[task.OriginalID+" cycle "+task.Cycle] = struct{}{}
		}
		if task.Assignee != "" && !principalIDs[task.Assignee] {
			dangling[task.OriginalID+" principal "+task.Assignee] = struct{}{}
		}
		for _, rel := range task.Relationships {
			if rel.Type == "" || !tasks[rel.Target] {
				dangling[task.OriginalID+" relationship "+rel.Target] = struct{}{}
			}
		}
		for _, comment := range task.Comments {
			if comment.OriginalID == "" || strings.TrimSpace(comment.Body) == "" {
				return fmt.Errorf("task %q comment original_id and body are required", task.OriginalID)
			}
			if _, exists := commentIDs[comment.OriginalID]; exists {
				return fmt.Errorf("duplicate comment original IDs: %s", comment.OriginalID)
			}
			commentIDs[comment.OriginalID] = struct{}{}
			if comment.CreatedAt != "" {
				if _, err := time.Parse(time.RFC3339, comment.CreatedAt); err != nil {
					return fmt.Errorf("task %q comment %q created_at is invalid: %v", task.OriginalID, comment.OriginalID, err)
				}
			}
		}
		for _, link := range task.Links {
			u, err := url.ParseRequestURI(link.URL)
			if err != nil || u.Scheme == "" {
				return fmt.Errorf("task %q has invalid link %q", task.OriginalID, link.URL)
			}
		}
		for _, stamp := range []struct{ name, value string }{{"created_at", task.CreatedAt}, {"updated_at", task.UpdatedAt}} {
			if stamp.value != "" {
				if _, err := time.Parse(time.RFC3339, stamp.value); err != nil {
					return fmt.Errorf("task %q %s is invalid: %v", task.OriginalID, stamp.name, err)
				}
			}
		}
	}
	if len(dangling) != 0 {
		return fmt.Errorf("dangling references: %s", joinSet(dangling))
	}
	return nil
}

func toBeads(doc Document, mapping Mapping) ([]byte, ExactPlan, error) {
	contextJSON, _ := json.Marshal(Context{Source: doc.Source, Projects: doc.Projects, Cycles: doc.Cycles, Principals: doc.Principals})
	idMap := map[string]string{}
	for _, task := range doc.Tasks {
		idMap[task.OriginalID] = targetID(doc.Source, task.OriginalID)
	}
	exact := ExactPlan{Schema: "manifest.import-plan.v1", Creations: []string{}, Tasks: []TaskPlan{}, Aliases: []Alias{}, StateMapping: []StateApplied{}, PriorityMapping: []PriorityApplied{}, Comments: []CommentPlan{}, Attachments: []AttachmentDecision{}, Projects: []string{}, Cycles: []string{}, Placeholders: []string{}}
	for _, v := range doc.Projects {
		exact.Projects = append(exact.Projects, v.OriginalID)
	}
	for _, v := range doc.Cycles {
		exact.Cycles = append(exact.Cycles, v.OriginalID)
	}
	states := map[string]string{}
	placeholders := map[string]struct{}{}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	for _, task := range doc.Tasks {
		mappedState := strings.TrimSpace(mapping.States[task.State])
		states[task.State] = mappedState
		metadata := map[string]string{beads.AliasMetadataKey: mustJSON([]string{task.OriginalID}), metadataContext: string(contextJSON), metadataOriginalState: task.State}
		if task.CreatedAt != "" {
			metadata[metadataOriginalCreated] = task.CreatedAt
		}
		if task.UpdatedAt != "" {
			metadata[metadataOriginalUpdated] = task.UpdatedAt
		}
		if task.Estimate != nil {
			metadata[metadataEstimate] = fmt.Sprintf("%d", *task.Estimate)
		}
		if len(task.Links) != 0 {
			metadata[metadataLinks] = mustJSON(task.Links)
		}
		if task.Cycle != "" {
			metadata[metadataCycle] = task.Cycle
		}
		labels := append([]string(nil), task.Labels...)
		assignee := ""
		if task.Assignee != "" {
			p := doc.Principals[task.Assignee]
			if p.PubKey != "" {
				assignee = strings.ToLower(p.PubKey)
			} else {
				metadata[metadataPlaceholder] = p.Placeholder
				labels = append(labels, "import-assignee:"+p.Placeholder)
				placeholders[p.Placeholder] = struct{}{}
			}
		}
		deps := make([]taskmodel.DependencyDocument, 0, len(task.Relationships))
		for _, rel := range task.Relationships {
			deps = append(deps, taskmodel.DependencyDocument{IssueID: idMap[task.OriginalID], DependsOnID: idMap[rel.Target], Type: rel.Type})
		}
		comments := make([]taskmodel.CommentDocument, 0, len(task.Comments))
		for _, comment := range task.Comments {
			comments = append(comments, taskmodel.CommentDocument{ID: comment.OriginalID, IssueID: idMap[task.OriginalID], Author: comment.Author, Text: comment.Body, Created: comment.CreatedAt})
			exact.Comments = append(exact.Comments, CommentPlan{TaskOriginalID: task.OriginalID, OriginalID: comment.OriginalID, Author: comment.Author})
		}
		d := taskmodel.IssueDocument{RecordType: "issue", ID: idMap[task.OriginalID], Title: task.Title, Description: task.Description, Status: mappedState, Priority: fmt.Sprintf("P%d", task.Priority), Assignee: assignee, Labels: labels, Dependencies: deps, Comments: comments, Project: task.Project, Metadata: metadata}
		if task.Parent != "" {
			d.Epic = idMap[task.Parent]
		}
		if err := enc.Encode(d); err != nil {
			return nil, ExactPlan{}, err
		}
		exact.Creations = append(exact.Creations, d.ID)
		exact.Tasks = append(exact.Tasks, TaskPlan{OriginalID: task.OriginalID, TaskID: d.ID, Title: task.Title, State: mappedState, Project: task.Project, Cycle: task.Cycle})
		exact.Aliases = append(exact.Aliases, Alias{OriginalID: task.OriginalID, TaskID: d.ID})
	}
	for source, target := range states {
		exact.StateMapping = append(exact.StateMapping, StateApplied{Source: source, Target: target})
	}
	for p := range placeholders {
		exact.Placeholders = append(exact.Placeholders, p)
	}
	sort.Strings(exact.Creations)
	sort.Slice(exact.Tasks, func(i, j int) bool { return exact.Tasks[i].OriginalID < exact.Tasks[j].OriginalID })
	sort.Slice(exact.Aliases, func(i, j int) bool { return exact.Aliases[i].OriginalID < exact.Aliases[j].OriginalID })
	sort.Slice(exact.StateMapping, func(i, j int) bool { return exact.StateMapping[i].Source < exact.StateMapping[j].Source })
	sort.Slice(exact.Comments, func(i, j int) bool {
		if exact.Comments[i].TaskOriginalID != exact.Comments[j].TaskOriginalID {
			return exact.Comments[i].TaskOriginalID < exact.Comments[j].TaskOriginalID
		}
		return exact.Comments[i].OriginalID < exact.Comments[j].OriginalID
	})
	sort.Strings(exact.Projects)
	sort.Strings(exact.Cycles)
	sort.Strings(exact.Placeholders)
	return out.Bytes(), exact, nil
}

func normalize(doc Document) Document {
	doc.Schema = strings.TrimSpace(doc.Schema)
	doc.Source = strings.TrimSpace(doc.Source)
	if doc.Tasks == nil {
		doc.Tasks = []Task{}
	}
	if doc.Projects == nil {
		doc.Projects = []Project{}
	}
	if doc.Cycles == nil {
		doc.Cycles = []Cycle{}
	}
	if doc.Principals == nil {
		doc.Principals = map[string]Principal{}
	}
	for i := range doc.Tasks {
		t := &doc.Tasks[i]
		t.OriginalID = strings.TrimSpace(t.OriginalID)
		t.Title = strings.TrimSpace(t.Title)
		t.State = strings.TrimSpace(t.State)
		t.Assignee = strings.TrimSpace(t.Assignee)
		t.Parent = strings.TrimSpace(t.Parent)
		t.Project = strings.TrimSpace(t.Project)
		t.Cycle = strings.TrimSpace(t.Cycle)
		sort.Strings(t.Labels)
		sort.Slice(t.Relationships, func(i, j int) bool {
			if t.Relationships[i].Type != t.Relationships[j].Type {
				return t.Relationships[i].Type < t.Relationships[j].Type
			}
			return t.Relationships[i].Target < t.Relationships[j].Target
		})
		sort.Slice(t.Links, func(i, j int) bool { return t.Links[i].URL < t.Links[j].URL })
		sort.Slice(t.Comments, func(i, j int) bool { return t.Comments[i].OriginalID < t.Comments[j].OriginalID })
	}
	sort.Slice(doc.Tasks, func(i, j int) bool { return doc.Tasks[i].OriginalID < doc.Tasks[j].OriginalID })
	sort.Slice(doc.Projects, func(i, j int) bool { return doc.Projects[i].OriginalID < doc.Projects[j].OriginalID })
	sort.Slice(doc.Cycles, func(i, j int) bool { return doc.Cycles[i].OriginalID < doc.Cycles[j].OriginalID })
	return doc
}

// BindPlan restores interchange provenance after the shared Beads planner has
// compiled the canonical task documents. Beads necessarily sees the generated
// canonical task ID as its record key; the interchange source ID remains the
// external original ID carried by the signed operation.
func BindPlan(plan *beads.ImportPlan, prepared Prepared) {
	if plan == nil {
		return
	}
	originalByTarget := map[string]string{}
	for _, alias := range prepared.Exact.Aliases {
		originalByTarget[alias.TaskID] = alias.OriginalID
	}
	source := strings.TrimSpace(prepared.Document.Source)
	if source == "" {
		source = Source
	}
	plan.Source = source
	for i := range plan.Tasks {
		task := &plan.Tasks[i]
		original := originalByTarget[task.Desired.ID]
		if original == "" {
			continue
		}
		task.SourceID = original
		task.Import.Source = source
		task.Import.SourceID = "issue/" + original
		task.CommandID = stableCommand(plan.Repository, plan.BatchID, task.Import.SourceID, task.Desired.ID)
	}
	for i := range plan.Comments {
		plan.Comments[i].Import.Source = source
		plan.Comments[i].Payload.Mode = protocol.CommentModeNote
	}
	for i := range plan.Memories {
		plan.Memories[i].Import.Source = source
	}
}

func stableCommand(repository, batchID, sourceID, resource string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{repository, batchID, sourceID, resource}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func targetID(source, id string) string {
	sum := sha256.Sum256([]byte(source + "\x00task\x00" + id))
	return "import-" + hex.EncodeToString(sum[:8])
}
func joinSet(set map[string]struct{}) string {
	v := make([]string, 0, len(set))
	for s := range set {
		v = append(v, s)
	}
	sort.Strings(v)
	return strings.Join(v, ", ")
}
func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func hex64(v string) bool {
	if len(v) != 64 {
		return false
	}
	for _, r := range v {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}
func ValidUTF8(raw []byte) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("input is not valid UTF-8")
	}
	return nil
}

// Derive reconstructs the imported portion of an interchange document from
// authoritative materialized history. Original timestamps remain data in
// metadata; event created_at values are intentionally ignored.
func Derive(ctx context.Context, store indexstore.Store, repository, batchID string) (Document, error) {
	if store == nil {
		return Document{}, fmt.Errorf("import index store is unavailable")
	}
	snapshot, err := beads.IndexExportSource{Store: store}.Snapshot(ctx, repository, time.Now().UTC(), true)
	if err != nil {
		return Document{}, err
	}
	byID := map[string]taskmodel.IssueDocument{}
	for _, v := range snapshot.Issues {
		byID[v.ID] = v
	}
	originalByTask := map[string]string{}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		q := indexstore.ImportContributionQuery{BatchID: batchID, Limit: 1000}
		for {
			page, e := tx.ListImportContributions(ctx, repository, q)
			if e != nil {
				return e
			}
			for _, c := range page.Contributions {
				if c.Domain == protocol.DomainTask && strings.HasPrefix(c.SourceID, "issue/") {
					originalByTask[c.TaskID] = strings.TrimPrefix(c.SourceID, "issue/")
				}
			}
			if page.NextEventID == "" {
				return nil
			}
			q.AfterCreatedAt, q.AfterEventID = page.NextCreatedAt, page.NextEventID
		}
	})
	if err != nil {
		return Document{}, err
	}
	if len(originalByTask) == 0 {
		return Document{}, fmt.Errorf("import batch %s has no task contributions", batchID)
	}
	out := Document{Schema: Schema, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: map[string]Principal{}}
	var shared Context
	first := true
	for taskID, original := range originalByTask {
		issue, ok := byID[taskID]
		if !ok {
			return Document{}, fmt.Errorf("imported task %s is unavailable", taskID)
		}
		if first {
			if raw := issue.Metadata[metadataContext]; raw != "" {
				if err := json.Unmarshal([]byte(raw), &shared); err != nil {
					return Document{}, err
				}
			}
			first = false
		}
		t := Task{OriginalID: original, Title: issue.Title, Description: issue.Description, State: issue.Metadata[metadataOriginalState], Labels: append([]string(nil), issue.Labels...), Project: issue.Project, CreatedAt: issue.Metadata[metadataOriginalCreated], UpdatedAt: issue.Metadata[metadataOriginalUpdated], Cycle: issue.Metadata[metadataCycle]}
		for _, comment := range issue.Comments {
			t.Comments = append(t.Comments, Comment{OriginalID: comment.ID, Body: comment.Text, Author: comment.Author, CreatedAt: comment.Created})
		}
		if t.State == "" {
			t.State = issue.Status
		}
		if placeholder := issue.Metadata[metadataPlaceholder]; placeholder != "" {
			kept := t.Labels[:0]
			for _, label := range t.Labels {
				if label != "import-assignee:"+placeholder {
					kept = append(kept, label)
				}
			}
			t.Labels = kept
		}
		if issue.Priority != "" {
			_, _ = fmt.Sscanf(issue.Priority, "P%d", &t.Priority)
		}
		if raw := issue.Metadata[metadataEstimate]; raw != "" {
			var n int64
			if _, e := fmt.Sscan(raw, &n); e == nil {
				t.Estimate = &n
			}
		}
		if raw := issue.Metadata[metadataLinks]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &t.Links)
		}
		if p := issue.Metadata[metadataPlaceholder]; p != "" {
			for key, value := range shared.Principals {
				if value.Placeholder == p {
					t.Assignee = key
					break
				}
			}
		} else if issue.Assignee != "" {
			for key, value := range shared.Principals {
				if strings.EqualFold(value.PubKey, issue.Assignee) {
					t.Assignee = key
					break
				}
			}
		}
		if issue.Epic != "" {
			t.Parent = originalByTask[issue.Epic]
		}
		for _, d := range issue.Dependencies {
			if target := originalByTask[d.DependsOnID]; target != "" {
				t.Relationships = append(t.Relationships, Relationship{Type: d.Type, Target: target})
			}
		}
		out.Tasks = append(out.Tasks, t)
	}
	out.Projects, out.Cycles, out.Principals = shared.Projects, shared.Cycles, shared.Principals
	// Source is stored implicitly in deterministic target IDs only; imported
	// documents therefore use the batch identifier as their stable derived source.
	out.Source = shared.Source
	if out.Source == "" {
		out.Source = batchID
	}
	return normalize(out), nil
}
