package importinterchange

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const ExportManifestSchema = "manifest.projected-export-manifest.v1"

type ExportWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type FamilyCoverage struct {
	Family string `json:"family"`
	Status string `json:"status"`
	Count  int    `json:"count,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ExportManifest makes the evidence boundary and the intentionally omitted
// projection families machine-readable. A projected export never implies that
// an absent family was empty.
type ExportManifest struct {
	Schema                 string           `json:"schema"`
	Repository             string           `json:"repository"`
	EvidenceGeneration     string           `json:"evidence_generation"`
	EvidenceFrontier       []string         `json:"evidence_frontier"`
	EvidenceFrontierDigest string           `json:"evidence_frontier_digest"`
	Completeness           string           `json:"completeness"`
	CompletenessReasons    []string         `json:"completeness_reasons"`
	Window                 *ExportWindow    `json:"window,omitempty"`
	Families               []FamilyCoverage `json:"families"`
}

type ExportOptions struct {
	Repository string
	WindowFrom *time.Time
	WindowTo   *time.Time
}

// DeriveProjectedExport converts the canonical task projection to import
// interchange and carries cheap current projections as declared extensions.
// Every read is tied to the same active generation; source event IDs and task
// frontiers form the explicit evidence frontier.
func DeriveProjectedExport(ctx context.Context, store indexstore.Store, options ExportOptions) (Document, error) {
	if store == nil {
		return Document{}, fmt.Errorf("export index store is unavailable")
	}
	repository := strings.TrimSpace(options.Repository)
	if repository == "" {
		return Document{}, fmt.Errorf("repository is required")
	}
	snapshot, err := (beads.IndexExportSource{Store: store}).Snapshot(ctx, repository, time.Now().UTC(), true)
	if err != nil {
		return Document{}, err
	}
	out := Document{Schema: Schema, Source: "manifest.projected-export.v1", Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: map[string]Principal{}, ProjectedEntities: map[string][]json.RawMessage{}}
	frontier := []string{}
	families := []FamilyCoverage{}
	originalByID := map[string]string{}
	for _, issue := range snapshot.Issues {
		originalByID[issue.ID] = exportOriginalID(issue.ID, issue.Metadata)
		if len(out.Projects) == 0 && len(out.Cycles) == 0 && len(out.Principals) == 0 {
			var shared Context
			if raw := issue.Metadata[metadataContext]; raw != "" && json.Unmarshal([]byte(raw), &shared) == nil {
				out.Projects, out.Cycles, out.Principals = shared.Projects, shared.Cycles, shared.Principals
			}
		}
	}
	include := map[string]bool{}
	for _, issue := range snapshot.Issues {
		include[issue.ID] = inExportWindow(issue, options)
	}
	for changed := true; changed; {
		changed = false
		for _, issue := range snapshot.Issues {
			if !include[issue.ID] {
				continue
			}
			if issue.Epic != "" && !include[issue.Epic] {
				include[issue.Epic], changed = true, true
			}
			for _, dep := range issue.Dependencies {
				if !include[dep.DependsOnID] {
					include[dep.DependsOnID], changed = true, true
				}
			}
		}
	}
	for _, issue := range snapshot.Issues {
		if !include[issue.ID] {
			continue
		}
		task := Task{OriginalID: originalByID[issue.ID], Title: issue.Title, Description: issue.Description, State: issue.Status, Labels: append([]string(nil), issue.Labels...), Project: issue.Project}
		if placeholder := issue.Metadata[metadataPlaceholder]; placeholder != "" {
			kept := task.Labels[:0]
			for _, label := range task.Labels {
				if label != "import-assignee:"+placeholder {
					kept = append(kept, label)
				}
			}
			task.Labels = kept
			for key, principal := range out.Principals {
				if principal.Placeholder == placeholder {
					task.Assignee = key
					break
				}
			}
		} else if issue.Assignee != "" {
			for key, principal := range out.Principals {
				if strings.EqualFold(principal.PubKey, issue.Assignee) {
					task.Assignee = key
					break
				}
			}
		}
		if issue.Epic != "" {
			task.Parent = originalByID[issue.Epic]
		}
		if strings.HasPrefix(strings.ToUpper(issue.Priority), "P") {
			if value, parseErr := strconv.ParseInt(strings.TrimPrefix(strings.ToUpper(issue.Priority), "P"), 10, 32); parseErr == nil {
				task.Priority = int32(value)
			}
		}
		for _, dep := range issue.Dependencies {
			if target := originalByID[dep.DependsOnID]; target != "" {
				task.Relationships = append(task.Relationships, Relationship{Type: dep.Type, Target: target})
			}
		}
		for _, comment := range issue.Comments {
			task.Comments = append(task.Comments, Comment{OriginalID: comment.ID, Body: comment.Text, Author: comment.Author, CreatedAt: comment.Created})
		}
		if raw := issue.Metadata[metadataOriginalCreated]; raw != "" {
			task.CreatedAt = raw
		}
		if raw := issue.Metadata[metadataOriginalUpdated]; raw != "" {
			task.UpdatedAt = raw
		}
		if raw := issue.Metadata[metadataEstimate]; raw != "" {
			var n int64
			if _, e := fmt.Sscan(raw, &n); e == nil {
				task.Estimate = &n
			}
		}
		if raw := issue.Metadata[metadataLinks]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &task.Links)
		}
		if raw := issue.Metadata[metadataCycle]; raw != "" {
			task.Cycle = raw
		}
		out.Tasks = append(out.Tasks, task)
	}

	families = append(families, FamilyCoverage{Family: "tasks", Status: "included", Count: len(out.Tasks)})
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		active, found, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !found || active != snapshot.GenerationID {
			return fmt.Errorf("%w: active generation changed during export", indexstore.ErrRevisionUnavailable)
		}
		projection, e := tx.RepositoryProjectionSnapshot(ctx, repository, active)
		if e != nil {
			return e
		}
		for _, task := range projection.Tasks {
			frontier = append(frontier, task.Frontier...)
		}

		projects, e := tx.ListProjects(ctx, active, indexstore.ProjectQuery{Repository: repository, IncludeArchived: true})
		if e != nil {
			return e
		}
		projectIDs := map[string]bool{}
		for _, project := range out.Projects {
			projectIDs[project.OriginalID] = true
		}
		for _, record := range projects {
			if !projectIDs[record.Coordinate] {
				out.Projects = append(out.Projects, Project{OriginalID: record.Coordinate, Name: record.Project.Name, Description: record.Project.Description})
				projectIDs[record.Coordinate] = true
			}
			frontier = append(frontier, record.EventID)
		}
		families = append(families, FamilyCoverage{Family: "projects", Status: "included", Count: len(projects)})

		cycles, e := tx.ListCycles(ctx, active, indexstore.CycleQuery{Repository: repository, IncludeClosed: true})
		if e != nil {
			return e
		}
		cycleIDs := map[string]bool{}
		for _, cycle := range out.Cycles {
			cycleIDs[cycle.OriginalID] = true
		}
		for _, record := range cycles {
			if !cycleIDs[record.Coordinate] {
				out.Cycles = append(out.Cycles, Cycle{OriginalID: record.Coordinate, Name: record.Cycle.Name})
				cycleIDs[record.Coordinate] = true
			}
			frontier = append(frontier, record.EventID)
		}
		families = append(families, FamilyCoverage{Family: "cycles", Status: "included", Count: len(cycles)})

		collect := func(family string, records any, eventIDs []string) error {
			raw, count, marshalErr := marshalExportRecords(records)
			if marshalErr != nil {
				return marshalErr
			}
			out.ProjectedEntities[family] = raw
			frontier = append(frontier, eventIDs...)
			families = append(families, FamilyCoverage{Family: family, Status: "included", Count: count})
			return nil
		}
		workflows, e := tx.ListWorkflowConfigurations(ctx, active, indexstore.WorkflowConfigurationQuery{Repository: repository})
		if e != nil {
			return e
		}
		if e = collect("workflows", workflows, workflowEventIDs(workflows)); e != nil {
			return e
		}
		templates, e := tx.ListTemplates(ctx, active, indexstore.TemplateQuery{Repository: repository})
		if e != nil {
			return e
		}
		if e = collect("templates", templates, templateEventIDs(templates)); e != nil {
			return e
		}
		views, e := tx.ListSavedViews(ctx, active, indexstore.SavedViewQuery{Repository: repository, IncludeDeleted: true})
		if e != nil {
			return e
		}
		if e = collect("saved_views", views, savedViewEventIDs(views)); e != nil {
			return e
		}
		dashboards, e := tx.ListDashboards(ctx, active, indexstore.DashboardQuery{Repository: repository, IncludeDeleted: true})
		if e != nil {
			return e
		}
		if e = collect("dashboards", dashboards, dashboardEventIDs(dashboards)); e != nil {
			return e
		}
		customers, e := tx.ListCustomers(ctx, active, indexstore.CustomerQuery{Repository: repository, IncludeArchived: true})
		if e != nil {
			return e
		}
		if e = collect("customers", customers, customerEventIDs(customers)); e != nil {
			return e
		}
		conversations, e := tx.ListConversationProjections(ctx, active, indexstore.ConversationProjectionQuery{Repository: repository})
		if e != nil {
			return e
		}
		conversationFrontier := []string{}
		for _, record := range conversations {
			conversationFrontier = append(conversationFrontier, record.Frontier...)
		}
		if e = collect("conversation_links", conversations, conversationFrontier); e != nil {
			return e
		}
		if sla, found, readErr := tx.SLAPolicy(ctx, repository, active); readErr != nil {
			return readErr
		} else if found {
			if e = collect("sla_policies", []indexstore.SLAPolicyRecord{sla}, []string{sla.EventID}); e != nil {
				return e
			}
		} else {
			if e = collect("sla_policies", []indexstore.SLAPolicyRecord{}, nil); e != nil {
				return e
			}
		}
		if rules, found, readErr := tx.RoutingRules(ctx, repository, active); readErr != nil {
			return readErr
		} else if found {
			if e = collect("routing_rules", []indexstore.RoutingRulesRecord{rules}, []string{rules.EventID}); e != nil {
				return e
			}
		} else {
			if e = collect("routing_rules", []indexstore.RoutingRulesRecord{}, nil); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		return Document{}, err
	}
	projectIDs, cycleIDs := map[string]bool{}, map[string]bool{}
	for _, project := range out.Projects {
		projectIDs[project.OriginalID] = true
	}
	for _, cycle := range out.Cycles {
		cycleIDs[cycle.OriginalID] = true
	}
	for _, task := range out.Tasks {
		if task.Project != "" && !projectIDs[task.Project] {
			out.Projects = append(out.Projects, Project{OriginalID: task.Project, Name: task.Project})
			projectIDs[task.Project] = true
		}
		if task.Cycle != "" && !cycleIDs[task.Cycle] {
			out.Cycles = append(out.Cycles, Cycle{OriginalID: task.Cycle, Name: task.Cycle})
			cycleIDs[task.Cycle] = true
		}
	}

	// These projections exist but are not part of import-interchange.v1. Naming
	// them prevents absence from being misread as a complete empty export.
	for _, family := range []string{"team_policies", "notifications", "intake", "analytics_results", "project_health"} {
		families = append(families, FamilyCoverage{Family: family, Status: "omitted", Reason: "not representable in manifest.import-interchange.v1"})
	}
	frontier = indexstore.SortedUniqueStrings(frontier)
	reasons := []string{}
	completeness := string(snapshot.Evidence.Completeness)
	if snapshot.Evidence.CoverageState != indexstore.CompletenessComplete {
		reasons = append(reasons, "coverage:"+string(snapshot.Evidence.CoverageState)+":"+string(snapshot.Evidence.CoverageReason))
	}
	if snapshot.Evidence.MissingSeedProvenance {
		reasons = append(reasons, "missing_seed_provenance")
	}
	if snapshot.Evidence.PendingCount != 0 {
		reasons = append(reasons, fmt.Sprintf("pending_events:%d", snapshot.Evidence.PendingCount))
	}
	for _, family := range families {
		if family.Status == "omitted" {
			reasons = append(reasons, "omitted:"+family.Family)
		}
	}
	if len(reasons) != 0 {
		completeness = string(indexstore.CompletenessBoundedIncomplete)
	}
	sort.Strings(reasons)
	sort.Slice(families, func(i, j int) bool { return families[i].Family < families[j].Family })
	manifest := &ExportManifest{Schema: ExportManifestSchema, Repository: repository, EvidenceGeneration: snapshot.GenerationID, EvidenceFrontier: frontier, EvidenceFrontierDigest: protocol.FrontierDigest(frontier), Completeness: completeness, CompletenessReasons: reasons, Families: families}
	if options.WindowFrom != nil || options.WindowTo != nil {
		manifest.Window = &ExportWindow{}
		if options.WindowFrom != nil {
			manifest.Window.From = options.WindowFrom.UTC().Format(time.RFC3339)
		}
		if options.WindowTo != nil {
			manifest.Window.To = options.WindowTo.UTC().Format(time.RFC3339)
		}
	}
	out.ExportManifest = manifest
	return normalize(out), nil
}

func exportOriginalID(id string, metadata map[string]string) string {
	var aliases []string
	if raw := metadata[beads.AliasMetadataKey]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &aliases)
	}
	aliases = indexstore.SortedUniqueStrings(aliases)
	if certified := strings.TrimSpace(metadata[protocol.DisplayAliasMetadataKey]); certified != "" {
		kept := aliases[:0]
		for _, alias := range aliases {
			if alias != certified {
				kept = append(kept, alias)
			}
		}
		aliases = kept
	}
	if len(aliases) != 0 {
		return aliases[0]
	}
	return id
}

func inExportWindow(issue taskmodel.IssueDocument, options ExportOptions) bool {
	// Canonical task projection does not expose operation time in IssueDocument.
	// Windowing uses preserved source updated_at/created_at data when present;
	// records without source timestamps remain included rather than guessed away.
	raw := issue.Metadata[metadataOriginalUpdated]
	if raw == "" {
		raw = issue.Metadata[metadataOriginalCreated]
	}
	if raw == "" {
		return true
	}
	stamp, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return true
	}
	if options.WindowFrom != nil && stamp.Before(*options.WindowFrom) {
		return false
	}
	if options.WindowTo != nil && stamp.After(*options.WindowTo) {
		return false
	}
	return true
}

func marshalExportRecords(records any) ([]json.RawMessage, int, error) {
	encoded, err := json.Marshal(records)
	if err != nil {
		return nil, 0, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return nil, 0, err
	}
	return raw, len(raw), nil
}

func WriteJSON(w io.Writer, doc Document) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// QualifyCSV returns the CSV-shaped coverage boundary. CSV remains a task
// table; every interchange section it cannot encode is named rather than lost
// behind an unchanged completeness claim.
func QualifyCSV(doc Document) Document {
	if doc.ExportManifest == nil {
		return doc
	}
	copyManifest := *doc.ExportManifest
	copyManifest.Families = append([]FamilyCoverage(nil), copyManifest.Families...)
	copyManifest.CompletenessReasons = append([]string(nil), copyManifest.CompletenessReasons...)
	for _, family := range []string{"comments", "additional_relationships", "additional_links", "project_catalog_details", "cycle_catalog_details", "principals", "projected_entities"} {
		copyManifest.Families = append(copyManifest.Families, FamilyCoverage{Family: family, Status: "omitted", Reason: "not representable in the CSV task table"})
		copyManifest.CompletenessReasons = append(copyManifest.CompletenessReasons, "omitted:"+family)
	}
	copyManifest.Completeness = string(indexstore.CompletenessBoundedIncomplete)
	sort.Slice(copyManifest.Families, func(i, j int) bool { return copyManifest.Families[i].Family < copyManifest.Families[j].Family })
	sort.Strings(copyManifest.CompletenessReasons)
	doc.ExportManifest = &copyManifest
	return doc
}

func WriteCSV(w io.Writer, doc Document) error {
	cw := csv.NewWriter(w)
	header := []string{"original_id", "title", "description", "state", "priority", "estimate", "labels", "assignee", "parent", "project", "cycle", "relationship_type", "relationship_target", "link_title", "link_url", "created_at", "updated_at", "export_manifest"}
	if err := cw.Write(header); err != nil {
		return err
	}
	manifestJSON := ""
	if doc.ExportManifest != nil {
		encoded, err := json.Marshal(doc.ExportManifest)
		if err != nil {
			return err
		}
		manifestJSON = string(encoded)
	}
	for index, task := range doc.Tasks {
		estimate := ""
		if task.Estimate != nil {
			estimate = strconv.FormatInt(*task.Estimate, 10)
		}
		relType, relTarget := "", ""
		if len(task.Relationships) != 0 {
			relType, relTarget = task.Relationships[0].Type, task.Relationships[0].Target
		}
		linkTitle, linkURL := "", ""
		if len(task.Links) != 0 {
			linkTitle, linkURL = task.Links[0].Title, task.Links[0].URL
		}
		rowManifest := ""
		if index == 0 {
			rowManifest = manifestJSON
		}
		if err := cw.Write([]string{task.OriginalID, task.Title, task.Description, task.State, strconv.FormatInt(int64(task.Priority), 10), estimate, strings.Join(task.Labels, ";"), task.Assignee, task.Parent, task.Project, task.Cycle, relType, relTarget, linkTitle, linkURL, task.CreatedAt, task.UpdatedAt, rowManifest}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func workflowEventIDs(v []indexstore.WorkflowConfigurationRecord) []string {
	out := []string{}
	for _, r := range v {
		out = append(out, r.EventID)
	}
	return out
}
func templateEventIDs(v []indexstore.TemplateRecord) []string {
	out := []string{}
	for _, r := range v {
		out = append(out, r.EventID)
	}
	return out
}
func savedViewEventIDs(v []indexstore.SavedViewRecord) []string {
	out := []string{}
	for _, r := range v {
		out = append(out, r.EventID)
	}
	return out
}
func dashboardEventIDs(v []indexstore.DashboardRecord) []string {
	out := []string{}
	for _, r := range v {
		out = append(out, r.EventID)
	}
	return out
}
func customerEventIDs(v []indexstore.CustomerRecord) []string {
	out := []string{}
	for _, r := range v {
		out = append(out, r.EventID)
	}
	return out
}
