package nostr

import (
	"strings"
	"testing"
)

func TestParseDisplayAliasAndRootCandidate(t *testing.T) {
	parsed, err := ParseDisplayAlias("bd-a1b2c3d4.12.3")
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Root != "bd-a1b2c3d4" || parsed.Parent() != "bd-a1b2c3d4.12" || len(parsed.Ordinals) != 2 || parsed.Ordinals[0] != 12 {
		t.Fatalf("parsed alias=%#v", parsed)
	}
	for _, value := range []string{"BD-a1b2", "bd-abc", "bd-a1b2.0", "bd-a1b2.01", "bd-a1b2.", "bd-a1b2." + strings.Repeat("1.", DisplayAliasMaxDepth) + "1"} {
		if _, err := ParseDisplayAlias(value); err == nil {
			t.Fatalf("invalid display alias accepted: %q", value)
		}
	}
	first, err := DisplayAliasRootCandidate("BD", "repo", "task", "allocation", 0)
	if err != nil {
		t.Fatal(err)
	}
	repeat, _ := DisplayAliasRootCandidate("bd-", "repo", "task", "allocation", 0)
	next, _ := DisplayAliasRootCandidate("bd-", "repo", "task", "allocation", 1)
	if first != repeat || first == next || !strings.HasPrefix(first, "bd-") || len(first) != len("bd-")+8 {
		t.Fatalf("root candidates first=%q repeat=%q next=%q", first, repeat, next)
	}
}
