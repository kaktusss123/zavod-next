package transport

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// defaultAllowedEnvExact lists baseline OS/runtime environment variables
// required for CLI tools to function without leaking unrelated host secrets.
var defaultAllowedEnvExact = map[string]struct{}{
	"PATH":                {},
	"HOME":                {},
	"USER":                {},
	"LOGNAME":             {},
	"SHELL":               {},
	"TERM":                {},
	"COLORTERM":           {},
	"NO_COLOR":            {},
	"LANG":                {},
	"TZ":                  {},
	"TMPDIR":              {},
	"TMP":                 {},
	"TEMP":                {},
	"SSL_CERT_FILE":       {},
	"SSL_CERT_DIR":        {},
	"NODE_EXTRA_CA_CERTS": {},
	"REQUESTS_CA_BUNDLE":  {},
	"CURL_CA_BUNDLE":      {},
	"HTTP_PROXY":          {},
	"HTTPS_PROXY":         {},
	"ALL_PROXY":           {},
	"NO_PROXY":            {},
	"http_proxy":          {},
	"https_proxy":         {},
	"all_proxy":           {},
	"no_proxy":            {},
	"EDITOR":              {},
	"VISUAL":              {},
}

// defaultAllowedEnvPrefixes lists safe OS environment prefixes.
var defaultAllowedEnvPrefixes = []string{
	"LC_",
	"XDG_",
}

// deniedEnvPrefixes lists sensitive variable prefixes that are always scrubbed
// from the inherited environment unless explicitly passed via extra.
var deniedEnvPrefixes = []string{
	"ZAVOD_",
	"AWS_",
	"AZURE_",
	"GCP_",
	"GOOGLE_APPLICATION_CREDENTIALS",
	"GITHUB_",
	"GH_",
	"GITLAB_",
	"NPM_",
	"PYPI_",
	"DOCKER_",
	"KUBE",
	"STRIPE_",
	"SLACK_",
	"TELEGRAM_",
	"DISCORD_",
	"DATABASE_",
	"POSTGRES_",
	"MYSQL_",
	"REDIS_",
	"SECRET_",
}

// deniedEnvSuffixes lists sensitive variable suffixes scrubbed from inherited env.
var deniedEnvSuffixes = []string{
	"_SECRET",
	"_PASSWORD",
	"_PASSWD",
	"_PRIVATE_KEY",
	"_ACCESS_KEY",
	"_SESSION_TOKEN",
}

// ScrubEnv filters base ("KEY=VAL") to keep safe runtime variables and any keys
// matching allowedPrefixes (unless denied), then applies extra overrides.
// Explicit entries in extra always win.
func ScrubEnv(base []string, allowedPrefixes []string, extra map[string]string) []string {
	merged := make(map[string]string, len(defaultAllowedEnvExact)+len(extra))

	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		if isDeniedEnvKey(k) {
			continue
		}
		if isAllowedEnvKey(k, allowedPrefixes) {
			merged[k] = v
		}
	}

	for k, v := range extra {
		if k == "" {
			continue
		}
		merged[k] = v
	}

	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func isDeniedEnvKey(key string) bool {
	upper := strings.ToUpper(key)
	for _, prefix := range deniedEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	for _, suffix := range deniedEnvSuffixes {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	return false
}

func isAllowedEnvKey(key string, extraPrefixes []string) bool {
	if _, ok := defaultAllowedEnvExact[key]; ok {
		return true
	}
	for _, prefix := range defaultAllowedEnvPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	for _, prefix := range extraPrefixes {
		if prefix != "" && strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// ResolveLaunch applies an optional HarnessLaunchSpec on top of a driver's
// default binary, protocol arguments, and base extra environment.
func ResolveLaunch(
	defaultBinary string,
	baseArgs []string,
	baseExtraEnv map[string]string,
	spec domain.HarnessLaunchSpec,
) (binary string, args []string, extraEnv map[string]string) {
	if len(spec.Command) > 0 {
		binary = spec.Command[0]
		args = make([]string, 0, len(spec.Command)-1+len(baseArgs))
		args = append(args, spec.Command[1:]...)
		args = append(args, baseArgs...)
	} else {
		binary = defaultBinary
		args = slices.Clone(baseArgs)
	}
	if len(baseExtraEnv) > 0 || len(spec.Env) > 0 {
		extraEnv = make(map[string]string, len(baseExtraEnv)+len(spec.Env))
		maps.Copy(extraEnv, baseExtraEnv)
		maps.Copy(extraEnv, spec.Env)
	}
	return binary, args, extraEnv
}
