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
