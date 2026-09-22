package materializer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func canonicalJSON(raw json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("multiple JSON values")
		}
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

func eventFingerprint(event *gonostr.Event) (string, error) {
	encoded, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func cloneEvent(event *gonostr.Event) *gonostr.Event {
	if event == nil {
		return nil
	}
	cloned := *event
	cloned.Tags = make(gonostr.Tags, len(event.Tags))
	for i, tag := range event.Tags {
		cloned.Tags[i] = append(gonostr.Tag(nil), tag...)
	}
	return &cloned
}

func cloneOperation(operation protocol.Operation) protocol.Operation {
	cloned := operation
	cloned.Targets = append([]string(nil), operation.Targets...)
	cloned.Parents = append([]string(nil), operation.Parents...)
	cloned.ObservedAdds = append([]string(nil), operation.ObservedAdds...)
	cloned.Value = cloneRaw(operation.Value)
	if operation.Edge != nil {
		edge := *operation.Edge
		edge.Metadata = cloneRaw(operation.Edge.Metadata)
		cloned.Edge = &edge
	}
	if operation.Import != nil {
		importMetadata := *operation.Import
		cloned.Import = &importMetadata
	}
	return cloned
}

func cloneContext(context OperationContext) OperationContext {
	context.Operation = cloneOperation(context.Operation)
	return context
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), raw...)
}

func compareVersion(left, right VersionRef) int {
	if left.CreatedAt < right.CreatedAt {
		return -1
	}
	if left.CreatedAt > right.CreatedAt {
		return 1
	}
	return strings.Compare(left.EventID, right.EventID)
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// kindRepositoryAnnouncementDecimal is the decimal wire form of
// protocol.KindRepositoryAnnouncement, computed once so coordinate validation
// compares against a precomputed string instead of allocating one per call.
var kindRepositoryAnnouncementDecimal = strconv.Itoa(protocol.KindRepositoryAnnouncement)

func validTaskCoordinate(coordinate TaskCoordinate) error {
	parts := strings.SplitN(coordinate.Repository, ":", 3)
	if len(parts) != 3 || parts[0] != kindRepositoryAnnouncementDecimal || parts[2] == "" {
		return fmt.Errorf("repository must be a kind 30617 coordinate")
	}
	if len(parts[1]) != 64 {
		return fmt.Errorf("repository author must be a pubkey")
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return fmt.Errorf("repository author must be a pubkey")
	}
	if !validIdentifier(coordinate.TaskID) {
		return fmt.Errorf("task ID is invalid")
	}
	return nil
}

func validIdentifier(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value &&
		!strings.ContainsAny(value, "\x00\r\n") && utf8.ValidString(value)
}
