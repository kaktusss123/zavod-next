package domain

import "testing"

func TestHasSecretMarkerJSON(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"empty", "", false},
		{"whitespace", "  \n\t ", false},
		{"malformed", `{"isSecret":true`, false},
		{"trailing_garbage", `{"isSecret":true} trailing`, false},
		{"plain_text_not_json", `grep isSecret file.go`, false},
		{"json_string_literal", `"isSecret"`, false},
		{"false_bool", `{"isSecret":false,"is_secret":false}`, false},
		{"string_true_ignored", `{"isSecret":"true","is_secret":1}`, false},
		{"object_camel", `{"a":{"isSecret":true}}`, true},
		{"array_snake", `[{"items":[{"is_secret":true}]}]`, true},
		{"unicode_escaped_key", `{"\u0069sSecret":true}`, true},
		{"large_sibling_number", `{"big":1e400,"nested":{"isSecret":true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := HasSecretMarkerJSON([]byte(tc.raw)); got != tc.want {
				t.Fatalf("HasSecretMarkerJSON(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
