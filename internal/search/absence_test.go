package search

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const searchModulePath = "github.com/chebizarro/nostrig"

// Duplicate detection is lexical, and the replacement plan's inventory row
// (test/acceptance/replacement/inventory.json, category duplicate-detection)
// declares semantic/embedding detection as its remaining limit. Until this
// test existed the row rested on a bead alone: nothing executable asserted the
// absence, so the limit could have been quietly closed -- or quietly widened --
// without the ledger noticing. This is that assertion.
//
// It is a fail-if-improved rule, not a prohibition on ever shipping semantic
// detection. If embeddings land deliberately, this test fails, and the fix is
// to retire it together with the inventory row's declared limit in the same
// change. What it forbids is the row continuing to claim "only exact and
// lexical" while the code has moved.
//
// One distinction is load-bearing and deliberately not caught: the lexical
// scorer builds a sparse term-weight *vector* (duplicateWeightedVector), and
// that is classical information retrieval, not a learned embedding. Banning the
// word "vector" would ban the shipped algorithm. The rule targets dense learned
// representations and the libraries and storage that carry them.

// TestDuplicateDetectionRemainsLexicalWithoutEmbeddings pins the four
// independently checkable facts that together mean "no semantic detection".
func TestDuplicateDetectionRemainsLexicalWithoutEmbeddings(t *testing.T) {
	t.Run("ScoringVersionIsLexical", assertScoringVersionIsLexical)
	t.Run("ModuleDependsOnNoEmbeddingLibrary", assertModuleDependsOnNoEmbeddingLibrary)
	t.Run("ScorerReachesNothingButTheStandardLibrary", assertScorerReachesNothingButTheStandardLibrary)
	t.Run("DuplicatePathNamesNoLearnedRepresentation", assertDuplicatePathNamesNoLearnedRepresentation)
	t.Run("EmbeddingColumnsExistOnlyForMemories", assertEmbeddingColumnsExistOnlyForMemories)
	t.Run("IntakeSuggestionSurfaceReachesNothingButTheContractAndTheScorer", assertIntakeSuggestionSurfaceStaysLexical)
}

// The scoring version is the wire-visible identity of the algorithm: it travels
// in every TaskFindDuplicatesResult and binds the pagination cursor's query
// digest. A semantic scorer that reused this string would make two different
// algorithms indistinguishable to every caller and every stored cursor.
func assertScoringVersionIsLexical(t *testing.T) {
	if DuplicateScoringVersion != "lexical-duplicate-v1" {
		t.Fatalf("duplicate scoring version is %q; the inventory row declares lexical-duplicate-v1 as the shipped scorer", DuplicateScoringVersion)
	}
	// The classification vocabulary is part of the same claim. A third
	// classification would be a third detection mode the ledger does not name.
	classifications := map[DuplicateClassification]bool{DuplicateExactTitle: true, DuplicateLexical: true}
	if len(classifications) != 2 || !classifications["exact_title"] || !classifications["lexical"] {
		t.Fatalf("duplicate classifications are %v; the declared modes are exactly exact_title and lexical", classifications)
	}
}

// This codebase ships no models. The most direct way to say so is that no
// embedding, vector-store, or inference dependency is in the module graph at
// all -- direct or indirect.
//
// The fragment list is deliberately conservative: it names libraries whose
// whole purpose is dense representations or their storage, and omits ambiguous
// substrings ("chroma" is also a syntax highlighter, "torch" is also a
// flamegraph tool, "bert" appears in ordinary usernames) rather than risk a
// false positive that would train people to edit this list to make CI green.
func assertModuleDependsOnNoEmbeddingLibrary(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	forbidden := []string{
		"tensorflow", "onnxruntime", "onnx-go", "pytorch", "libtorch",
		"llama.cpp", "go-llama", "ollama", "openai", "huggingface",
		"transformers", "word2vec", "fasttext", "gensim", "langchain",
		"milvus", "qdrant", "pinecone", "weaviate", "chromem", "faiss",
		"hnsw", "usearch", "pgvector", "sqlite-vec", "sqlite-vss",
		"ggml", "gguf", "cohere",
	}
	for _, line := range strings.Split(string(body), "\n") {
		module := moduleRequirePath(line)
		if module == "" {
			continue
		}
		for _, fragment := range forbidden {
			if strings.Contains(module, fragment) {
				t.Fatalf("go.mod requires %q, which names embedding/vector dependency %q: semantic duplicate detection is the inventory row's declared limit", module, fragment)
			}
		}
	}
}

// The scorer itself reaches nothing but the standard library. That is a
// stronger statement than any denylist: a package that cannot import anything
// outside the standard library cannot load a model, call an inference service,
// or reach a vector store, whatever it chooses to name its identifiers.
//
// It is also the mutation surface for this rule -- planting a file in this
// package that imports an embedding library fails here first.
func assertScorerReachesNothingButTheStandardLibrary(t *testing.T) {
	for _, imported := range packageDirectImports(t, filepath.Join("..", "..", "internal", "search")) {
		if strings.HasPrefix(imported, searchModulePath) {
			t.Fatalf("the duplicate scorer imports %q; it is a self-contained pure package and a new layer here is a deliberate decision, not an acquired one", imported)
		}
		if isThirdPartyImport(imported) {
			t.Fatalf("the duplicate scorer imports third-party package %q; the scorer is standard-library-only so that it provably computes no learned representation", imported)
		}
	}
	// The wire-connected read services may reach into the module, but not out
	// of it to a learned-model or vector-store dependency. Both the task-to-task
	// finder and the intake-side suggestion surface are read services over the
	// same scorer, so both are held here.
	for _, service := range []string{"duplicates.go", "intake_duplicates.go"} {
		for _, imported := range fileImports(t, filepath.Join("..", "..", "internal", "indexer", service)) {
			if strings.HasPrefix(imported, searchModulePath) || !isThirdPartyImport(imported) {
				continue
			}
			t.Fatalf("internal/indexer/%s imports third-party package %q; the duplicate read path depends on no external library", service, imported)
		}
	}
}

// Import rules catch a borrowed model. This catches a hand-rolled one: source
// that names a learned representation is either doing semantic detection or
// preparing to, and either way the inventory row's declared limit has moved.
func assertDuplicatePathNamesNoLearnedRepresentation(t *testing.T) {
	// Note the absence of "vector": see the file comment. A sparse term-weight
	// vector is the shipped lexical algorithm.
	forbidden := []string{"embedding", "neural", "transformer", "word2vec", "cosinesimilarity", "inference", "onnx", "tokenizermodel"}
	files := duplicatePathSourceFiles(t)
	if len(files) == 0 {
		t.Fatal("no duplicate-path source files were found; the rule would pass vacuously")
	}
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		lowered := strings.ToLower(string(body))
		for _, fragment := range forbidden {
			if strings.Contains(lowered, fragment) {
				t.Fatalf("%s names %q; semantic detection is the inventory row's declared limit and lexical-duplicate-v1 is the shipped scorer", filepath.ToSlash(path), fragment)
			}
		}
	}
}

// Embedding metadata is not banned outright -- the plan allows it for memories
// as a derived index property that is never canonical truth. What must not
// happen is that allowance spreading to the duplicate path without the ledger
// noticing, so this pins its exact extent in both backends rather than merely
// checking that duplicates lack it.
//
// A new embedding column anywhere else fails here. That is the intent: the fix
// is to decide whether the inventory row's declared limit still holds, not to
// widen this list quietly.
func assertEmbeddingColumnsExistOnlyForMemories(t *testing.T) {
	allowed := map[string]bool{"0004_memories.sql": true}
	backends := []string{
		filepath.Join("..", "..", "internal", "indexstore", "sqlite", "migrations"),
		filepath.Join("..", "..", "internal", "indexstore", "postgres", "migrations"),
	}
	for _, dir := range backends {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		scanned := 0
		carriers := []string{}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
				continue
			}
			scanned++
			body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", entry.Name(), err)
			}
			lowered := strings.ToLower(string(body))
			if strings.Contains(lowered, "embedding") || strings.Contains(lowered, "vector") {
				carriers = append(carriers, entry.Name())
			}
		}
		if scanned == 0 {
			t.Fatalf("no migrations were read from %s; the rule would pass vacuously", filepath.ToSlash(dir))
		}
		sort.Strings(carriers)
		for _, name := range carriers {
			if !allowed[name] {
				t.Fatalf("%s/%s declares an embedding or vector column; the only allowed carrier is the memories migration, and duplicate detection stores no learned representation", filepath.ToSlash(dir), name)
			}
		}
		// The allowance must still be real. If the memories migration stops
		// carrying embedding metadata this rule has drifted into a tautology
		// and should be re-derived rather than left passing.
		if len(carriers) == 0 {
			t.Fatalf("no migration in %s carries embedding metadata; this rule assumed the memories allowance exists and must be re-derived", filepath.ToSlash(dir))
		}
	}
}

// duplicatePathSourceFiles is the wire-connected duplicate path: the scorer
// package and the read services that expose it.
func duplicatePathSourceFiles(t *testing.T) []string {
	t.Helper()
	files := []string{
		filepath.Join("..", "..", "internal", "indexer", "duplicates.go"),
		// The triage-time suggestion surface (nostrig-acwa) is the same scorer
		// read one-sidedly. It is listed here rather than left out because a
		// second detection mode would be just as easy to grow on the intake side
		// as on the task side, and the ledger's declared limit covers both.
		filepath.Join("..", "..", "internal", "indexer", "intake_duplicates.go"),
		filepath.Join("..", "..", "internal", "intake", "duplicates.go"),
	}
	dir := filepath.Join("..", "..", "internal", "search")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files
}

// isThirdPartyImport reports whether an import path leaves the standard
// library. Standard-library paths never have a dot in their first element.
func isThirdPartyImport(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return strings.Contains(first, ".")
}

func moduleRequirePath(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "//") {
		return ""
	}
	trimmed = strings.TrimPrefix(trimmed, "require ")
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return ""
	}
	candidate := fields[0]
	if candidate == "module" || candidate == "go" || candidate == "toolchain" ||
		candidate == "require" || candidate == "(" || candidate == ")" {
		return ""
	}
	if !strings.HasPrefix(fields[1], "v") {
		return ""
	}
	return strings.ToLower(candidate)
}

func packageDirectImports(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, imported := range fileImports(t, filepath.Join(dir, name)) {
			seen[imported] = true
		}
	}
	out := make([]string, 0, len(seen))
	for path := range seen {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func fileImports(t *testing.T, path string) []string {
	t.Helper()
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := make([]string, 0, len(parsed.Imports))
	for _, spec := range parsed.Imports {
		value, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("unquote import in %s: %v", path, err)
		}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// The intake-side suggestion surface must reach the scorer and the protocol
// contract, and nothing else.
//
// This is the mutation surface for the newest way the declared limit could
// move. The intake fold is the one package in this system a relay-direct
// browser client runs, so a model loaded there would ship to every reader --
// and it would arrive by convenience rather than by decision, exactly the way
// the fold's own purity rule describes. Naming the exact allowed layer means a
// new one is a deliberate edit to this list.
func assertIntakeSuggestionSurfaceStaysLexical(t *testing.T) {
	allowed := map[string]bool{
		searchModulePath + "/internal/protocol": true,
		searchModulePath + "/internal/search":   true,
		searchModulePath + "/internal/sentinel": true,
	}
	for _, imported := range packageDirectImports(t, filepath.Join("..", "..", "internal", "intake")) {
		if strings.HasPrefix(imported, searchModulePath) {
			if !allowed[imported] {
				t.Fatalf("internal/intake depends on %q; the duplicate suggestion adapter is allowed the protocol contract and the frozen scorer, and a new layer here is a decision rather than an accident", imported)
			}
			continue
		}
		if isThirdPartyImport(imported) {
			t.Fatalf("internal/intake imports third-party package %q; the triage fold and its duplicate suggestion adapter reach no external library, learned or otherwise", imported)
		}
	}
	// The adapter must be calling the frozen comparison rather than restating
	// it. A suggestion path that stopped naming CompareDuplicateDocuments would
	// be scoring with something else.
	body, err := os.ReadFile(filepath.Join("..", "..", "internal", "intake", "duplicates.go"))
	if err != nil {
		t.Fatalf("read the intake duplicate adapter: %v", err)
	}
	if !strings.Contains(string(body), "search.CompareDuplicateDocuments") {
		t.Fatal("internal/intake/duplicates.go no longer calls search.CompareDuplicateDocuments; the intake surface must reuse the frozen scorer, never restate it")
	}
}
