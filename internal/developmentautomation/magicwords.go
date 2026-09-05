package developmentautomation

import "strings"

// MagicVerb is the closed lifecycle verb set recognized in PR Markdown.
type MagicVerb string

const (
	MagicFixes    MagicVerb = "fixes"
	MagicCloses   MagicVerb = "closes"
	MagicResolves MagicVerb = "resolves"
)

// MagicWordDirective is one lifecycle-safe directive resolved to canonical identity.
type MagicWordDirective struct {
	Verb            MagicVerb     `json:"verb"`
	Reference       string        `json:"reference"`
	CanonicalTaskID string        `json:"canonical_task_id"`
	ReferenceKind   ReferenceKind `json:"reference_kind"`
}

// ParseMagicWords recognizes complete, unquoted Markdown lines outside code and
// resolves only exact canonical IDs or coordinator-certified display aliases.
func ParseMagicWords(markdown string, references []TaskReference) []MagicWordDirective {
	catalog := newReferenceCatalog(references)
	directives := make([]MagicWordDirective, 0)
	seen := make(map[string]struct{})
	var fence byte
	var fenceLength int
	for _, raw := range strings.Split(markdown, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if marker, length, ok := markdownFence(line); ok {
			if fence == 0 {
				fence, fenceLength = marker, length
			} else if marker == fence && length >= fenceLength && fenceCloser(line, marker, length) {
				fence, fenceLength = 0, 0
			}
			continue
		}
		if fence != 0 || markdownQuote(line) || strings.ContainsRune(line, '`') {
			continue
		}
		verb, values, ok := parseDirectiveLine(trimMarkdownLine(line))
		if !ok {
			continue
		}
		resolved := make([]ResolvedReference, 0, len(values))
		valid := true
		for _, value := range values {
			match, found := catalog.resolve(value)
			if !found {
				valid = false
				break
			}
			resolved = append(resolved, match)
		}
		if !valid {
			continue
		}
		for _, match := range resolved {
			if _, duplicate := seen[match.CanonicalTaskID]; duplicate {
				continue
			}
			seen[match.CanonicalTaskID] = struct{}{}
			directives = append(directives, MagicWordDirective{Verb: verb, Reference: match.Reference, CanonicalTaskID: match.CanonicalTaskID, ReferenceKind: match.Kind})
		}
	}
	return directives
}

type rawMagicWordDirective struct {
	Verb      MagicVerb
	Reference string
}

func parseMagicWordReferences(markdown string) []rawMagicWordDirective {
	out := []rawMagicWordDirective{}
	var fence byte
	var fenceLength int
	for _, raw := range strings.Split(markdown, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if marker, length, ok := markdownFence(line); ok {
			if fence == 0 {
				fence, fenceLength = marker, length
			} else if marker == fence && length >= fenceLength && fenceCloser(line, marker, length) {
				fence, fenceLength = 0, 0
			}
			continue
		}
		if fence != 0 || markdownQuote(line) || strings.ContainsRune(line, '`') {
			continue
		}
		verb, references, ok := parseDirectiveLine(trimMarkdownLine(line))
		if !ok {
			continue
		}
		for _, reference := range references {
			out = append(out, rawMagicWordDirective{Verb: verb, Reference: reference})
		}
	}
	return out
}

func parseDirectiveLine(line string) (MagicVerb, []string, bool) {
	if line == "" {
		return "", nil, false
	}
	separator := strings.IndexAny(line, " :")
	if separator <= 0 {
		return "", nil, false
	}
	var verb MagicVerb
	switch {
	case equalASCIIFold(line[:separator], "Fixes"):
		verb = MagicFixes
	case equalASCIIFold(line[:separator], "Closes"):
		verb = MagicCloses
	case equalASCIIFold(line[:separator], "Resolves"):
		verb = MagicResolves
	default:
		return "", nil, false
	}
	position := separator
	if line[position] == ':' {
		position++
	}
	if position >= len(line) || line[position] != ' ' {
		return "", nil, false
	}
	position++
	if position >= len(line) || line[position] == ' ' {
		return "", nil, false
	}
	body := line[position:]
	if strings.HasSuffix(body, ".") {
		body = strings.TrimSuffix(body, ".")
	}
	if body == "" {
		return "", nil, false
	}
	parts := strings.Split(body, ", ")
	for _, part := range parts {
		if part == "" || strings.TrimSpace(part) != part || strings.ContainsAny(part, ", \t\r\n") {
			return "", nil, false
		}
		for _, r := range part {
			if r < 0x20 || r == 0x7f {
				return "", nil, false
			}
		}
	}
	return verb, parts, true
}

func markdownQuote(line string) bool {
	spaces := 0
	for spaces < len(line) && spaces < 4 && line[spaces] == ' ' {
		spaces++
	}
	return spaces <= 3 && spaces < len(line) && line[spaces] == '>'
}

func markdownFence(line string) (byte, int, bool) {
	spaces := 0
	for spaces < len(line) && spaces < 4 && line[spaces] == ' ' {
		spaces++
	}
	if spaces > 3 || spaces >= len(line) || (line[spaces] != '`' && line[spaces] != '~') {
		return 0, 0, false
	}
	marker := line[spaces]
	position := spaces
	for position < len(line) && line[position] == marker {
		position++
	}
	length := position - spaces
	return marker, length, length >= 3
}

func fenceCloser(line string, marker byte, length int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(trimmed) < length {
		return false
	}
	for i := 0; i < length; i++ {
		if trimmed[i] != marker {
			return false
		}
	}
	return strings.TrimSpace(trimmed[length:]) == ""
}
