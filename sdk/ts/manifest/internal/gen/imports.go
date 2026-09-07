package gen

import (
	"path"
	"path/filepath"
	"strings"
)

// The tiny import reader the coupling rule uses.
//
// It is deliberately not a TypeScript parser. The rule it enforces is textual --
// "no module specifier resolves outside this package" -- and a real parser would
// be a dependency this repository does not need for a question this shallow. It
// reads `import ... from '<specifier>'`, `export ... from '<specifier>'`, and
// dynamic `import('<specifier>')`, which is every form the SDK uses.

func splitLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

// importSpecifier returns the module specifier one line imports from, if any.
func importSpecifier(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	// A line that merely mentions the word in prose is not an import. The forms
	// below all place the specifier in the first quoted run after a `from` or an
	// `import(`.
	switch {
	case strings.HasPrefix(trimmed, "import "), strings.HasPrefix(trimmed, "export "):
	case strings.Contains(trimmed, "import("):
	default:
		return "", false
	}
	for _, quote := range []byte{'\'', '"'} {
		start := strings.IndexByte(trimmed, quote)
		if start < 0 {
			continue
		}
		end := strings.IndexByte(trimmed[start+1:], quote)
		if end < 0 {
			continue
		}
		return trimmed[start+1 : start+1+end], true
	}
	return "", false
}

// escapesPackage reports whether a relative specifier resolves above the
// package root. A bare specifier is a node dependency and is not this rule's
// business: those are declared in package.json and reviewed there.
func escapesPackage(fromRel, specifier string) bool {
	if !strings.HasPrefix(specifier, ".") {
		return false
	}
	joined := path.Join(path.Dir(filepath.ToSlash(fromRel)), specifier)
	return strings.HasPrefix(joined, "..")
}
