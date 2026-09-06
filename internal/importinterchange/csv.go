package importinterchange

import (
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

var csvFields = map[string]bool{"original_id": true, "title": true, "description": true, "state": true, "priority": true, "estimate": true, "labels": true, "assignee": true, "parent": true, "project": true, "cycle": true, "relationship_type": true, "relationship_target": true, "link_title": true, "link_url": true, "created_at": true, "updated_at": true}

// DecodeCSV translates RFC 4180 CSV to the canonical document. encoding/csv
// deliberately handles quoted delimiters, CRLF and quoted multiline fields.
func DecodeCSV(r io.Reader, source string, mapping Mapping) (Document, error) {
	if r == nil {
		return Document{}, fmt.Errorf("CSV reader is required")
	}
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.ReuseRecord = false
	header, err := cr.Read()
	if err != nil {
		return Document{}, fmt.Errorf("read CSV header: %w", err)
	}
	if len(header) == 0 {
		return Document{}, fmt.Errorf("CSV header is empty")
	}
	positions := map[string]int{}
	for i, name := range header {
		name = strings.TrimSpace(name)
		if name == "" {
			return Document{}, fmt.Errorf("CSV column %d is empty", i+1)
		}
		if prior, ok := positions[name]; ok {
			return Document{}, fmt.Errorf("CSV column %q is duplicated at columns %d and %d", name, prior+1, i+1)
		}
		positions[name] = i
	}
	columns := map[string]int{}
	for field, name := range mapping.Columns {
		if !csvFields[field] {
			return Document{}, fmt.Errorf("CSV mapping field %q is unknown", field)
		}
		name = strings.TrimSpace(name)
		if name == "" {
			return Document{}, fmt.Errorf("CSV mapping for %q is empty", field)
		}
		pos, ok := positions[name]
		if !ok {
			return Document{}, fmt.Errorf("CSV mapped column %q for %s is missing", name, field)
		}
		columns[field] = pos
	}
	for _, required := range []string{"original_id", "title", "state"} {
		if _, ok := columns[required]; !ok {
			return Document{}, fmt.Errorf("CSV mapping requires %s", required)
		}
	}
	doc := Document{Schema: Schema, Source: strings.TrimSpace(source), Tasks: []Task{}, Projects: []Project{}, Cycles: []Cycle{}, Principals: mapping.Principals}
	projects, cycles := map[string]bool{}, map[string]bool{}
	value := func(row []string, key string) string {
		p, ok := columns[key]
		if !ok || p >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[p])
	}
	for line := 2; ; line++ {
		row, e := cr.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return Document{}, fmt.Errorf("read CSV record %d: %w", line, e)
		}
		if len(row) != len(header) {
			return Document{}, fmt.Errorf("CSV record %d has %d columns; want %d", line, len(row), len(header))
		}
		t := Task{OriginalID: value(row, "original_id"), Title: value(row, "title"), Description: value(row, "description"), State: value(row, "state"), Assignee: value(row, "assignee"), Parent: value(row, "parent"), Project: value(row, "project"), Cycle: value(row, "cycle"), CreatedAt: value(row, "created_at"), UpdatedAt: value(row, "updated_at")}
		priority := value(row, "priority")
		if priority == "" {
			t.Priority = 2
		} else {
			n, x := strconv.ParseInt(strings.TrimPrefix(strings.ToUpper(priority), "P"), 10, 32)
			if x != nil {
				return Document{}, fmt.Errorf("CSV record %d priority %q is invalid", line, priority)
			}
			t.Priority = int32(n)
		}
		if estimate := value(row, "estimate"); estimate != "" {
			n, x := strconv.ParseInt(estimate, 10, 64)
			if x != nil {
				return Document{}, fmt.Errorf("CSV record %d estimate %q is invalid", line, estimate)
			}
			t.Estimate = &n
		}
		if labels := value(row, "labels"); labels != "" {
			for _, label := range strings.Split(labels, ";") {
				if label = strings.TrimSpace(label); label != "" {
					t.Labels = append(t.Labels, label)
				}
			}
		}
		if target := value(row, "relationship_target"); target != "" {
			typ := value(row, "relationship_type")
			if typ == "" {
				return Document{}, fmt.Errorf("CSV record %d relationship_type is required with relationship_target", line)
			}
			t.Relationships = []Relationship{{Type: typ, Target: target}}
		}
		if link := value(row, "link_url"); link != "" {
			t.Links = []Link{{Title: value(row, "link_title"), URL: link}}
		}
		doc.Tasks = append(doc.Tasks, t)
		if t.Project != "" && !projects[t.Project] {
			projects[t.Project] = true
			doc.Projects = append(doc.Projects, Project{OriginalID: t.Project, Name: t.Project})
		}
		if t.Cycle != "" && !cycles[t.Cycle] {
			cycles[t.Cycle] = true
			doc.Cycles = append(doc.Cycles, Cycle{OriginalID: t.Cycle, Name: t.Cycle})
		}
	}
	if len(doc.Tasks) == 0 {
		return Document{}, fmt.Errorf("CSV contains no task records")
	}
	sort.Slice(doc.Projects, func(i, j int) bool { return doc.Projects[i].OriginalID < doc.Projects[j].OriginalID })
	sort.Slice(doc.Cycles, func(i, j int) bool { return doc.Cycles[i].OriginalID < doc.Cycles[j].OriginalID })
	return normalize(doc), nil
}
