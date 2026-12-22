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
		{"unicode_escaped_upper_underscore", `{"is\u005Fsecret":true}`, true},
		{"unicode_escaped_capital_s", `{"is\u0053ecret":true}`, true},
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

func TestMayContainSecretMarkerBytesPrefilter(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"plain_json", `{"cmd":"echo hello"}`, false},
		{"go_html_escapes", `{"cmd":"a \u0026\u0026 b \u003e out \u003c in"}`, false},
		{"ansi_and_cyrillic_escapes", `{"out":"\u001b[31m\u043f\u0440\u0438\u0432\u0435\u0442"}`, false},
		{"truncated_escape", `{"a":"\u006"}`, false},
		{"plain_camel", `{"isSecret":true}`, true},
		{"plain_snake", `{"is_secret":true}`, true},
		{"escaped_i", `{"\u0069sSecret":true}`, true},
		{"escaped_S", `{"is\u0053ecret":true}`, true},
		{"escaped_underscore_lower", `{"is\u005fsecret":true}`, true},
		{"escaped_underscore_upper", `{"is\u005Fsecret":true}`, true},
		{"escaped_e", `{"isS\u0065cret":true}`, true},
		{"escaped_c", `{"isSe\u0063ret":true}`, true},
		{"escaped_r", `{"isSec\u0072et":true}`, true},
		{"escaped_s", `{"i\u0073Secret":true}`, true},
		{"escaped_t", `{"isSecre\u0074":true}`, true},
		{"nested_double_escaped", `{"rawArguments":"{\"\\u0069sSecret\":true}"}`, true},
		{"nested_outer_escaped_backslash", `{"rawArguments":"{\"\u005cu0069sSecret\":true}"}`, true},
		{"nested_outer_escaped_u", `{"rawArguments":"{\"\\\u00750069sSecret\":true}"}`, true},
		{"nested_outer_escaped_hex_digit", `{"rawArguments":"{\"\\u\u0030069sSecret\":true}"}`, true},
		{"html_escape_followed_by_marker_escape", `{"a":"\u0026","b":"\u0069sSecret"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := MayContainSecretMarkerBytes([]byte(tc.raw)); got != tc.want {
				t.Fatalf("MayContainSecretMarkerBytes(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
