package engine

import (
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSelectedReplies(t *testing.T) {
	versions := []domain.ScheduleVersion{{ID: "first"}, {ID: "second"}, {ID: "third"}}
	for _, answer := range []string{"", "null", "[0]", "[-1]", "[4]", "[1,1]", "[2,1]", "[1.2]", "[1] yes", `["first"]`} {
		if _, ok := selectedReplies(answer, versions); ok {
			t.Errorf("accepted invalid selection %q", answer)
		}
	}
	if got, ok := selectedReplies("[]", versions); !ok || len(got) != 0 {
		t.Fatal("explicit empty selection should suppress the notification")
	}
	if got, ok := selectedReplies("[1, 3]", versions); !ok || len(got) != 2 || got[0].ID != "first" || got[1].ID != "third" {
		t.Fatalf("selected %v", got)
	}
}
