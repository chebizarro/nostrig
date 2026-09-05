package developmentautomation

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateNamingMagicVectors = flag.Bool("update-naming-magic-vectors", false, "rewrite the local naming and magic-word corpus")

const namingMagicVectorPath = "testdata/v1/naming-magic.json"

type namingMagicCorpus struct {
	Version       string              `json:"version"`
	BranchVectors []branchVector      `json:"branch_vectors"`
	ParseVectors  []parseBranchVector `json:"parse_vectors"`
	References    []TaskReference     `json:"references"`
	MagicVectors  []magicVector       `json:"magic_vectors"`
}

type branchVector struct {
	Name   string          `json:"name"`
	Input  BranchNameInput `json:"input"`
	Output string          `json:"output,omitempty"`
	Error  bool            `json:"error,omitempty"`
}

type parseBranchVector struct {
	Name          string `json:"name"`
	Input         string `json:"input"`
	Valid         bool   `json:"valid"`
	ReferenceSlug string `json:"reference_slug,omitempty"`
	Identity8     string `json:"identity8,omitempty"`
}

type magicVector struct {
	Name       string               `json:"name"`
	Markdown   string               `json:"markdown"`
	Directives []MagicWordDirective `json:"directives"`
}

func namingCorpus(t *testing.T) namingMagicCorpus {
	t.Helper()
	branches := []branchVector{
		{Name: "certified alias and punctuation", Input: BranchNameInput{Repository: "30617:owner:repo", CanonicalTaskID: "task-alpha", Title: "Fix: Parser, please!", CertifiedDisplayAlias: "MANIFEST-123"}},
		{Name: "unicode is a separator", Input: BranchNameInput{Repository: "30617:owner:repo", CanonicalTaskID: "task-unicode", Title: "Café 東京 — résumé"}},
		{Name: "empty title defaults", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task-empty", Title: "…"}},
		{Name: "long title truncates", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task-long", Title: "This title is intentionally repeated until it is much longer than the complete one hundred and twenty byte branch name budget and must truncate safely"}},
		{Name: "length framing left", Input: BranchNameInput{Repository: "ab", CanonicalTaskID: "c", Title: "collision"}},
		{Name: "length framing right", Input: BranchNameInput{Repository: "a", CanonicalTaskID: "bc", Title: "collision"}},
		{Name: "unsafe at brace", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task", Title: "work", CertifiedDisplayAlias: "bad@{alias"}, Error: true},
		{Name: "unsafe backslash", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task", Title: "work", CertifiedDisplayAlias: `bad\alias`}},
		{Name: "unsafe control", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task", Title: "work", CertifiedDisplayAlias: "bad\x01alias"}},
		{Name: "unsafe trailing dot", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task", Title: "work", CertifiedDisplayAlias: "alias."}},
		{Name: "unsafe lock", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task", Title: "work", CertifiedDisplayAlias: "alias.lock"}},
		{Name: "unsafe slash", Input: BranchNameInput{Repository: "repo", CanonicalTaskID: "task", Title: "work", CertifiedDisplayAlias: "alias/name"}},
	}
	for i := range branches {
		name, err := GenerateBranchName(branches[i].Input)
		if branches[i].Error {
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded", branches[i].Name)
			}
			continue
		}
		if err != nil {
			branches[i].Error = true
			continue
		}
		branches[i].Output = name
	}
	parse := []parseBranchVector{
		{Name: "generated", Input: branches[0].Output, Valid: true},
		{Name: "empty segment", Input: "manifest//work-0123abcd"},
		{Name: "dot segment", Input: "manifest/./work-0123abcd"},
		{Name: "dot dot", Input: "manifest/ref-../work-0123abcd"},
		{Name: "consecutive slash", Input: "manifest/ref//work-0123abcd"},
		{Name: "uppercase hash", Input: "manifest/ref-work-0123ABCd"},
		{Name: "missing title", Input: "manifest/ref-0123abcd"},
		{Name: "wrong prefix", Input: "feature/ref-work-0123abcd"},
	}
	for i := range parse {
		got, err := ParseGeneratedBranch(parse[i].Input)
		if !parse[i].Valid {
			if err == nil {
				t.Fatalf("parse vector %s unexpectedly succeeded", parse[i].Name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parse vector %s: %v", parse[i].Name, err)
		}
		parse[i].ReferenceSlug, parse[i].Identity8 = got.ReferenceSlug, got.Identity8
	}
	references := []TaskReference{
		{CanonicalTaskID: "task-alpha", CertifiedAlias: "MANIFEST-123", GenericAliases: []string{"legacy-1", "offline-a1b2c3d4"}},
		{CanonicalTaskID: "task-beta", CertifiedAlias: "TEAM-9", GenericAliases: []string{"imported-9"}},
	}
	magic := []magicVector{
		{Name: "real line excludes quoted and code examples", Markdown: "> Fixes MANIFEST-123\n\n```md\nFixes MANIFEST-123\n```\n`Fixes MANIFEST-123`\nFixes MANIFEST-123", Directives: []MagicWordDirective{{Verb: MagicFixes, Reference: "MANIFEST-123", CanonicalTaskID: "task-alpha", ReferenceKind: ReferenceCertified}}},
		{Name: "mixed case alias and comma list", Markdown: "cLoSeS: manifest-123, TEAM-9.", Directives: []MagicWordDirective{{Verb: MagicCloses, Reference: "manifest-123", CanonicalTaskID: "task-alpha", ReferenceKind: ReferenceCertified}, {Verb: MagicCloses, Reference: "TEAM-9", CanonicalTaskID: "task-beta", ReferenceKind: ReferenceCertified}}},
		{Name: "canonical exact", Markdown: "Resolves task-alpha\nResolves TASK-ALPHA", Directives: []MagicWordDirective{{Verb: MagicResolves, Reference: "task-alpha", CanonicalTaskID: "task-alpha", ReferenceKind: ReferenceCanonical}}},
		{Name: "duplicates collapse", Markdown: "Fixes MANIFEST-123, manifest-123\nCloses task-alpha", Directives: []MagicWordDirective{{Verb: MagicFixes, Reference: "MANIFEST-123", CanonicalTaskID: "task-alpha", ReferenceKind: ReferenceCertified}}},
		{Name: "generic aliases refused", Markdown: "Fixes legacy-1\nFixes offline-a1b2c3d4\nFixes imported-9", Directives: []MagicWordDirective{}},
		{Name: "invalid reference invalidates line", Markdown: "Fixes MANIFEST-123, unknown\nFixes TEAM-9", Directives: []MagicWordDirective{{Verb: MagicFixes, Reference: "TEAM-9", CanonicalTaskID: "task-beta", ReferenceKind: ReferenceCertified}}},
		{Name: "malformed markdown", Markdown: "FixesMANIFEST-123\nFixes:MANIFEST-123\nFixes  MANIFEST-123\nFixes:  MANIFEST-123\nFixes MANIFEST-123 trailing\nFixes MANIFEST-123,TEAM-9\n- Fixes MANIFEST-123\nFixes `MANIFEST-123`", Directives: []MagicWordDirective{}},
		{Name: "tilde fence", Markdown: "~~~\nFixes TEAM-9\n~~~\nResolves TEAM-9.", Directives: []MagicWordDirective{{Verb: MagicResolves, Reference: "TEAM-9", CanonicalTaskID: "task-beta", ReferenceKind: ReferenceCertified}}},
	}
	return namingMagicCorpus{Version: "v1", BranchVectors: branches, ParseVectors: parse, References: references, MagicVectors: magic}
}

func TestNamingMagicCorpus(t *testing.T) {
	corpus := namingCorpus(t)
	for _, vector := range corpus.BranchVectors {
		got, err := GenerateBranchName(vector.Input)
		if vector.Error {
			if err == nil {
				t.Errorf("%s: expected error, got %q", vector.Name, got)
			}
			continue
		}
		if err != nil || got != vector.Output {
			t.Errorf("%s: got %q, %v; want %q", vector.Name, got, err, vector.Output)
		}
		if len([]byte(got)) > maxBranchNameBytes {
			t.Errorf("%s: %d bytes", vector.Name, len([]byte(got)))
		}
	}
	if corpus.BranchVectors[4].Output == corpus.BranchVectors[5].Output {
		t.Error("length framing did not distinguish concatenation collision")
	}
	for _, vector := range corpus.MagicVectors {
		got := ParseMagicWords(vector.Markdown, corpus.References)
		if !equalJSON(got, vector.Directives) {
			t.Errorf("%s: got %#v, want %#v", vector.Name, got, vector.Directives)
		}
	}
	body, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	if *updateNamingMagicVectors {
		if err := os.MkdirAll(filepath.Dir(namingMagicVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(namingMagicVectorPath, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	golden, err := os.ReadFile(namingMagicVectorPath)
	if err != nil {
		t.Fatalf("read corpus: %v; run go test ./internal/developmentautomation -update-naming-magic-vectors", err)
	}
	if !bytes.Equal(golden, body) {
		t.Fatal("naming/magic corpus changed; run go test ./internal/developmentautomation -update-naming-magic-vectors locally")
	}
}

func equalJSON(left, right any) bool {
	a, _ := json.Marshal(left)
	b, _ := json.Marshal(right)
	return bytes.Equal(a, b)
}
