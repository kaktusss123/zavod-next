package quota

import (
	"sort"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func SortWindows(windows []domain.QuotaWindow) {
	rank := func(kind domain.QuotaWindowKind) int {
		switch kind {
		case domain.QuotaWindowKind5h:
			return 0
		case domain.QuotaWindowKindWeekly:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(windows, func(i, j int) bool {
		return rank(windows[i].Kind) < rank(windows[j].Kind)
	})
}

func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimSpace(s[:i]) + "…"
		}
		count++
	}
	return s
}

func SafeLabel(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 48 || strings.ContainsAny(v, "@\r\n") {
		return ""
	}
	return v
}

func SafeAccountID(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 128 || strings.ContainsAny(v, "@ \t\r\n") {
		return ""
	}
	return v
}
