package hygiene

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestLintAppliesFrozenTypeSpecificTemplateRules(t *testing.T) {
	deleted := int64(5)
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a-complete-bug", IssueType: "bug", Status: "open",
			Description: "## Reproduction\nrun it twice\n\n## Expected Behavior\nit works\n"}},
		fixtureTask{State: protocol.TaskStateV3{ID: "b-missing-section", IssueType: "Bug", Status: "open",
			Description: "## Reproduction\nrun it twice\n"}},
		fixtureTask{State: protocol.TaskStateV3{ID: "c-empty-section", IssueType: "bug", Status: "open",
			Description: "## Reproduction\n\n   \n## Expected Behavior\nit works\n"}},
		fixtureTask{State: protocol.TaskStateV3{ID: "d-missing-description", IssueType: "task", Status: "open",
			Description: "   \n\t\n"}},
		fixtureTask{State: protocol.TaskStateV3{ID: "e-unknown-type", IssueType: "widget", Status: "open",
			Description: "## Anything\nbody"}},
		fixtureTask{State: protocol.TaskStateV3{ID: "f-empty-type", Status: "open", Description: "## Problem\nbody"}},
		// Only ATX level-2 headings satisfy a section: setext and level-3
		// headings must not.
		fixtureTask{State: protocol.TaskStateV3{ID: "g-wrong-heading-level", IssueType: "chore", Status: "open",
			Description: "### Acceptance Criteria\ndone when green\n"}},
		// Case folding, collapsed whitespace, and a closing hash sequence.
		fixtureTask{State: protocol.TaskStateV3{ID: "h-folded-heading", IssueType: "decision", Status: "open",
			Description: "##   cONTEXT   ###\nwhy\n\n## Decision\nchosen\n"}},
		// A closed task is still linted; its record must stay usable.
		fixtureTask{State: protocol.TaskStateV3{ID: "i-closed", IssueType: "epic", StatusCategory: protocol.StatusCompleted,
			Status: "closed", Description: "## Outcome\nshipped\n"}},
		// Deleted projections are administrative state and are never linted.
		fixtureTask{State: protocol.TaskStateV3{ID: "j-deleted", IssueType: "spike", Status: "open", DeletedAt: &deleted}},
	)

	report, err := Service{Store: store}.Lint(context.Background(), LintRequest{Repository: fakeRepository})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportFail || report.RuleSetVersion != LintRuleSetVersion || report.EvaluatedTasks != 9 {
		t.Fatalf("report status=%s version=%s evaluated=%d", report.Status, report.RuleSetVersion, report.EvaluatedTasks)
	}
	want := []struct {
		taskID, code, section string
		severity              Severity
	}{
		{"b-missing-section", LintMissingSection, "Expected Behavior", SeverityError},
		{"c-empty-section", LintEmptySection, "Reproduction", SeverityError},
		{"d-missing-description", LintMissingDescription, "", SeverityError},
		{"e-unknown-type", LintUnknownIssueType, "", SeverityWarning},
		{"f-empty-type", LintUnknownIssueType, "", SeverityWarning},
		{"g-wrong-heading-level", LintMissingSection, "Acceptance Criteria", SeverityError},
		{"i-closed", LintMissingSection, "Scope", SeverityError},
	}
	if len(report.Findings) != len(want) {
		t.Fatalf("findings=%#v", report.Findings)
	}
	for index, expected := range want {
		got := report.Findings[index]
		if got.TaskID != expected.taskID || got.Code != expected.code || got.Section != expected.section || got.Severity != expected.severity {
			t.Fatalf("finding %d = %#v, want %#v", index, got, expected)
		}
		if got.Remediation != RemediationCompleteDescriptionTemplate {
			t.Fatalf("finding %d remediation = %s", index, got.Remediation)
		}
	}
}

func TestLintEmitsOneMissingDescriptionInsteadOfEverySection(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", IssueType: "bug", Status: "open", Description: ""}},
	)
	report, err := Service{Store: store}.Lint(context.Background(), LintRequest{Repository: fakeRepository})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Code != LintMissingDescription {
		t.Fatalf("findings=%#v", report.Findings)
	}
	if !strings.Contains(report.Findings[0].Message, "Reproduction") {
		t.Fatalf("missing-description message must name the template: %q", report.Findings[0].Message)
	}
}

func TestLintWarningsAloneYieldWarnAndCleanTemplatesPass(t *testing.T) {
	warnOnly := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", IssueType: "custom", Status: "open", Description: "body"}},
	)
	report, err := Service{Store: warnOnly}.Lint(context.Background(), LintRequest{Repository: fakeRepository})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportWarn {
		t.Fatalf("warn-only status = %s", report.Status)
	}
	clean := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", IssueType: "story", Status: "open",
			Description: "## Problem\nusers cannot log in\n\n## Acceptance Criteria\nlogin succeeds\n"}},
	)
	passing, err := Service{Store: clean}.Lint(context.Background(), LintRequest{Repository: fakeRepository})
	if err != nil {
		t.Fatal(err)
	}
	if passing.Status != ReportPass || len(passing.Findings) != 0 {
		t.Fatalf("clean report=%#v", passing)
	}
}

func TestLintNeverPassesOnIncompleteEvidence(t *testing.T) {
	store := newFakeStore(t,
		fixtureTask{State: protocol.TaskStateV3{ID: "a", IssueType: "task", Status: "open",
			Description: "## Acceptance Criteria\ndone\n"}},
	)
	store.coverage = nil
	report, err := Service{Store: store}.Lint(context.Background(), LintRequest{Repository: fakeRepository})
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != ReportIncomplete || len(report.Findings) != 0 {
		t.Fatalf("incomplete lint report=%#v", report)
	}
}

func TestScanMarkdownSectionsIgnoresFencedAndNonATXHeadings(t *testing.T) {
	description := strings.Join([]string{
		"## Reproduction",
		"```",
		"## Expected Behavior",
		"fenced text is content, not a heading",
		"```",
		"~~~text",
		"## Scope",
		"~~~",
		"#NotAHeading",
		"    ## IndentedCodeBlockHeading",
		"## Outcome",
		"",
		"   ",
		"# Top Level Heading",
		"content after a level-1 heading belongs to no section",
	}, "\n")
	sections := scanMarkdownSections(description)
	if populated, present := sections[foldHeading("Reproduction")]; !present || !populated {
		t.Fatalf("Reproduction present=%v populated=%v", present, populated)
	}
	for _, absent := range []string{"Expected Behavior", "Scope", "NotAHeading", "IndentedCodeBlockHeading"} {
		if _, present := sections[foldHeading(absent)]; present {
			t.Fatalf("fenced or non-ATX heading %q was accepted", absent)
		}
	}
	if populated, present := sections[foldHeading("Outcome")]; !present || populated {
		t.Fatalf("Outcome present=%v populated=%v, want present and empty", present, populated)
	}
}

func TestScanMarkdownSectionsRejectsInvalidBacktickFenceOpeners(t *testing.T) {
	// A backtick info string may not contain a backtick, so this line is
	// ordinary text and must not swallow the heading beneath it.
	description := strings.Join([]string{
		"```bad`info",
		"## Acceptance Criteria",
		"done when green",
	}, "\n")
	sections := scanMarkdownSections(description)
	if populated, present := sections[foldHeading("Acceptance Criteria")]; !present || !populated {
		t.Fatalf("invalid backtick fence suppressed a heading: present=%v populated=%v", present, populated)
	}
	// A tilde fence may carry any info string, including backticks.
	tilde := strings.Join([]string{"~~~any`info", "## Acceptance Criteria", "~~~"}, "\n")
	if _, present := scanMarkdownSections(tilde)[foldHeading("Acceptance Criteria")]; present {
		t.Fatal("a heading inside a tilde fence was accepted")
	}
}

func TestFoldHeadingNormalizesCaseWhitespaceAndClosingHashes(t *testing.T) {
	for _, testCase := range []struct{ input, want string }{
		{"Expected Behavior", "expected behavior"},
		{"  eXPECTED   behaviour ", "expected behaviour"},
		{"Context ###", "context"},
		{"C#", "c#"},
		{"Exit  Criteria  ##", "exit criteria"},
	} {
		if got := foldHeading(testCase.input); got != testCase.want {
			t.Fatalf("foldHeading(%q) = %q, want %q", testCase.input, got, testCase.want)
		}
	}
}
