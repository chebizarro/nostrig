package blobretention

import (
	"reflect"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// CitedDigests walks any decoded operation payload and returns every
// TaskArtifact.SHA256 it carries, at any depth.
func CitedDigests(payload any) []string {
	citations := citedArtifacts(payload)
	out := make([]string, 0, len(citations))
	seen := make(map[string]struct{}, len(citations))
	for _, c := range citations {
		if c.digest == "" {
			continue
		}
		if _, ok := seen[c.digest]; ok {
			continue
		}
		seen[c.digest] = struct{}{}
		out = append(out, c.digest)
	}
	return out
}

type artifactCitation struct {
	digest    string
	expiresAt int64
}

func citedArtifacts(payload any) []artifactCitation {
	var out []artifactCitation
	walkPayload(reflect.ValueOf(payload), func(artifact protocol.TaskArtifact) {
		if artifact.SHA256 == "" {
			return
		}
		var expiresAt int64
		if artifact.ExpiresAt != nil {
			expiresAt = *artifact.ExpiresAt
		}
		out = append(out, artifactCitation{digest: artifact.SHA256, expiresAt: expiresAt})
	})
	return out
}

func walkPayload(value reflect.Value, observe func(protocol.TaskArtifact)) {
	if !value.IsValid() {
		return
	}
	switch value.Kind() {
	case reflect.Ptr, reflect.Interface:
		if value.IsNil() {
			return
		}
		walkPayload(value.Elem(), observe)
		return
	case reflect.Array, reflect.Slice:
		for i := 0; i < value.Len(); i++ {
			walkPayload(value.Index(i), observe)
		}
		return
	case reflect.Struct:
		if value.Type().AssignableTo(reflect.TypeOf(protocol.TaskArtifact{})) {
			observe(value.Interface().(protocol.TaskArtifact))
			return
		}
		for i := 0; i < value.NumField(); i++ {
			walkPayload(value.Field(i), observe)
		}
	}
}

func Closure(direct []string, resolve func(string) []string) []string {
	if resolve == nil {
		resolve = func(string) []string { return nil }
	}
	seen := make(map[string]struct{}, len(direct))
	queue := make([]string, 0, len(direct))
	for _, d := range direct {
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		queue = append(queue, d)
	}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, child := range resolve(current) {
			if child == "" {
				continue
			}
			if _, ok := seen[child]; ok {
				continue
			}
			seen[child] = struct{}{}
			queue = append(queue, child)
		}
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	return out
}
