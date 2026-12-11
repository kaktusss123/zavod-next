package agy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestBlockTextFormatsACPDiffAsCompactUnifiedPatch(t *testing.T) {
	oldLines := []string{
		"line 1",
		"line 2",
		"line 3",
		"line 4",
		"line 5",
		"line 6",
		"line 7",
		"old target",
		"line 9",
		"line 10",
		"line 11",
		"line 12",
	}
	newLines := []string{
		"line 1",
		"line 2",
		"line 3",
		"line 4",
		"line 5",
		"line 6",
		"line 7",
		"new target",
		"added line",
		"line 9",
		"line 10",
		"line 11",
		"line 12",
	}
	content, err := json.Marshal([]map[string]any{{
		"type":    "diff",
		"path":    "/repo/web/src/App.svelte",
		"oldText": strings.Join(oldLines, "\n") + "\n",
		"newText": strings.Join(newLines, "\n") + "\n",
	}})
	if err != nil {
		t.Fatalf("marshal content: %v", err)
	}

	got := blockText(content)
	if !strings.Contains(got, "--- a//repo/web/src/App.svelte") || !strings.Contains(got, "+++ b//repo/web/src/App.svelte") {
		t.Fatalf("missing unified diff header:\n%s", got)
	}
	if !strings.Contains(got, "@@ -5,7 +5,8 @@") {
		t.Fatalf("unexpected hunk header:\n%s", got)
	}
	if !strings.Contains(got, "-old target\n+new target\n+added line") {
		t.Fatalf("missing changed lines:\n%s", got)
	}
	// Unchanged far-away lines must be omitted from the compact context window.
	if strings.Contains(got, "line 1\n") || strings.Contains(got, "line 12") {
		t.Fatalf("far unchanged lines should be trimmed:\n%s", got)
	}
}

func TestToolCategoryClassifiesPlanTools(t *testing.T) {
	for _, name := range []string{"update_steps", "update_plan", "todo_write", "todowrite"} {
		if got := toolCategory(name, ""); got != domain.ToolCallCategoryPlan {
			t.Fatalf("toolCategory(%q) = %q, want %q", name, got, domain.ToolCallCategoryPlan)
		}
	}
}

func TestNoOpDiffDoesNotLeakRawJSONIntoOutput(t *testing.T) {
	content, err := json.Marshal([]map[string]any{{
		"type":    "diff",
		"path":    "/repo/a.txt",
		"oldText": "same\r\n",
		"newText": "same\n",
	}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var snap toolSnapshot
	snap.apply(toolUpdate{
		ID:     "tc-noop",
		Name:   "edit_file",
		Status: "completed",
	}, content)
	if snap.payload.Output != "" {
		t.Fatalf("expected empty output on CRLF-only no-op diff, got %q", snap.payload.Output)
	}
}

func TestHugeRewriteDiffTruncatesWithOmissionNoticeAndAccurateCounts(t *testing.T) {
	oldLines := make([]string, 700)
	newLines := make([]string, 700)
	for i := range oldLines {
		oldLines[i] = "old line"
		newLines[i] = "new line"
	}
	oldText := "header 1\nheader 2\n" + strings.Join(oldLines, "\n") + "\nfooter 1\nfooter 2\n"
	newText := "header 1\nheader 2\n" + strings.Join(newLines, "\n") + "\nfooter 1\nfooter 2\n"

	patch, truncated := formatCompactUnifiedDiff("/repo/big.go", oldText, newText)
	if !truncated {
		t.Fatalf("expected truncated=true for 700x700 rewrite")
	}
	if !strings.Contains(patch, "@@ -1,702 +1,702 @@") {
		t.Fatalf("expected accurate hunk header for full changed span, got:\n%s", patch)
	}
	if !strings.Contains(patch, "removed lines omitted") || !strings.Contains(patch, "added lines omitted") {
		t.Fatalf("expected omission notices in truncated rewrite diff, got:\n%s", patch)
	}
	if strings.Contains(patch, "footer 1") {
		t.Fatalf("truncated rewrite diff must not glue non-adjacent trailing suffix lines:\n%s", patch)
	}
}
