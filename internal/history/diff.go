package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func revisionDocument(engine *materializer.TaskMaterializer) (any, error) {
	state, err := engine.State()
	if err != nil {
		return nil, err
	}
	return revisionDocumentFromParts(state, engine.Comments(), engine.Conflicts())
}

func revisionDocumentFromParts(state protocol.TaskStateV3, comments []materializer.CommentRecord, conflicts []materializer.Conflict) (any, error) {
	taskValue, err := decodeValue(state)
	if err != nil {
		return nil, err
	}
	task, ok := taskValue.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("task state did not encode as an object")
	}
	delete(task, "dependencies")
	dependencies := make(map[string]any, len(state.Dependencies))
	for _, edge := range state.Dependencies {
		value, err := decodeValue(edge)
		if err != nil {
			return nil, err
		}
		dependencies[edge.EdgeID] = value
	}
	commentValues := make(map[string]any, len(comments))
	for _, comment := range comments {
		value, err := decodeValue(comment)
		if err != nil {
			return nil, err
		}
		commentValues[comment.ID] = value
	}
	conflictValues := make(map[string]any, len(conflicts))
	for _, conflict := range conflicts {
		value, err := decodeValue(conflict)
		if err != nil {
			return nil, err
		}
		conflictValues[conflictKey(conflict)] = value
	}
	return map[string]any{
		"task": task, "dependencies": dependencies, "comments": commentValues, "conflicts": conflictValues,
	}, nil
}

func diffRevisions(from, to TaskRevision) ([]FieldDiff, error) {
	left, err := revisionDocumentFromParts(from.State, from.Comments, from.Conflicts)
	if err != nil {
		return nil, err
	}
	right, err := revisionDocumentFromParts(to.State, to.Comments, to.Conflicts)
	if err != nil {
		return nil, err
	}
	return diffDocumentValues(left, right)
}

func diffDocumentValues(before, after any) ([]FieldChange, error) {
	output := make([]FieldChange, 0)
	if err := walkDiff("", before, after, &output); err != nil {
		return nil, err
	}
	sort.Slice(output, func(i, j int) bool {
		if output[i].Path != output[j].Path {
			return output[i].Path < output[j].Path
		}
		return output[i].Kind < output[j].Kind
	})
	return output, nil
}

func walkDiff(path string, before, after any, output *[]FieldChange) error {
	if valuesEqual(before, after) {
		return nil
	}
	leftMap, leftIsMap := before.(map[string]any)
	rightMap, rightIsMap := after.(map[string]any)
	if leftIsMap && rightIsMap {
		keys := make([]string, 0, len(leftMap)+len(rightMap))
		seen := make(map[string]struct{}, len(leftMap)+len(rightMap))
		for key := range leftMap {
			seen[key] = struct{}{}
		}
		for key := range rightMap {
			seen[key] = struct{}{}
		}
		for key := range seen {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			left, leftOK := leftMap[key]
			right, rightOK := rightMap[key]
			child := path + "/" + escapeJSONPointer(key)
			switch {
			case !leftOK:
				raw, err := canonicalValue(right)
				if err != nil {
					return err
				}
				*output = append(*output, FieldChange{Path: child, Kind: ChangeAdded, After: raw})
			case !rightOK:
				raw, err := canonicalValue(left)
				if err != nil {
					return err
				}
				*output = append(*output, FieldChange{Path: child, Kind: ChangeRemoved, Before: raw})
			default:
				if err := walkDiff(child, left, right, output); err != nil {
					return err
				}
			}
		}
		return nil
	}
	leftArray, leftIsArray := before.([]any)
	rightArray, rightIsArray := after.([]any)
	if leftIsArray && rightIsArray {
		beforeRaw, err := canonicalValue(leftArray)
		if err != nil {
			return err
		}
		afterRaw, err := canonicalValue(rightArray)
		if err != nil {
			return err
		}
		added, removed, err := arrayDelta(leftArray, rightArray)
		if err != nil {
			return err
		}
		*output = append(*output, FieldChange{Path: nonEmptyPath(path), Kind: ChangeModified, Before: beforeRaw, After: afterRaw, Added: added, Removed: removed})
		return nil
	}
	beforeRaw, err := canonicalValue(before)
	if err != nil {
		return err
	}
	afterRaw, err := canonicalValue(after)
	if err != nil {
		return err
	}
	kind := ChangeModified
	if before == nil {
		kind = ChangeAdded
	}
	if after == nil {
		kind = ChangeRemoved
	}
	change := FieldChange{Path: nonEmptyPath(path), Kind: kind}
	if kind != ChangeAdded {
		change.Before = beforeRaw
	}
	if kind != ChangeRemoved {
		change.After = afterRaw
	}
	*output = append(*output, change)
	return nil
}

func arrayDelta(before, after []any) ([]json.RawMessage, []json.RawMessage, error) {
	left := make(map[string]json.RawMessage, len(before))
	right := make(map[string]json.RawMessage, len(after))
	for _, value := range before {
		raw, err := canonicalValue(value)
		if err != nil {
			return nil, nil, err
		}
		left[string(raw)] = raw
	}
	for _, value := range after {
		raw, err := canonicalValue(value)
		if err != nil {
			return nil, nil, err
		}
		right[string(raw)] = raw
	}
	addedKeys, removedKeys := make([]string, 0), make([]string, 0)
	for key := range right {
		if _, ok := left[key]; !ok {
			addedKeys = append(addedKeys, key)
		}
	}
	for key := range left {
		if _, ok := right[key]; !ok {
			removedKeys = append(removedKeys, key)
		}
	}
	sort.Strings(addedKeys)
	sort.Strings(removedKeys)
	added := make([]json.RawMessage, 0, len(addedKeys))
	removed := make([]json.RawMessage, 0, len(removedKeys))
	for _, key := range addedKeys {
		added = append(added, cloneRaw(right[key]))
	}
	for _, key := range removedKeys {
		removed = append(removed, cloneRaw(left[key]))
	}
	if len(added) == 0 {
		added = nil
	}
	if len(removed) == 0 {
		removed = nil
	}
	return added, removed, nil
}

func decodeValue(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var output any
	if err := decoder.Decode(&output); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("decode canonical value: trailing data")
	}
	return output, nil
}

func canonicalValue(value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return indexstore.CanonicalJSON(raw)
}

func documentDigest(value any) (string, error) {
	raw, err := canonicalValue(value)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(raw), nil
}

func valuesEqual(left, right any) bool {
	leftRaw, leftErr := json.Marshal(left)
	rightRaw, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftRaw, rightRaw)
}

func escapeJSONPointer(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "~", "~0"), "/", "~1")
}

func nonEmptyPath(path string) string {
	if path == "" {
		return "/"
	}
	return path
}
