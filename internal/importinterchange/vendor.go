package importinterchange

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// VendorResult is a vendor export translated completely into the canonical
// interchange boundary. Attachment decisions accompany the document because
// refused URLs must be visible in dry-run output but must never enter signed
// task data.
type VendorResult struct {
	Document        Document
	Attachments     []AttachmentDecision
	PriorityMapping []PriorityApplied
}

type vendorAttachment struct {
	URL      string `json:"url"`
	Title    string `json:"title,omitempty"`
	Filename string `json:"filename,omitempty"`
}
type vendorComment struct {
	ID             string `json:"id"`
	Body           string `json:"body"`
	Author         any    `json:"author,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	CreatedAtCamel string `json:"createdAt,omitempty"`
}

// DecodeLinearJSON accepts the file-oriented JSON export shape: issues are
// mapped by human team-prefixed identifier (never the internal UUID), parent
// identifiers are retained, and project/cycle catalogs are copied as data.
// Comments become notes later in BindPlan; author/time are assertions carried
// in the note payload, never signer identity or event time.
func DecodeLinearJSON(r io.Reader, source string, mapping Mapping) (VendorResult, error) {
	var export struct {
		Issues []struct {
			ID          string             `json:"id"`
			Identifier  string             `json:"identifier"`
			Title       string             `json:"title"`
			Description string             `json:"description"`
			State       any                `json:"state"`
			Priority    any                `json:"priority"`
			Estimate    *int64             `json:"estimate"`
			Labels      []string           `json:"labels"`
			Assignee    any                `json:"assignee"`
			Parent      any                `json:"parent"`
			Project     any                `json:"project"`
			Cycle       any                `json:"cycle"`
			Relations   []Relationship     `json:"relations"`
			Links       []Link             `json:"links"`
			Comments    []vendorComment    `json:"comments"`
			Attachments []vendorAttachment `json:"attachments"`
			CreatedAt   string             `json:"createdAt"`
			UpdatedAt   string             `json:"updatedAt"`
		} `json:"issues"`
		Projects []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"projects"`
		Cycles []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			StartsAt string `json:"startsAt"`
			EndsAt   string `json:"endsAt"`
		} `json:"cycles"`
		Users []struct {
			ID    string `json:"id"`
			Email string `json:"email"`
			Name  string `json:"name"`
		} `json:"users"`
	}
	dec := json.NewDecoder(r)
	if err := dec.Decode(&export); err != nil {
		return VendorResult{}, fmt.Errorf("decode Linear JSON export: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return VendorResult{}, fmt.Errorf("decode Linear JSON export: trailing JSON")
	}
	doc := Document{Schema: Schema, Source: LinearSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}
	for _, p := range export.Projects {
		doc.Projects = append(doc.Projects, Project{OriginalID: linearRef(p.ID), Name: strings.TrimSpace(p.Name), Description: p.Description})
	}
	for _, c := range export.Cycles {
		doc.Cycles = append(doc.Cycles, Cycle{OriginalID: linearRef(c.ID), Name: strings.TrimSpace(c.Name), StartsAt: normalizeVendorTime(c.StartsAt), EndsAt: normalizeVendorTime(c.EndsAt)})
	}
	for _, u := range export.Users {
		key := linearRef(u.ID)
		label := strings.TrimSpace(u.Email)
		if label == "" {
			label = strings.TrimSpace(u.Name)
		}
		if key != "" {
			if _, ok := doc.Principals[key]; !ok {
				doc.Principals[key] = Principal{Placeholder: "linear-user:" + label}
			}
		}
	}
	result := VendorResult{Document: doc, Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}
	prioritySeen := map[string]int32{}
	for _, issue := range export.Issues {
		id := strings.TrimSpace(issue.Identifier)
		if id == "" {
			id = linearRef(issue.ID)
		}
		state := vendorName(issue.State)
		priority, applied, err := mappedPriority(issue.Priority, mapping)
		if err != nil {
			return VendorResult{}, fmt.Errorf("Linear issue %s: %w", id, err)
		}
		if applied.Source != "" {
			prioritySeen[applied.Source] = applied.Target
		}
		t := Task{OriginalID: id, Title: strings.TrimSpace(issue.Title), Description: issue.Description, State: state, Priority: priority, Estimate: issue.Estimate, Labels: cleanVendorStrings(issue.Labels), Assignee: linearRefAny(issue.Assignee), Parent: linearRefAny(issue.Parent), Project: linearRefAny(issue.Project), Cycle: linearRefAny(issue.Cycle), Relationships: issue.Relations, Links: issue.Links, CreatedAt: normalizeVendorTime(issue.CreatedAt), UpdatedAt: normalizeVendorTime(issue.UpdatedAt)}
		for i, c := range issue.Comments {
			cid := strings.TrimSpace(c.ID)
			if cid == "" {
				cid = vendorCommentID("linear", id, i, c.Body)
			}
			t.Comments = append(t.Comments, Comment{OriginalID: cid, Body: c.Body, Author: vendorName(c.Author), CreatedAt: normalizeVendorTime(firstVendor(c.CreatedAt, c.CreatedAtCamel))})
		}
		for _, a := range issue.Attachments {
			applyAttachment(&t, id, a, mapping.AttachmentOrigins, &result.Attachments)
		}
		result.Document.Tasks = append(result.Document.Tasks, t)
	}
	for source, target := range prioritySeen {
		result.PriorityMapping = append(result.PriorityMapping, PriorityApplied{Source: source, Target: target})
	}
	sort.Slice(result.PriorityMapping, func(i, j int) bool { return result.PriorityMapping[i].Source < result.PriorityMapping[j].Source })
	result.Document = normalize(result.Document)
	sortAttachmentDecisions(result.Attachments)
	return result, nil
}

// DecodeLinearCSV maps Linear's issue CSV export using its stable human header
// names. Quoted and multiline fields use encoding/csv. Comments, when present,
// are a JSON array in the Comments cell; attachment URLs are semicolon-separated
// and are screened through the same signed-origin allowlist discipline.
func DecodeLinearCSV(r io.Reader, source string, mapping Mapping) (VendorResult, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return VendorResult{}, fmt.Errorf("read Linear CSV header: %w", err)
	}
	positions, err := vendorHeaders(header)
	if err != nil {
		return VendorResult{}, err
	}
	require := func(names ...string) (int, error) {
		for _, n := range names {
			if p, ok := positions[strings.ToLower(n)]; ok {
				return p, nil
			}
		}
		return 0, fmt.Errorf("Linear CSV requires column %s", strings.Join(names, " or "))
	}
	idPos, err := require("identifier", "id")
	if err != nil {
		return VendorResult{}, err
	}
	titlePos, err := require("title")
	if err != nil {
		return VendorResult{}, err
	}
	statePos, err := require("status", "state")
	if err != nil {
		return VendorResult{}, err
	}
	result := VendorResult{Document: Document{Schema: Schema, Source: LinearSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}, Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}
	projects, cycles, priorities := map[string]bool{}, map[string]bool{}, map[string]int32{}
	cell := func(row []string, names ...string) string {
		for _, n := range names {
			if p, ok := positions[strings.ToLower(n)]; ok && p < len(row) {
				return strings.TrimSpace(row[p])
			}
		}
		return ""
	}
	for line := 2; ; line++ {
		row, e := cr.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return VendorResult{}, fmt.Errorf("read Linear CSV record %d: %w", line, e)
		}
		if len(row) != len(header) {
			return VendorResult{}, fmt.Errorf("Linear CSV record %d has %d columns; want %d", line, len(row), len(header))
		}
		id, title, state := strings.TrimSpace(row[idPos]), strings.TrimSpace(row[titlePos]), strings.TrimSpace(row[statePos])
		rawPriority := cell(row, "priority")
		priority, applied, e := mappedPriority(rawPriority, mapping)
		if e != nil {
			return VendorResult{}, fmt.Errorf("Linear issue %s: %w", id, e)
		}
		if applied.Source != "" {
			priorities[applied.Source] = applied.Target
		}
		t := Task{OriginalID: id, Title: title, Description: cell(row, "description"), State: state, Priority: priority, Labels: splitVendorList(cell(row, "labels")), Assignee: cell(row, "assignee id", "assignee"), Parent: cell(row, "parent issue", "parent"), Project: cell(row, "project"), Cycle: cell(row, "cycle"), CreatedAt: normalizeVendorTime(cell(row, "created at", "createdat")), UpdatedAt: normalizeVendorTime(cell(row, "updated at", "updatedat"))}
		if estimate := cell(row, "estimate"); estimate != "" {
			n, x := strconv.ParseInt(estimate, 10, 64)
			if x != nil {
				return VendorResult{}, fmt.Errorf("Linear issue %s: invalid estimate %q", id, estimate)
			}
			t.Estimate = &n
		}
		if raw := cell(row, "comments"); raw != "" {
			var cs []vendorComment
			if e := json.Unmarshal([]byte(raw), &cs); e != nil {
				return VendorResult{}, fmt.Errorf("Linear issue %s comments: %w", id, e)
			}
			for i, c := range cs {
				cid := c.ID
				if cid == "" {
					cid = vendorCommentID("linear", id, i, c.Body)
				}
				t.Comments = append(t.Comments, Comment{OriginalID: cid, Body: c.Body, Author: vendorName(c.Author), CreatedAt: normalizeVendorTime(firstVendor(c.CreatedAt, c.CreatedAtCamel))})
			}
		}
		for _, raw := range splitVendorList(cell(row, "attachments")) {
			applyAttachment(&t, id, vendorAttachment{URL: raw}, mapping.AttachmentOrigins, &result.Attachments)
		}
		if t.Project != "" && !projects[t.Project] {
			projects[t.Project] = true
			result.Document.Projects = append(result.Document.Projects, Project{OriginalID: t.Project, Name: t.Project})
		}
		if t.Cycle != "" && !cycles[t.Cycle] {
			cycles[t.Cycle] = true
			result.Document.Cycles = append(result.Document.Cycles, Cycle{OriginalID: t.Cycle, Name: t.Cycle})
		}
		if t.Assignee != "" {
			if _, ok := result.Document.Principals[t.Assignee]; !ok {
				result.Document.Principals[t.Assignee] = Principal{Placeholder: "linear-user:" + t.Assignee}
			}
		}
		result.Document.Tasks = append(result.Document.Tasks, t)
	}
	for source, target := range priorities {
		result.PriorityMapping = append(result.PriorityMapping, PriorityApplied{Source: source, Target: target})
	}
	sort.Slice(result.PriorityMapping, func(i, j int) bool { return result.PriorityMapping[i].Source < result.PriorityMapping[j].Source })
	result.Document = normalize(result.Document)
	sortAttachmentDecisions(result.Attachments)
	return result, nil
}

// DecodeJiraJSON accepts Jira's file JSON/search export shape. Subtask parents
// stay task parents; Epic issues become project catalog entries and an issue's
// epic key becomes its project reference; sprint objects become cycle catalog
// entries. Jira XML is intentionally not accepted: its backup dialects vary by
// deployment and plugin, while JSON exposes the typed fields without an XML
// entity/expansion attack surface.
func DecodeJiraJSON(r io.Reader, source string, mapping Mapping) (VendorResult, error) {
	var export struct {
		Issues []struct {
			Key    string `json:"key"`
			Fields struct {
				Summary     string `json:"summary"`
				Description any    `json:"description"`
				Status      struct {
					Name string `json:"name"`
				} `json:"status"`
				Priority struct {
					Name string `json:"name"`
				} `json:"priority"`
				Labels    []string `json:"labels"`
				IssueType struct {
					Name    string `json:"name"`
					Subtask bool   `json:"subtask"`
				} `json:"issuetype"`
				Parent struct {
					Key string `json:"key"`
				} `json:"parent"`
				Project struct {
					Key  string `json:"key"`
					Name string `json:"name"`
				} `json:"project"`
				Epic              any    `json:"epic"`
				Sprint            any    `json:"sprint"`
				StoryPoints       *int64 `json:"story_points"`
				CustomEpic        any    `json:"customfield_10014"`
				CustomSprint      any    `json:"customfield_10020"`
				CustomStoryPoints *int64 `json:"customfield_10016"`
				Assignee          struct {
					AccountID   string `json:"accountId"`
					DisplayName string `json:"displayName"`
				} `json:"assignee"`
				Created string `json:"created"`
				Updated string `json:"updated"`
				Links   []struct {
					Type struct {
						Name    string `json:"name"`
						Inward  string `json:"inward"`
						Outward string `json:"outward"`
					} `json:"type"`
					InwardIssue struct {
						Key string `json:"key"`
					} `json:"inwardIssue"`
					OutwardIssue struct {
						Key string `json:"key"`
					} `json:"outwardIssue"`
				} `json:"issuelinks"`
				Comment struct {
					Comments []struct {
						ID     string `json:"id"`
						Body   any    `json:"body"`
						Author struct {
							AccountID   string `json:"accountId"`
							DisplayName string `json:"displayName"`
						} `json:"author"`
						Created string `json:"created"`
					} `json:"comments"`
				} `json:"comment"`
				Attachment []struct {
					ID       string `json:"id"`
					Filename string `json:"filename"`
					Content  string `json:"content"`
				} `json:"attachment"`
			} `json:"fields"`
		} `json:"issues"`
	}
	dec := json.NewDecoder(r)
	if err := dec.Decode(&export); err != nil {
		return VendorResult{}, fmt.Errorf("decode Jira JSON export: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return VendorResult{}, fmt.Errorf("decode Jira JSON export: trailing JSON")
	}
	result := VendorResult{Document: Document{Schema: Schema, Source: JiraSource, Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: clonePrincipals(mapping.Principals)}, Attachments: []AttachmentDecision{}, PriorityMapping: []PriorityApplied{}}
	projects, cycles, priorities := map[string]bool{}, map[string]bool{}, map[string]int32{}
	for _, issue := range export.Issues {
		f := issue.Fields
		priority, applied, err := mappedPriority(f.Priority.Name, mapping)
		if err != nil {
			return VendorResult{}, fmt.Errorf("Jira issue %s: %w", issue.Key, err)
		}
		if applied.Source != "" {
			priorities[applied.Source] = applied.Target
		}
		parent := f.Parent.Key
		project := ""
		epicValue := f.Epic
		if jiraRef(epicValue) == "" {
			epicValue = f.CustomEpic
		}
		if epic := jiraRef(epicValue); epic != "" {
			project = "jira-epic:" + epic
		}
		if strings.EqualFold(f.IssueType.Name, "Epic") {
			project = "jira-epic:" + issue.Key
			if !projects[project] {
				projects[project] = true
				result.Document.Projects = append(result.Document.Projects, Project{OriginalID: project, Name: f.Summary, Description: vendorText(f.Description)})
			}
		}
		if project == "" && f.Project.Key != "" {
			project = "jira-project:" + f.Project.Key
			if !projects[project] {
				projects[project] = true
				result.Document.Projects = append(result.Document.Projects, Project{OriginalID: project, Name: firstVendor(f.Project.Name, f.Project.Key)})
			}
		}
		sprintValue := f.Sprint
		if id, _ := jiraSprint(sprintValue); id == "" {
			sprintValue = f.CustomSprint
		}
		cycle, cycleName := jiraSprint(sprintValue)
		if cycle != "" {
			cycle = "jira-sprint:" + cycle
		}
		if cycle != "" && !cycles[cycle] {
			cycles[cycle] = true
			result.Document.Cycles = append(result.Document.Cycles, Cycle{OriginalID: cycle, Name: firstVendor(cycleName, cycle)})
		}
		assignee := f.Assignee.AccountID
		if assignee != "" {
			if _, ok := result.Document.Principals[assignee]; !ok {
				result.Document.Principals[assignee] = Principal{Placeholder: "jira-user:" + firstVendor(f.Assignee.DisplayName, assignee)}
			}
		}
		t := Task{OriginalID: issue.Key, Title: f.Summary, Description: vendorText(f.Description), State: f.Status.Name, Priority: priority, Estimate: firstInt64(f.StoryPoints, f.CustomStoryPoints), Labels: cleanVendorStrings(f.Labels), Assignee: assignee, Parent: parent, Project: project, Cycle: cycle, CreatedAt: normalizeVendorTime(f.Created), UpdatedAt: normalizeVendorTime(f.Updated)}
		for _, link := range f.Links {
			target, typ := link.OutwardIssue.Key, link.Type.Outward
			if target == "" {
				target, typ = link.InwardIssue.Key, link.Type.Inward
			}
			if target != "" {
				if typ == "" {
					typ = link.Type.Name
				}
				t.Relationships = append(t.Relationships, Relationship{Type: strings.ToLower(strings.ReplaceAll(strings.TrimSpace(typ), " ", "-")), Target: target})
			}
		}
		for i, c := range f.Comment.Comments {
			cid := c.ID
			if cid == "" {
				cid = vendorCommentID("jira", issue.Key, i, vendorText(c.Body))
			}
			t.Comments = append(t.Comments, Comment{OriginalID: "jira-comment-" + cid, Body: vendorText(c.Body), Author: firstVendor(c.Author.DisplayName, c.Author.AccountID), CreatedAt: normalizeVendorTime(c.Created)})
		}
		for _, a := range f.Attachment {
			applyAttachment(&t, issue.Key, vendorAttachment{URL: a.Content, Title: a.Filename, Filename: a.Filename}, mapping.AttachmentOrigins, &result.Attachments)
		}
		result.Document.Tasks = append(result.Document.Tasks, t)
	}
	for source, target := range priorities {
		result.PriorityMapping = append(result.PriorityMapping, PriorityApplied{Source: source, Target: target})
	}
	sort.Slice(result.PriorityMapping, func(i, j int) bool { return result.PriorityMapping[i].Source < result.PriorityMapping[j].Source })
	result.Document = normalize(result.Document)
	sortAttachmentDecisions(result.Attachments)
	return result, nil
}

func mappedPriority(value any, m Mapping) (int32, PriorityApplied, error) {
	name := vendorName(value)
	if name == "" {
		return 0, PriorityApplied{}, nil
	}
	if n, e := strconv.ParseInt(strings.TrimPrefix(strings.ToUpper(name), "P"), 10, 32); e == nil && n >= 0 && n <= 4 {
		return int32(n), PriorityApplied{}, nil
	}
	target, ok := m.Priorities[name]
	if !ok {
		return 0, PriorityApplied{}, fmt.Errorf("unmapped priorities: %s", name)
	}
	if target < 0 || target > 4 {
		return 0, PriorityApplied{}, fmt.Errorf("priority mapping %q must target 0 through 4", name)
	}
	return target, PriorityApplied{Source: name, Target: target}, nil
}
func vendorName(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case map[string]any:
		for _, k := range []string{"name", "label", "title", "id"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
func linearRef(v string) string { return strings.TrimSpace(v) }
func linearRefAny(v any) string {
	if object, ok := v.(map[string]any); ok {
		if identifier, ok := object["identifier"].(string); ok && strings.TrimSpace(identifier) != "" {
			return strings.TrimSpace(identifier)
		}
	}
	return jiraRef(v)
}
func clonePrincipals(input map[string]Principal) map[string]Principal {
	out := map[string]Principal{}
	for key, principal := range input {
		out[key] = principal
	}
	return out
}
func firstInt64(values ...*int64) *int64 {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}
func vendorText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var parts []string
	var walk func(any)
	walk = func(value any) {
		switch x := value.(type) {
		case map[string]any:
			if s, ok := x["text"].(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
			if content, ok := x["content"].([]any); ok {
				for _, child := range content {
					walk(child)
				}
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(v)
	if len(parts) != 0 {
		return strings.Join(parts, "\n")
	}
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}
func normalizeVendorTime(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05 -0700"} {
		if t, e := time.Parse(layout, v); e == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return v
}
func cleanVendorStrings(v []string) []string {
	out := make([]string, 0, len(v))
	for _, s := range v {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
func splitVendorList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ";") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
func vendorHeaders(header []string) (map[string]int, error) {
	out := map[string]int{}
	for i, h := range header {
		h = strings.TrimSpace(h)
		if h == "" {
			return nil, fmt.Errorf("vendor CSV column %d is empty", i+1)
		}
		key := strings.ToLower(h)
		if prior, ok := out[key]; ok {
			return nil, fmt.Errorf("vendor CSV column %q is duplicated at columns %d and %d", h, prior+1, i+1)
		}
		out[key] = i
	}
	return out, nil
}
func vendorCommentID(vendor, task string, index int, body string) string {
	return fmt.Sprintf("%s-comment-%s-%d", vendor, task, index+1)
}
func firstVendor(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(fallback)
}
func jiraRef(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		for _, k := range []string{"key", "id", "name"} {
			if s, ok := x[k].(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
func jiraSprint(v any) (string, string) {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x), strings.TrimSpace(x)
	case map[string]any:
		return jiraRef(x), vendorName(x)
	case []any:
		if len(x) > 0 {
			return jiraSprint(x[0])
		}
	}
	return "", ""
}
func applyAttachment(task *Task, taskID string, a vendorAttachment, origins []string, decisions *[]AttachmentDecision) {
	raw := strings.TrimSpace(a.URL)
	decision := AttachmentDecision{TaskOriginalID: taskID, URL: raw, Disposition: "omitted"}
	normalized, err := protocol.NormalizeConversationURL(raw)
	if err != nil {
		decision.Reason = "invalid_url"
		*decisions = append(*decisions, decision)
		return
	}
	decision.URL = normalized
	allowedOrigins := append([]string(nil), origins...)
	sort.Strings(allowedOrigins)
	if !protocol.ConversationOriginAllowed(protocol.ConversationOriginsV1{Origins: allowedOrigins}, normalized) {
		decision.Reason = "origin_not_allowlisted"
		*decisions = append(*decisions, decision)
		return
	}
	decision.Disposition = "referenced"
	title := firstVendor(a.Title, a.Filename)
	task.Links = append(task.Links, Link{Title: title, URL: normalized})
	*decisions = append(*decisions, decision)
}
func sortAttachmentDecisions(v []AttachmentDecision) {
	sort.Slice(v, func(i, j int) bool {
		if v[i].TaskOriginalID != v[j].TaskOriginalID {
			return v[i].TaskOriginalID < v[j].TaskOriginalID
		}
		return v[i].URL < v[j].URL
	})
}

// AttachVendorPlan augments item 2's exact dry-run plan only. It never changes
// the canonical document or any executable batch operation.
func AttachVendorPlan(prepared *Prepared, result VendorResult) {
	if prepared == nil {
		return
	}
	prepared.Exact.Attachments = append([]AttachmentDecision(nil), result.Attachments...)
	prepared.Exact.PriorityMapping = append([]PriorityApplied(nil), result.PriorityMapping...)
}

// DecodeVendor dispatches only file formats. There is deliberately no API
// client or credential surface here.
func DecodeVendor(format string, r io.Reader, source string, mapping Mapping) (VendorResult, error) {
	switch format {
	case "linear-json":
		return DecodeLinearJSON(r, source, mapping)
	case "linear-csv":
		return DecodeLinearCSV(r, source, mapping)
	case "jira-json":
		return DecodeJiraJSON(r, source, mapping)
	case "asana-json":
		return DecodeAsanaJSON(r, source, mapping)
	case "shortcut-json":
		return DecodeShortcutJSON(r, source, mapping)
	default:
		return VendorResult{}, fmt.Errorf("unsupported vendor import format %q", format)
	}
}
