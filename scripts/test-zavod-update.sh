#!/usr/bin/env bash
set -euo pipefail

updater="$(cd -- "$(dirname -- "$0")" && pwd)/zavod-update.sh"
test_root="$(mktemp -d)"
http_pid=
cleanup() {
    if [[ -n "$http_pid" ]]; then
        kill "$http_pid"
        wait "$http_pid" 2>/dev/null || true
    fi
    rm -rf -- "$test_root"
}
trap cleanup EXIT

mkdir -p "$test_root/commands" "$test_root/release" "$test_root/install"
export FIXTURE_ROOT="$test_root"
export PATH="$test_root/commands:$PATH"
old_commit="$(printf '1%.0s' {1..40})"
new_commit="$(printf '2%.0s' {1..40})"
export ZAVOD_BIN="$test_root/install/zavod-next"
unset ZAVOD_REPO ZAVOD_RELEASE_TAG ZAVOD_HEALTH_URL ZAVOD_SERVICE ZAVOD_HEALTH_TIMEOUT

cat > "$test_root/commands/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2 $3" == "release download edge" ]]
shift 3
while (( $# )); do
    case "$1" in
        -R) [[ "$2" == "kaktusss123/zavod-next" ]] ;;
        -D) target="$2" ;;
        -p) assets+=("$2") ;;
        *) exit 2 ;;
    esac
    shift 2
done
for asset in "${assets[@]}"; do
    printf '%s\n' "$asset" >> "$FIXTURE_ROOT/downloads"
    cp -- "$FIXTURE_ROOT/release/$asset" "$target/"
done
EOF
cat > "$test_root/commands/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == --user && "$3" == -- && "$4" == zavod-next.service ]]
case "$2" in
    is-active) echo active ;;
    reset-failed) ;;
    restart)
        commit="$("$ZAVOD_BIN" version --json | jq -er .commit)"
        printf '%s\n' "$commit" >> "$FIXTURE_ROOT/restarts"
        if [[ "$commit" == "${FIXTURE_UNHEALTHY:-}" ]]; then
            exit 0
        fi
        jq -n --arg commit "$commit" '{ok:true, commit:$commit, activeSessions:0}' > "$FIXTURE_ROOT/health.new"
        mv -- "$FIXTURE_ROOT/health.new" "$FIXTURE_ROOT/health.json"
        ;;
    *) exit 2 ;;
esac
EOF
chmod +x "$test_root/commands/gh" "$test_root/commands/systemctl"

python3 - "$test_root" <<'PY' &
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

root = Path(sys.argv[1])


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/api/health":
            self.send_error(404)
            return
        data = (root / "health.json").read_bytes()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *_):
        pass


with HTTPServer(("127.0.0.1", 0), Handler) as server:
    (root / "port").write_text(str(server.server_port))
    server.serve_forever()
PY
http_pid=$!
for _ in {1..50}; do
    [[ -s "$test_root/port" ]] && break
    sleep 0.1
done
[[ -s "$test_root/port" ]]
export ZAVOD_HEALTH_URL="http://127.0.0.1:$(cat "$test_root/port")/api/health"

make_binary() {
    local path="$1"
    local commit="$2"
    cat > "$path" <<EOF
#!/usr/bin/env bash
[[ "\$*" == "version --json" ]] || exit 2
printf '%s\\n' '{"version":"edge","commit":"$commit","builtAt":"2026-01-01T00:00:00Z"}'
EOF
    chmod +x "$path"
}

setup_case() {
    local active="$1"
    unset FIXTURE_UNHEALTHY
    : > "$test_root/downloads"
    : > "$test_root/restarts"
    rm -f -- "$ZAVOD_BIN.prev"
    make_binary "$ZAVOD_BIN" "$old_commit"
    make_binary "$test_root/release/zavod-linux-amd64" "$new_commit"
    jq -n --arg commit "$new_commit" '{tag:"edge",version:"edge",commit:$commit,builtAt:"2026-01-01T00:00:00Z"}' \
        > "$test_root/release/release-meta.json"
    (cd -- "$test_root/release" && sha256sum zavod-linux-amd64 > SHA256SUMS)
    jq -n --arg commit "$old_commit" --argjson active "$active" '{ok:true,commit:$commit,activeSessions:$active}' \
        > "$test_root/health.json"
}

assert_commit() {
    "$1" version --json | jq -e --arg commit "$2" '.commit == $commit' >/dev/null
}

setup_case 0
make_binary "$ZAVOD_BIN" "$new_commit"
"$updater"
[[ "$(cat "$test_root/downloads")" == release-meta.json && ! -s "$test_root/restarts" ]]
[[ ! -e "$ZAVOD_BIN.prev" ]]
echo "PASS already up to date"

setup_case 0
"$updater" --check
[[ "$(cat "$test_root/downloads")" == release-meta.json && ! -s "$test_root/restarts" ]]
assert_commit "$ZAVOD_BIN" "$old_commit"
echo "PASS check only"

setup_case 2
"$updater"
[[ "$(cat "$test_root/downloads")" == release-meta.json && ! -s "$test_root/restarts" ]]
assert_commit "$ZAVOD_BIN" "$old_commit"
echo "PASS defer active sessions"

setup_case 2
"$updater" --force
assert_commit "$ZAVOD_BIN" "$new_commit"
[[ "$(cat "$test_root/restarts")" == "$new_commit" ]]
echo "PASS force restarts with active sessions"

setup_case 0
printf 'modified\n' >> "$test_root/release/zavod-linux-amd64"
if "$updater"; then
    echo "Expected checksum failure" >&2
    exit 1
fi
assert_commit "$ZAVOD_BIN" "$old_commit"
[[ ! -s "$test_root/restarts" && ! -e "$ZAVOD_BIN.prev" ]]
echo "PASS invalid checksum leaves install untouched"

setup_case 0
"$updater"
assert_commit "$ZAVOD_BIN" "$new_commit"
assert_commit "$ZAVOD_BIN.prev" "$old_commit"
[[ "$(cat "$test_root/restarts")" == "$new_commit" ]]
echo "PASS update confirmed by health"

setup_case 2
"$updater" --no-restart
assert_commit "$ZAVOD_BIN" "$new_commit"
assert_commit "$ZAVOD_BIN.prev" "$old_commit"
[[ ! -s "$test_root/restarts" ]]
echo "PASS replace without restart"

setup_case 0
export FIXTURE_UNHEALTHY="$new_commit"
if ZAVOD_HEALTH_TIMEOUT=1 "$updater"; then
    echo "Expected rollback after stale health response" >&2
    exit 1
fi
assert_commit "$ZAVOD_BIN" "$old_commit"
[[ "$(cat "$test_root/restarts")" == "$new_commit"$'\n'"$old_commit" ]]
echo "PASS restored previous binary and restarted after failed health check"

setup_case 0
cat > "$test_root/commands/uname" <<'EOF'
#!/usr/bin/env bash
case "$1" in
    -s) echo Darwin ;;
    -m) echo arm64 ;;
    *) exit 2 ;;
esac
EOF
cat > "$test_root/commands/systemctl" <<'EOF'
#!/usr/bin/env bash
touch "$FIXTURE_ROOT/unexpected-systemctl"
exit 2
EOF
chmod +x "$test_root/commands/uname"
make_binary "$test_root/release/zavod-darwin-arm64" "$new_commit"
(cd -- "$test_root/release" && shasum -a 256 zavod-darwin-arm64 > SHA256SUMS)

# BSD chmod does not parse options after the mode.
POSIXLY_CORRECT=1 "$updater"
assert_commit "$ZAVOD_BIN" "$new_commit"
assert_commit "$ZAVOD_BIN.prev" "$old_commit"
[[ ! -e "$test_root/unexpected-systemctl" ]]
echo "PASS Darwin arm64 installs without systemd"
