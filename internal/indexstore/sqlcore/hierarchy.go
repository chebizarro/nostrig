package sqlcore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type hierarchyCursor struct {
	Version     string `json:"version"`
	Generation  string `json:"generation"`
	QueryDigest string `json:"query_digest"`
	Depth       int    `json:"depth"`
	TaskID      string `json:"task_id"`
}

func (r *readTx) ResolveTaskIdentifier(ctx context.Context, generationID, repository, value string) (indexstore.TaskKey, bool, error) {
	repository, value = strings.TrimSpace(repository), strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "task:")
	if repository == "" || generationID == "" || value == "" {
		return indexstore.TaskKey{}, false, fmt.Errorf("repository, generation, and task identifier are required")
	}
	var taskID string
	err := r.q.QueryRowContext(ctx, `SELECT task_id FROM task_projections WHERE repository=? AND generation_id=? AND task_id=?`, repository, generationID, value).Scan(&taskID)
	if err == nil {
		return indexstore.TaskKey{Repository: repository, TaskID: taskID}, true, nil
	}
	if err != sql.ErrNoRows {
		return indexstore.TaskKey{}, false, err
	}
	err = r.q.QueryRowContext(ctx, `SELECT task_id FROM task_projection_aliases WHERE repository=? AND generation_id=? AND alias=? AND is_display=1`, repository, generationID, value).Scan(&taskID)
	if err == nil {
		return indexstore.TaskKey{Repository: repository, TaskID: taskID}, true, nil
	}
	if err != sql.ErrNoRows {
		return indexstore.TaskKey{}, false, err
	}
	rows, err := r.q.QueryContext(ctx, `SELECT task_id FROM task_projection_aliases WHERE repository=? AND generation_id=? AND alias=? ORDER BY task_id LIMIT 2`, repository, generationID, value)
	if err != nil {
		return indexstore.TaskKey{}, false, err
	}
	defer rows.Close()
	matches := make([]string, 0, 2)
	for rows.Next() {
		if err := rows.Scan(&taskID); err != nil {
			return indexstore.TaskKey{}, false, err
		}
		matches = append(matches, taskID)
	}
	if err := rows.Err(); err != nil {
		return indexstore.TaskKey{}, false, err
	}
	if len(matches) > 1 {
		return indexstore.TaskKey{}, false, fmt.Errorf("%w: %q", indexstore.ErrAmbiguousAlias, value)
	}
	if len(matches) == 0 {
		return indexstore.TaskKey{}, false, nil
	}
	return indexstore.TaskKey{Repository: repository, TaskID: matches[0]}, true, nil
}

func (r *readTx) DisplayAliasReservation(ctx context.Context, repository, taskID string) (indexstore.DisplayAliasReservation, bool, error) {
	return readDisplayAliasReservation(ctx, r.q, strings.TrimSpace(repository), strings.TrimSpace(taskID), "")
}

func readDisplayAliasReservation(ctx context.Context, q queryer, repository, taskID, allocationID string) (indexstore.DisplayAliasReservation, bool, error) {
	column, value := "task_id", taskID
	if allocationID != "" {
		column, value = "allocation_id", allocationID
	}
	if repository == "" || value == "" {
		return indexstore.DisplayAliasReservation{}, false, nil
	}
	var body []byte
	err := q.QueryRowContext(ctx, `SELECT record_json FROM display_alias_reservations WHERE repository=? AND `+column+`=?`, repository, value).Scan(&body)
	if err == sql.ErrNoRows {
		return indexstore.DisplayAliasReservation{}, false, nil
	}
	if err != nil {
		return indexstore.DisplayAliasReservation{}, false, err
	}
	var reservation indexstore.DisplayAliasReservation
	if err := json.Unmarshal(body, &reservation); err != nil {
		return indexstore.DisplayAliasReservation{}, false, fmt.Errorf("%w: decode display alias reservation: %v", indexstore.ErrIntegrityViolation, err)
	}
	if reservation.Repository != repository || (taskID != "" && reservation.TaskID != taskID) || (allocationID != "" && reservation.AllocationID != allocationID) {
		return indexstore.DisplayAliasReservation{}, false, fmt.Errorf("%w: display alias reservation identity mismatch", indexstore.ErrIntegrityViolation)
	}
	return reservation, true, nil
}

func (w *writeTx) ReserveDisplayAlias(ctx context.Context, input indexstore.DisplayAliasRequest) (indexstore.DisplayAliasReservation, error) {
	request := input
	request.Repository = strings.TrimSpace(request.Repository)
	request.ExpectedGeneration = strings.TrimSpace(request.ExpectedGeneration)
	request.TeamID = strings.TrimSpace(request.TeamID)
	request.TaskID = strings.TrimSpace(strings.TrimPrefix(request.TaskID, "task:"))
	request.ParentTaskID = strings.TrimSpace(strings.TrimPrefix(request.ParentTaskID, "task:"))
	request.Prefix = strings.TrimSpace(request.Prefix)
	request.PreferredAlias = strings.TrimSpace(request.PreferredAlias)
	request.AllocationID = strings.TrimSpace(request.AllocationID)
	if request.Repository == "" || request.ExpectedGeneration == "" || request.TaskID == "" || request.AllocationID == "" {
		return indexstore.DisplayAliasReservation{}, fmt.Errorf("display alias repository, expected generation, task ID, and allocation ID are required")
	}
	var active string
	if err := w.q.QueryRowContext(ctx, `SELECT generation_id FROM active_generations WHERE repository=?`, request.Repository).Scan(&active); err != nil {
		if err == sql.ErrNoRows {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: repository has no active generation", indexstore.ErrGenerationChanged)
		}
		return indexstore.DisplayAliasReservation{}, err
	}
	if active != request.ExpectedGeneration {
		return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: expected %s, active %s", indexstore.ErrGenerationChanged, request.ExpectedGeneration, active)
	}
	if request.Prefix == "" {
		request.Prefix = nip34.DefaultBeadsPrefix(request.Repository, "")
	} else {
		request.Prefix = nip34.NormalizeBeadsPrefix(request.Prefix)
		if request.Prefix == "" {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("invalid display alias prefix")
		}
	}
	if err := synchronizeProjectedDisplayAliases(ctx, w.q, request.Repository, active); err != nil {
		return indexstore.DisplayAliasReservation{}, err
	}
	if existing, found, err := readDisplayAliasReservation(ctx, w.q, request.Repository, request.TaskID, ""); err != nil {
		return indexstore.DisplayAliasReservation{}, err
	} else if found {
		if existing.ParentTaskID != request.ParentTaskID || existing.TeamID != request.TeamID || existing.RequestPrefix != request.Prefix ||
			existing.PreferredAlias != request.PreferredAlias || existing.AllocationID != request.AllocationID {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: task %s already has an incompatible reservation", indexstore.ErrDisplayAliasConflict, request.TaskID)
		}
		return existing, nil
	}
	if existing, found, err := readDisplayAliasReservation(ctx, w.q, request.Repository, "", request.AllocationID); err != nil {
		return indexstore.DisplayAliasReservation{}, err
	} else if found {
		return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: allocation ID belongs to task %s", indexstore.ErrDisplayAliasConflict, existing.TaskID)
	}

	alias, ordinal := "", uint64(0)
	if request.ParentTaskID != "" {
		if request.PreferredAlias != "" {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("preferred aliases are valid only for root tasks")
		}
		parent, found, err := readDisplayAliasReservation(ctx, w.q, request.Repository, request.ParentTaskID, "")
		if err != nil {
			return indexstore.DisplayAliasReservation{}, err
		}
		if !found || parent.Kind != indexstore.DisplayAliasFinal {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: parent %s has no final display alias", indexstore.ErrHierarchyInvalid, request.ParentTaskID)
		}
		if _, err := w.q.ExecContext(ctx, `INSERT INTO display_alias_counters(repository,parent_task_id,next_ordinal) VALUES (?,?,1) ON CONFLICT(repository,parent_task_id) DO NOTHING`, request.Repository, request.ParentTaskID); err != nil {
			return indexstore.DisplayAliasReservation{}, mapSQLError(err)
		}
		for {
			if err := w.q.QueryRowContext(ctx, `SELECT next_ordinal FROM display_alias_counters WHERE repository=? AND parent_task_id=?`, request.Repository, request.ParentTaskID).Scan(&ordinal); err != nil {
				return indexstore.DisplayAliasReservation{}, err
			}
			if _, err := w.q.ExecContext(ctx, `UPDATE display_alias_counters SET next_ordinal=? WHERE repository=? AND parent_task_id=?`, ordinal+1, request.Repository, request.ParentTaskID); err != nil {
				return indexstore.DisplayAliasReservation{}, err
			}
			alias = parent.Alias + "." + fmt.Sprint(ordinal)
			if _, err := nip34.ParseDisplayAlias(alias); err != nil {
				return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: %v", indexstore.ErrHierarchyDepthLimit, err)
			}
			occupied, err := displayAliasOccupied(ctx, w.q, request.Repository, active, alias, request.TaskID)
			if err != nil {
				return indexstore.DisplayAliasReservation{}, err
			}
			if !occupied {
				break
			}
		}
	} else if request.PreferredAlias != "" {
		parsed, err := nip34.ParseDisplayAlias(request.PreferredAlias)
		if err != nil || len(parsed.Ordinals) != 0 {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("preferred display alias must be a valid root alias")
		}
		occupied, err := displayAliasOccupied(ctx, w.q, request.Repository, active, request.PreferredAlias, request.TaskID)
		if err != nil {
			return indexstore.DisplayAliasReservation{}, err
		}
		if occupied {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: alias %s is already in use", indexstore.ErrDisplayAliasConflict, request.PreferredAlias)
		}
		alias = request.PreferredAlias
	} else {
		for probe := uint64(0); probe < 4096; probe++ {
			candidate, err := nip34.DisplayAliasRootCandidate(request.Prefix, request.Repository, request.TaskID, request.AllocationID, probe)
			if err != nil {
				return indexstore.DisplayAliasReservation{}, err
			}
			occupied, err := displayAliasOccupied(ctx, w.q, request.Repository, active, candidate, request.TaskID)
			if err != nil {
				return indexstore.DisplayAliasReservation{}, err
			}
			if !occupied {
				alias = candidate
				break
			}
		}
		if alias == "" {
			return indexstore.DisplayAliasReservation{}, fmt.Errorf("%w: root collision probe limit exceeded", indexstore.ErrDisplayAliasConflict)
		}
	}
	reservation := indexstore.DisplayAliasReservation{
		Repository: request.Repository, TeamID: request.TeamID, TaskID: request.TaskID, ParentTaskID: request.ParentTaskID,
		Alias: alias, Kind: indexstore.DisplayAliasFinal, Ordinal: ordinal, AllocationID: request.AllocationID,
		RequestPrefix: request.Prefix, PreferredAlias: request.PreferredAlias, CreatedAt: time.Now().UTC(),
	}
	if err := insertDisplayAliasReservation(ctx, w.q, reservation); err != nil {
		return indexstore.DisplayAliasReservation{}, err
	}
	return reservation, nil
}

func displayAliasOccupied(ctx context.Context, q queryer, repository, generation, alias, taskID string) (bool, error) {
	var existing string
	err := q.QueryRowContext(ctx, `SELECT task_id FROM display_alias_reservations WHERE repository=? AND alias=?`, repository, alias).Scan(&existing)
	if err == nil {
		return existing != taskID, nil
	}
	if err != sql.ErrNoRows {
		return false, err
	}
	err = q.QueryRowContext(ctx, `SELECT task_id FROM task_projection_aliases WHERE repository=? AND generation_id=? AND alias=? ORDER BY task_id LIMIT 1`, repository, generation, alias).Scan(&existing)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return existing != taskID, nil
}

func insertDisplayAliasReservation(ctx context.Context, q queryer, reservation indexstore.DisplayAliasReservation) error {
	body, err := json.Marshal(reservation)
	if err != nil {
		return err
	}
	body, err = indexstore.CanonicalJSON(body)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO display_alias_reservations(
		repository,team_id,task_id,parent_task_id,alias,alias_kind,ordinal,allocation_id,request_prefix,preferred_alias,created_at_ns,record_json
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, reservation.Repository, reservation.TeamID, reservation.TaskID, reservation.ParentTaskID,
		reservation.Alias, reservation.Kind, reservation.Ordinal, reservation.AllocationID, reservation.RequestPrefix, reservation.PreferredAlias,
		reservation.CreatedAt.UnixNano(), body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

// synchronizeProjectedDisplayAliases recovers durable reservation/counter state
// from certified checkpoint aliases. It is order-independent once both a child
// and its lexical parent alias are present in the generation.
func synchronizeProjectedDisplayAliases(ctx context.Context, q queryer, repository, generation string) error {
	rows, err := q.QueryContext(ctx, `SELECT task_id, record_json FROM task_projections WHERE repository=? AND generation_id=? AND display_alias!='' ORDER BY task_id`, repository, generation)
	if err != nil {
		return err
	}
	type projected struct {
		taskID, teamID, alias string
		parsed                nip34.DisplayAlias
	}
	items := make([]projected, 0)
	byAlias := make(map[string]string)
	for rows.Next() {
		var taskID string
		var body []byte
		if err := rows.Scan(&taskID, &body); err != nil {
			rows.Close()
			return err
		}
		record, err := decodeRecord[indexstore.TaskRecord](body, "display alias projection")
		if err != nil {
			rows.Close()
			return err
		}
		document, err := indexstore.BuildTaskQueryDocument(record)
		if err != nil {
			rows.Close()
			return err
		}
		parsed, err := nip34.ParseDisplayAlias(document.DisplayAlias)
		if err != nil {
			rows.Close()
			return fmt.Errorf("%w: %v", indexstore.ErrIntegrityViolation, err)
		}
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
			rows.Close()
			return err
		}
		if prior, exists := byAlias[document.DisplayAlias]; exists && prior != taskID {
			rows.Close()
			return fmt.Errorf("%w: duplicate final display alias %s", indexstore.ErrIntegrityViolation, document.DisplayAlias)
		}
		byAlias[document.DisplayAlias] = taskID
		items = append(items, projected{taskID: taskID, teamID: checkpoint.Task.TeamID, alias: document.DisplayAlias, parsed: parsed})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range items {
		parentTaskID, ordinal := "", uint64(0)
		if len(item.parsed.Ordinals) != 0 {
			parentTaskID = byAlias[item.parsed.Parent()]
			if parentTaskID == "" {
				// The parent may be inserted later in this staging generation.
				continue
			}
			ordinal = item.parsed.Ordinals[len(item.parsed.Ordinals)-1]
		}
		allocationID := "derived:" + indexstore.DigestBytes([]byte(repository+"\x00"+item.taskID+"\x00"+item.alias))
		reservation := indexstore.DisplayAliasReservation{Repository: repository, TeamID: item.teamID, TaskID: item.taskID,
			ParentTaskID: parentTaskID, Alias: item.alias, Kind: indexstore.DisplayAliasFinal, Ordinal: ordinal,
			AllocationID: allocationID, RequestPrefix: item.parsed.Prefix, CreatedAt: time.Unix(0, 0).UTC()}
		if len(item.parsed.Ordinals) == 0 {
			reservation.PreferredAlias = item.alias
		}
		if existing, found, err := readDisplayAliasReservation(ctx, q, repository, item.taskID, ""); err != nil {
			return err
		} else if found {
			if existing.Alias != item.alias || existing.TeamID != item.teamID {
				return fmt.Errorf("%w: task %s changed final display alias or team", indexstore.ErrIntegrityViolation, item.taskID)
			}
		} else if err := insertDisplayAliasReservation(ctx, q, reservation); err != nil {
			return err
		}
		if parentTaskID != "" {
			if _, err := q.ExecContext(ctx, `INSERT INTO display_alias_counters(repository,parent_task_id,next_ordinal) VALUES (?,?,?)
				ON CONFLICT(repository,parent_task_id) DO UPDATE SET next_ordinal=max(display_alias_counters.next_ordinal,excluded.next_ordinal)`, repository, parentTaskID, ordinal+1); err != nil {
				return mapSQLError(err)
			}
		}
	}
	return nil
}

func (r *readTx) Hierarchy(ctx context.Context, generationID string, input indexstore.HierarchyQuery) (indexstore.HierarchyPage, error) {
	query, digest, err := normalizeHierarchyQuery(input)
	if err != nil {
		return indexstore.HierarchyPage{}, err
	}
	root, found, err := r.Task(ctx, indexstore.TaskKey{Repository: query.Repository, TaskID: query.RootTaskID}, generationID)
	if err != nil {
		return indexstore.HierarchyPage{}, err
	}
	if !found {
		return indexstore.HierarchyPage{}, fmt.Errorf("%w: root task %s was not found", indexstore.ErrHierarchyInvalid, query.RootTaskID)
	}
	type row struct {
		node      indexstore.HierarchyNode
		cycle     bool
		hasDeeper bool
	}
	items := make([]row, 0)
	separator := "\x1f"
	whereDeleted := ""
	if !query.IncludeDeleted {
		whereDeleted = " AND p.deleted=0"
	}
	if !query.Recursive {
		rows, err := r.q.QueryContext(ctx, `SELECT p.record_json,p.parent_id,p.display_alias FROM task_projections p
			WHERE p.repository=? AND p.generation_id=? AND p.parent_id=?`+whereDeleted+` ORDER BY p.task_id`, query.Repository, generationID, query.RootTaskID)
		if err != nil {
			return indexstore.HierarchyPage{}, err
		}
		for rows.Next() {
			var body []byte
			var parentID, displayAlias string
			if err := rows.Scan(&body, &parentID, &displayAlias); err != nil {
				rows.Close()
				return indexstore.HierarchyPage{}, err
			}
			record, _, err := decodeQueryTask(body, query.Repository, generationID)
			if err != nil {
				rows.Close()
				return indexstore.HierarchyPage{}, err
			}
			items = append(items, row{node: indexstore.HierarchyNode{Task: record, ParentID: parentID, DisplayAlias: displayAlias, Depth: 1, Path: []string{query.RootTaskID, record.Key.TaskID}}})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return indexstore.HierarchyPage{}, err
		}
		if err := rows.Close(); err != nil {
			return indexstore.HierarchyPage{}, err
		}
	} else {
		deletedSeed, deletedRecursive, deletedDeeper := "", "", ""
		if !query.IncludeDeleted {
			deletedSeed, deletedRecursive, deletedDeeper = " AND p.deleted=0", " AND c.deleted=0", " AND d.deleted=0"
		}
		sqlText := `WITH RECURSIVE tree(task_id,parent_id,depth,path,cycle) AS (
			SELECT p.task_id,p.parent_id,1,?||?||?||p.task_id||?,(1=0)
			FROM task_projections p WHERE p.repository=? AND p.generation_id=? AND p.parent_id=?` + deletedSeed + `
			UNION ALL
			SELECT c.task_id,c.parent_id,tree.depth+1,tree.path||c.task_id||?,
				instr(tree.path,?||c.task_id||?)>0
			FROM task_projections c JOIN tree ON c.repository=? AND c.generation_id=? AND c.parent_id=tree.task_id
			WHERE NOT tree.cycle AND tree.depth<?` + deletedRecursive + `
		)
		SELECT p.record_json,t.parent_id,p.display_alias,t.depth,t.path,t.cycle,
			EXISTS(SELECT 1 FROM task_projections d WHERE d.repository=p.repository AND d.generation_id=p.generation_id AND d.parent_id=t.task_id` + deletedDeeper + `)
		FROM tree t JOIN task_projections p ON p.repository=? AND p.generation_id=? AND p.task_id=t.task_id`
		rows, err := r.q.QueryContext(ctx, sqlText,
			separator, query.RootTaskID, separator, separator, query.Repository, generationID, query.RootTaskID,
			separator, separator, separator, query.Repository, generationID, query.MaxDepth,
			query.Repository, generationID)
		if err != nil {
			return indexstore.HierarchyPage{}, err
		}
		for rows.Next() {
			var body []byte
			var parentID, displayAlias, path string
			var depth int
			var cycle, hasDeeper bool
			if err := rows.Scan(&body, &parentID, &displayAlias, &depth, &path, &cycle, &hasDeeper); err != nil {
				rows.Close()
				return indexstore.HierarchyPage{}, err
			}
			record, _, err := decodeQueryTask(body, query.Repository, generationID)
			if err != nil {
				rows.Close()
				return indexstore.HierarchyPage{}, err
			}
			pathIDs := strings.Split(strings.Trim(path, separator), separator)
			items = append(items, row{node: indexstore.HierarchyNode{Task: record, ParentID: parentID, DisplayAlias: displayAlias, Depth: depth, Path: pathIDs}, cycle: cycle, hasDeeper: hasDeeper})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return indexstore.HierarchyPage{}, err
		}
		if err := rows.Close(); err != nil {
			return indexstore.HierarchyPage{}, err
		}
	}
	if len(items) > indexstore.MaxHierarchyNodes {
		return indexstore.HierarchyPage{}, fmt.Errorf("%w: reached %d nodes", indexstore.ErrHierarchyNodeLimit, len(items))
	}
	bounded := false
	for _, item := range items {
		if item.cycle {
			return indexstore.HierarchyPage{}, fmt.Errorf("%w: path %s", indexstore.ErrHierarchyCycle, strings.Join(item.node.Path, " -> "))
		}
		if query.Recursive && item.node.Depth == query.MaxDepth && item.hasDeeper {
			if !query.AllowIncomplete {
				return indexstore.HierarchyPage{}, fmt.Errorf("%w: descendants continue below task %s", indexstore.ErrHierarchyDepthLimit, item.node.Task.Key.TaskID)
			}
			bounded = true
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].node.Depth != items[j].node.Depth {
			return items[i].node.Depth < items[j].node.Depth
		}
		return items[i].node.Task.Key.TaskID < items[j].node.Task.Key.TaskID
	})
	allNodes := make([]indexstore.HierarchyNode, len(items))
	for i := range items {
		allNodes[i] = items[i].node
	}
	proof, err := hierarchyProof(root, allNodes)
	if err != nil {
		return indexstore.HierarchyPage{}, err
	}
	if bounded {
		proof.Completeness = indexstore.CompletenessBoundedIncomplete
	}
	start := 0
	if query.Cursor != "" {
		cursor, err := decodeHierarchyCursor(query.Cursor)
		if err != nil || cursor.Version != "v1" || cursor.Generation != generationID || cursor.QueryDigest != digest {
			return indexstore.HierarchyPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
		found := false
		for i, item := range allNodes {
			if item.Depth == cursor.Depth && item.Task.Key.TaskID == cursor.TaskID {
				start, found = i+1, true
				break
			}
		}
		if !found {
			return indexstore.HierarchyPage{}, fmt.Errorf("%w", indexstore.ErrInvalidQueryCursor)
		}
	}
	end := start + query.Limit
	if end > len(allNodes) {
		end = len(allNodes)
	}
	page := indexstore.HierarchyPage{Root: root, Nodes: append([]indexstore.HierarchyNode(nil), allNodes[start:end]...), Proof: proof}
	if end < len(allNodes) {
		page.NextCursor, err = encodeHierarchyCursor(hierarchyCursor{Version: "v1", Generation: generationID, QueryDigest: digest,
			Depth: allNodes[end-1].Depth, TaskID: allNodes[end-1].Task.Key.TaskID})
		if err != nil {
			return indexstore.HierarchyPage{}, err
		}
	}
	return page, nil
}

func normalizeHierarchyQuery(input indexstore.HierarchyQuery) (indexstore.HierarchyQuery, string, error) {
	query := input
	query.Repository = strings.TrimSpace(query.Repository)
	query.RootTaskID = strings.TrimSpace(strings.TrimPrefix(query.RootTaskID, "task:"))
	if query.Repository == "" || query.RootTaskID == "" {
		return query, "", fmt.Errorf("hierarchy repository and root task ID are required")
	}
	if query.MaxDepth == 0 {
		query.MaxDepth = indexstore.DefaultHierarchyMaxDepth
	}
	if query.MaxDepth < 1 || query.MaxDepth > indexstore.MaxHierarchyDepth {
		return query, "", fmt.Errorf("%w: max depth must be between 1 and %d", indexstore.ErrHierarchyDepthLimit, indexstore.MaxHierarchyDepth)
	}
	if !query.Recursive {
		query.MaxDepth = 1
	}
	if query.Limit == 0 {
		query.Limit = 100
	}
	if query.Limit < 1 || query.Limit > 500 {
		return query, "", fmt.Errorf("hierarchy page limit must be between 1 and 500")
	}
	identity := query
	identity.Cursor = ""
	body, err := json.Marshal(identity)
	if err != nil {
		return query, "", err
	}
	return query, indexstore.DigestBytes(body), nil
}

func hierarchyProof(root indexstore.TaskRecord, nodes []indexstore.HierarchyNode) (indexstore.HierarchyProof, error) {
	type digestNode struct {
		TaskID, ParentID, DisplayAlias, ProjectionRevision string
		Completeness                                       indexstore.Completeness
		MissingSeedProvenance                              bool
		PendingCount                                       int
		Deleted, Archived                                  bool
		Depth                                              int
		Path                                               []string
	}
	entries := make([]digestNode, 0, len(nodes)+1)
	add := func(record indexstore.TaskRecord, parent, display string, depth int, path []string) error {
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
			return err
		}
		entries = append(entries, digestNode{TaskID: record.Key.TaskID, ParentID: parent, DisplayAlias: display,
			ProjectionRevision: record.ProjectionRevision, Completeness: record.MaterializerCompleteness,
			MissingSeedProvenance: record.MissingSeedProvenance, PendingCount: record.PendingCount,
			Deleted: checkpoint.Task.DeletedAt != nil, Archived: checkpoint.Task.ArchivedAt != nil, Depth: depth, Path: append([]string(nil), path...)})
		return nil
	}
	rootDoc, err := indexstore.BuildTaskQueryDocument(root)
	if err != nil {
		return indexstore.HierarchyProof{}, err
	}
	if err := add(root, rootDoc.ParentID, rootDoc.DisplayAlias, 0, []string{root.Key.TaskID}); err != nil {
		return indexstore.HierarchyProof{}, err
	}
	for _, node := range nodes {
		if err := add(node.Task, node.ParentID, node.DisplayAlias, node.Depth, node.Path); err != nil {
			return indexstore.HierarchyProof{}, err
		}
	}
	proof := indexstore.HierarchyProof{TaskCount: uint64(len(entries)), Completeness: indexstore.CompletenessComplete}
	for _, entry := range entries {
		if hierarchyCompletenessRank(entry.Completeness) > hierarchyCompletenessRank(proof.Completeness) {
			proof.Completeness = entry.Completeness
		}
		proof.MissingSeedProvenance = proof.MissingSeedProvenance || entry.MissingSeedProvenance
		proof.PendingCount += uint64(entry.PendingCount)
	}
	body, err := json.Marshal(entries)
	if err != nil {
		return indexstore.HierarchyProof{}, err
	}
	proof.HierarchyDigest = indexstore.DigestBytes(body)
	return proof, nil
}

func hierarchyCompletenessRank(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessBoundedIncomplete:
		return 4
	case indexstore.CompletenessPendingParents:
		return 3
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessComplete:
		return 1
	default:
		return 5
	}
}

func encodeHierarchyCursor(cursor hierarchyCursor) (string, error) {
	body, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

func decodeHierarchyCursor(value string) (hierarchyCursor, error) {
	body, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return hierarchyCursor{}, err
	}
	var cursor hierarchyCursor
	err = json.Unmarshal(body, &cursor)
	return cursor, err
}
