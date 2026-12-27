#!/usr/bin/env bash
set -euo pipefail

updater="$(cd -- "$(dirname -- "$0")" && pwd)/zavod-update.sh"
test_root="$(mktemp -d)"
http_pid=
holder_pid=
cleanup() {
    if [[ -n "$holder_pid" ]]; then
        kill "$holder_pid" 2>/dev/null || true
        wait "$holder_pid" 2>/dev/null || true
    fi
    if [[ -n "$http_pid" ]]; then
        kill "$http_pid" 2>/dev/null || true
        wait "$http_pid" 2>/dev/null || true
    fi
    rm -rf -- "$test_root"
}
trap cleanup EXIT

mkdir -p "$test_root/commands" "$test_root/releases" "$test_root/install" "$test_root/data"
export FIXTURE_ROOT="$test_root"
export PATH="$test_root/commands:$PATH"
old_commit="$(printf '1%.0s' {1..40})"
new_commit="$(printf '2%.0s' {1..40})"
third_commit="$(printf '3%.0s' {1..40})"
export ZAVOD_BIN="$test_root/install/zavod-next"
export ZAVOD_DATA_DIR="$test_root/data"
export FIXTURE_OS=Linux
export FIXTURE_ARCH=x86_64
unset ZAVOD_REPO ZAVOD_RELEASE_TAG ZAVOD_HEALTH_URL ZAVOD_SERVICE ZAVOD_HEALTH_TIMEOUT

cat > "$test_root/commands/uname" <<'EOF'
#!/usr/bin/env bash
case "$1" in
    -s) echo "${FIXTURE_OS:-Linux}" ;;
    -m) echo "${FIXTURE_ARCH:-x86_64}" ;;
    *) exit 2 ;;
esac
EOF
chmod +x "$test_root/commands/uname"

# Provide a kernel-flock(2) shim when running tests on hosts without util-linux flock (e.g. macOS).
if ! command -v flock >/dev/null 2>&1; then
    cat > "$test_root/commands/flock" <<'EOF'
#!/usr/bin/env python3
import errno
import fcntl
import sys

args = sys.argv[1:]
nonblock = False
conflict_exit = 1
i = 0
while i < len(args):
    a = args[i]
    if a == "-n":
        nonblock = True
        i += 1
    elif a == "-E":
        conflict_exit = int(args[i + 1])
        i += 2
    else:
        break
fd = int(args[i])
flags = fcntl.LOCK_EX | (fcntl.LOCK_NB if nonblock else 0)
try:
    fcntl.flock(fd, flags)
except BlockingIOError:
    sys.exit(conflict_exit)
except OSError as exc:
    if exc.errno in (errno.EAGAIN, errno.EWOULDBLOCK):
        sys.exit(conflict_exit)
    sys.exit(2)
EOF
    chmod +x "$test_root/commands/flock"
fi

cat > "$test_root/commands/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == "api" ]]; then
    endpoint="$2"
    printf 'api %s\n' "$endpoint" >> "$FIXTURE_ROOT/gh-calls"
    if [[ "${FIXTURE_API_FAIL:-}" == "1" ]]; then
        echo "gh api error: simulated outage" >&2
        exit 1
    fi
    cat -- "$FIXTURE_ROOT/releases-api.json"
    if [[ " $* " == *" --paginate "* && -f "$FIXTURE_ROOT/releases-next.json" ]]; then
        cat -- "$FIXTURE_ROOT/releases-next.json"
    fi
    exit 0
fi

[[ "$1 $2" == "release download" ]]
tag="$3"
shift 3
assets=()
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
    printf '%s:%s\n' "$tag" "$asset" >> "$FIXTURE_ROOT/downloads"
    cp -- "$FIXTURE_ROOT/releases/$tag/$asset" "$target/"
done
EOF

cat > "$test_root/commands/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "${FIXTURE_NO_SYSTEMCTL:-}" == "1" ]]; then
    touch "$FIXTURE_ROOT/unexpected-systemctl"
    exit 2
fi
[[ "$1" == --user && "$3" == -- && "$4" == zavod-next.service ]]
case "$2" in
    is-active) echo active ;;
    reset-failed) ;;
    restart)
        if [[ "${FIXTURE_ASSERT_LOCK_ON_RESTART:-}" == "1" ]]; then
            python3 - "$ZAVOD_BIN.update.lock" <<'PY'
import errno, fcntl, sys
with open(sys.argv[1], "r+") as f:
    try:
        fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError as exc:
        if exc.errno in (errno.EAGAIN, errno.EWOULDBLOCK):
            sys.exit(0)
        raise
sys.stderr.write("ERROR: update lock was NOT held during systemctl restart\n")
sys.exit(1)
PY
        fi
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
    local version="${3:-edge}"
    local built_at="${4:-2026-06-01T12:00:00Z}"
    cat > "$path" <<EOF
#!/usr/bin/env bash
[[ "\$*" == "version --json" ]] || exit 2
printf '%s\\n' '{"version":"$version","commit":"$commit","builtAt":"$built_at"}'
EOF
    chmod +x "$path"
}

publish_release() {
    local tag="$1"
    local commit="$2"
    local built_at="${3:-2026-06-01T12:00:00Z}"
    local asset="${4:-zavod-linux-amd64}"
    local dir="$test_root/releases/$tag"
    mkdir -p "$dir"
    make_binary "$dir/$asset" "$commit" "$tag" "$built_at"
    jq -n --arg tag "$tag" --arg commit "$commit" --arg built "$built_at" \
        '{tag:$tag,version:$tag,commit:$commit,builtAt:$built}' > "$dir/release-meta.json"
    if [[ "$asset" == "zavod-darwin-arm64" ]]; then
        (cd -- "$dir" && shasum -a 256 "$asset" > SHA256SUMS)
    else
        (cd -- "$dir" && sha256sum "$asset" > SHA256SUMS)
    fi
}

setup_case() {
    local active="$1"
    unset FIXTURE_UNHEALTHY FIXTURE_API_FAIL FIXTURE_NO_SYSTEMCTL FIXTURE_ASSERT_LOCK_ON_RESTART ZAVOD_RELEASE_TAG
    export FIXTURE_OS=Linux
    export FIXTURE_ARCH=x86_64
    export ZAVOD_DATA_DIR="$test_root/data"
    : > "$test_root/downloads"
    : > "$test_root/restarts"
    : > "$test_root/gh-calls"
    rm -rf -- "$test_root/releases" "$test_root/data"
    mkdir -p "$test_root/releases" "$test_root/data"
    rm -f -- "$ZAVOD_BIN" "$ZAVOD_BIN.prev" "$ZAVOD_BIN.update.lock"
    rm -rf -- "$ZAVOD_BIN.update.lock.d"
    make_binary "$ZAVOD_BIN" "$old_commit" "edge" "2026-06-01T12:00:00Z"
    publish_release "edge" "$new_commit" "2026-06-02T12:00:00Z" "zavod-linux-amd64"
    printf '[]\n' > "$test_root/releases-api.json"
    jq -n --arg commit "$old_commit" --argjson active "$active" '{ok:true,commit:$commit,activeSessions:$active}' \
        > "$test_root/health.json"
}

assert_commit() {
    "$1" version --json | jq -e --arg commit "$2" '.commit == $commit' >/dev/null
}

assert_version() {
    "$1" version --json | jq -e --arg ver "$2" '.version == $ver' >/dev/null
}

assert_lock_free() {
    python3 - "$ZAVOD_BIN.update.lock" <<'PY'
import fcntl, sys
with open(sys.argv[1], "a+") as f:
    fcntl.flock(f.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
    fcntl.flock(f.fileno(), fcntl.LOCK_UN)
PY
}

# --- Core update flows ---

setup_case 0
make_binary "$ZAVOD_BIN" "$new_commit" "edge" "2026-06-02T12:00:00Z"
"$updater"
[[ "$(cat "$test_root/downloads")" == edge:release-meta.json && ! -s "$test_root/restarts" ]]
[[ ! -e "$ZAVOD_BIN.prev" ]]
echo "PASS already up to date"

setup_case 0
out="$("$updater" --check 2>&1)"
[[ "$(cat "$test_root/downloads")" == edge:release-meta.json && ! -s "$test_root/restarts" ]]
[[ "$out" == *"channel=edge"* && "$out" == *"tag=edge"* && "$out" == *"installed binary (edge)"* ]]
assert_commit "$ZAVOD_BIN" "$old_commit"
echo "PASS check only prints channel, tag, and source"

setup_case 2
"$updater"
[[ "$(cat "$test_root/downloads")" == edge:release-meta.json && ! -s "$test_root/restarts" ]]
assert_commit "$ZAVOD_BIN" "$old_commit"
echo "PASS defer active sessions"

setup_case 2
"$updater" --force
assert_commit "$ZAVOD_BIN" "$new_commit"
[[ "$(cat "$test_root/restarts")" == "$new_commit" ]]
echo "PASS force restarts with active sessions"

setup_case 0
printf 'modified\n' >> "$test_root/releases/edge/zavod-linux-amd64"
if "$updater"; then
    echo "Expected checksum failure" >&2
    exit 1
fi
assert_commit "$ZAVOD_BIN" "$old_commit"
[[ ! -s "$test_root/restarts" && ! -e "$ZAVOD_BIN.prev" ]]
echo "PASS invalid checksum leaves install untouched"

setup_case 0
out="$("$updater" 2>&1)"
assert_commit "$ZAVOD_BIN" "$new_commit"
assert_commit "$ZAVOD_BIN.prev" "$old_commit"
[[ "$(cat "$test_root/restarts")" == "$new_commit" ]]
[[ "$out" == *"channel=edge"* && "$out" == *"tag=edge"* && "$out" == *"source="* ]]
echo "PASS update confirmed by health"

setup_case 2
"$updater" --no-restart
assert_commit "$ZAVOD_BIN" "$new_commit"
assert_commit "$ZAVOD_BIN.prev" "$old_commit"
[[ ! -s "$test_root/restarts" ]]
echo "PASS replace without restart"

# --- Shared flock lifecycle & rollback ---

setup_case 0
export FIXTURE_UNHEALTHY="$new_commit"
export FIXTURE_ASSERT_LOCK_ON_RESTART=1
if ZAVOD_HEALTH_TIMEOUT=1 "$updater"; then
    echo "Expected rollback after stale health response" >&2
    exit 1
fi
assert_commit "$ZAVOD_BIN" "$old_commit"
[[ "$(cat "$test_root/restarts")" == "$new_commit"$'\n'"$old_commit" ]]
assert_lock_free
echo "PASS rollback holds flock across restart and restore, then releases it"

setup_case 0
python3 - "$ZAVOD_BIN.update.lock" "$test_root/lock-ready" <<'PY' &
import fcntl, sys, time
from pathlib import Path
with open(sys.argv[1], "w") as f:
    fcntl.flock(f.fileno(), fcntl.LOCK_EX)
    Path(sys.argv[2]).write_text("locked")
    time.sleep(30)
PY
holder_pid=$!
for _ in {1..50}; do
    [[ -s "$test_root/lock-ready" ]] && break
    sleep 0.05
done
[[ -s "$test_root/lock-ready" ]]
out="$("$updater" 2>&1)"
[[ "$out" == *"Another update is in progress"* ]]
[[ ! -s "$test_root/downloads" && ! -e "$ZAVOD_BIN.update.lock.d" ]]
assert_commit "$ZAVOD_BIN" "$old_commit"
# --check must remain lock-free even while flock is held.
out_check="$("$updater" --check 2>&1)"
[[ "$out_check" == *"Update available: edge"* ]]
kill "$holder_pid" 2>/dev/null || true
wait "$holder_pid" 2>/dev/null || true
holder_pid=
rm -f -- "$test_root/lock-ready"
assert_lock_free
echo "PASS held flock defers install without lock.d while --check stays lock-free"

setup_case 0
no_flock_bin="$test_root/no-flock-bin"
rm -rf -- "$no_flock_bin"
mkdir -p "$no_flock_bin"
for tool in bash jq curl awk mktemp mkdir dirname cat rm cp mv chmod sha256sum shasum gh systemctl uname; do
    tool_path="$(command -v "$tool" || true)"
    if [[ -n "$tool_path" ]]; then
        ln -sf -- "$tool_path" "$no_flock_bin/$tool"
    fi
done
if PATH="$no_flock_bin" "$updater" 2>"$test_root/no-flock.err"; then
    echo "Expected failure when flock is unavailable" >&2
    exit 1
fi
grep -q "flock is required" "$test_root/no-flock.err"
[[ ! -e "$ZAVOD_BIN.update.lock.d" && ! -s "$test_root/downloads" ]]
assert_commit "$ZAVOD_BIN" "$old_commit"
PATH="$no_flock_bin" "$updater" --check >/dev/null 2>&1
echo "PASS missing flock fails install cleanly while --check still works"

# --- Channel & profile synchronization ---

# 1. Isolated --data-dir with stable ignores newer edge and upgrades to newer v1.2.0.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "v1.1.0" "2026-05-01T12:00:00Z"
publish_release "v1.1.0" "$old_commit" "2026-05-01T12:00:00Z"
publish_release "edge" "$third_commit" "2026-06-10T12:00:00Z"
printf 'stable\n' > "$test_root/data/update-channel"
cat > "$test_root/releases-api.json" <<'JSON'
[
  {"tag_name": "edge", "prerelease": true, "draft": false},
  {"tag_name": "v1.0.0", "prerelease": false, "draft": false},
  {"tag_name": "v1.1.0", "prerelease": false, "draft": false},
  {"tag_name": "v1.2.0-rc.1", "prerelease": true, "draft": false},
  {"tag_name": "v1.3.0", "prerelease": false, "draft": true},
  {"tag_name": "vNext", "prerelease": false, "draft": false}
]
JSON
out="$("$updater" --check 2>&1)"
[[ "$out" == *"channel=stable"* && "$out" == *"tag=v1.1.0"* && "$out" == *"Already up to date"* ]]
[[ ! -s "$test_root/downloads" ]]
"$updater"
[[ ! -s "$test_root/downloads" ]]
assert_version "$ZAVOD_BIN" "v1.1.0"
assert_commit "$ZAVOD_BIN" "$old_commit"
echo "PASS stable channel ignores newer edge, drafts, prereleases, and non-semver tags"

# Publish v1.2.0 -> upgrades stable v1.1.0 -> v1.2.0.
publish_release "v1.2.0" "$new_commit" "2026-06-05T12:00:00Z"
cat > "$test_root/releases-api.json" <<'JSON'
[
  {"tag_name": "edge", "prerelease": true, "draft": false},
  {"tag_name": "v1.0.0", "prerelease": false, "draft": false},
  {"tag_name": "v1.1.0", "prerelease": false, "draft": false}
]
JSON
printf '%s\n' '[{"tag_name":"v1.2.0"}]' '[{"tag_name":"v1.1.1"}]' > "$test_root/releases-next.json"
out_check="$("$updater" --check 2>&1)"
[[ "$out_check" == *"channel=stable"* && "$out_check" == *"tag=v1.2.0"* && "$out_check" == *"Update available: v1.2.0"* ]]
assert_version "$ZAVOD_BIN" "v1.1.0"
out_apply="$("$updater" 2>&1)"
[[ "$out_apply" == *"Installed v1.2.0"* && "$out_apply" == *"channel=stable"* ]]
assert_version "$ZAVOD_BIN" "v1.2.0"
assert_commit "$ZAVOD_BIN" "$new_commit"
echo "PASS stable upgrades v1.1.0 to v1.2.0"
rm "$test_root/releases-next.json"

# 2. Reverse switch: stable binary with update-channel=edge updates to edge.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "v1.1.0" "2026-05-01T12:00:00Z"
publish_release "edge" "$new_commit" "2026-06-02T12:00:00Z"
printf 'edge\n' > "$test_root/data/update-channel"
"$updater"
assert_version "$ZAVOD_BIN" "edge"
assert_commit "$ZAVOD_BIN" "$new_commit"
echo "PASS stable binary switches to edge when update-channel=edge"

# 3. edge -> stable does NOT auto-downgrade to older v1.0.0, but upgrades when newer v1.2.0 arrives.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "edge" "2026-06-01T12:00:00Z"
publish_release "v1.0.0" "$new_commit" "2026-05-01T12:00:00Z"
printf 'stable\n' > "$test_root/data/update-channel"
cat > "$test_root/releases-api.json" <<'JSON'
[{"tag_name": "v1.0.0", "prerelease": false, "draft": false}]
JSON
out="$("$updater" --check 2>&1)"
[[ "$out" == *"Waiting for a newer stable release"* ]]
"$updater"
assert_version "$ZAVOD_BIN" "edge"
assert_commit "$ZAVOD_BIN" "$old_commit"
[[ ! -s "$test_root/restarts" ]]

publish_release "v1.2.0" "$third_commit" "2026-06-02T12:00:00Z"
cat > "$test_root/releases-api.json" <<'JSON'
[
  {"tag_name": "v1.0.0", "prerelease": false, "draft": false},
  {"tag_name": "v1.2.0", "prerelease": false, "draft": false}
]
JSON
"$updater"
assert_version "$ZAVOD_BIN" "v1.2.0"
assert_commit "$ZAVOD_BIN" "$third_commit"
echo "PASS edge->stable waits instead of downgrading to older v1.0.0 and upgrades to newer v1.2.0"

# 4. Missing update-channel inherits stable from installed binary.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "v1.1.0" "2026-05-01T12:00:00Z"
publish_release "v1.2.0" "$new_commit" "2026-06-05T12:00:00Z"
publish_release "edge" "$third_commit" "2026-06-10T12:00:00Z"
cat > "$test_root/releases-api.json" <<'JSON'
[
  {"tag_name": "edge", "prerelease": true, "draft": false},
  {"tag_name": "v1.2.0", "prerelease": false, "draft": false}
]
JSON
out="$("$updater" 2>&1)"
[[ "$out" == *"source=installed binary (v1.1.0)"* ]]
assert_version "$ZAVOD_BIN" "v1.2.0"
assert_commit "$ZAVOD_BIN" "$new_commit"
echo "PASS missing update-channel inherits stable from installed binary"

# 5. dev / unrecognized binary fails closed without touching binary.
for bad_ver in "dev" "v1.2.3-rc.1" "v01.2.3"; do
    setup_case 0
    make_binary "$ZAVOD_BIN" "$old_commit" "$bad_ver" "2026-06-01T12:00:00Z"
    if "$updater" --check >/dev/null 2>&1; then
        echo "Expected --check failure for unrecognized version $bad_ver" >&2
        exit 1
    fi
    if "$updater" >/dev/null 2>&1; then
        echo "Expected apply failure for unrecognized version $bad_ver" >&2
        exit 1
    fi
    assert_version "$ZAVOD_BIN" "$bad_ver"
    assert_commit "$ZAVOD_BIN" "$old_commit"
done
echo "PASS unrecognized/dev installed binary fails closed"

# 6. Invalid saved update-channel fails closed without touching binary.
for bad_ch in "beta" ""; do
    setup_case 0
    printf '%s\n' "$bad_ch" > "$test_root/data/update-channel"
    if "$updater" --check >/dev/null 2>&1; then
        echo "Expected --check failure for invalid update-channel '$bad_ch'" >&2
        exit 1
    fi
    if "$updater" >/dev/null 2>&1; then
        echo "Expected apply failure for invalid update-channel '$bad_ch'" >&2
        exit 1
    fi
    assert_commit "$ZAVOD_BIN" "$old_commit"
done
echo "PASS invalid saved update-channel fails closed"

# 7. Pinned --tag / ZAVOD_RELEASE_TAG precedence and conflict warning.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "v1.1.0" "2026-05-01T12:00:00Z"
publish_release "edge" "$new_commit" "2026-06-02T12:00:00Z"
publish_release "v1.0.0" "$third_commit" "2026-04-01T12:00:00Z"
printf 'stable\n' > "$test_root/data/update-channel"
out_env="$(ZAVOD_RELEASE_TAG=edge "$updater" --check 2>&1)"
[[ "$out_env" == *"source=ZAVOD_RELEASE_TAG"* && "$out_env" == *"Warning: pinned tag edge"* ]]
out_flag="$(ZAVOD_RELEASE_TAG=v1.0.0 "$updater" --tag edge --check 2>&1)"
[[ "$out_flag" == *"source=--tag"* && "$out_flag" == *"tag=edge"* && "$out_flag" == *"Warning: pinned tag edge"* ]]
# Admin pin to older v1.0.0 overrides edge without blocking explicit downgrade.
make_binary "$ZAVOD_BIN" "$old_commit" "edge" "2026-06-01T12:00:00Z"
printf 'edge\n' > "$test_root/data/update-channel"
out_pin="$("$updater" --tag v1.0.0 2>&1)"
[[ "$out_pin" == *"Warning: pinned tag v1.0.0"* && "$out_pin" == *"source=--tag"* ]]
assert_version "$ZAVOD_BIN" "v1.0.0"
assert_commit "$ZAVOD_BIN" "$third_commit"
echo "PASS pinned --tag and ZAVOD_RELEASE_TAG honor admin pin with conflict warning"

# 8. Custom --data-dir overrides ZAVOD_DATA_DIR.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "v1.1.0" "2026-05-01T12:00:00Z"
publish_release "v1.2.0" "$new_commit" "2026-06-05T12:00:00Z"
publish_release "edge" "$third_commit" "2026-06-10T12:00:00Z"
printf 'edge\n' > "$test_root/data/update-channel"
custom_dir="$test_root/custom-profile"
mkdir -p "$custom_dir"
printf 'stable\n' > "$custom_dir/update-channel"
cat > "$test_root/releases-api.json" <<'JSON'
[{"tag_name": "v1.2.0", "prerelease": false, "draft": false}]
JSON
out="$("$updater" --data-dir "$custom_dir" --check 2>&1)"
[[ "$out" == *"channel=stable"* && "$out" == *"tag=v1.2.0"* && "$out" == *"source=$custom_dir/update-channel"* ]]
echo "PASS custom --data-dir overrides ZAVOD_DATA_DIR"

# 9. Unavailable GitHub API leaves binary untouched.
setup_case 0
make_binary "$ZAVOD_BIN" "$old_commit" "v1.1.0" "2026-05-01T12:00:00Z"
printf 'stable\n' > "$test_root/data/update-channel"
export FIXTURE_API_FAIL=1
if "$updater" >/dev/null 2>&1; then
    echo "Expected failure when releases API is unavailable" >&2
    exit 1
fi
unset FIXTURE_API_FAIL
assert_version "$ZAVOD_BIN" "v1.1.0"
assert_commit "$ZAVOD_BIN" "$old_commit"
[[ ! -e "$ZAVOD_BIN.prev" ]]
echo "PASS unavailable releases API leaves install untouched"

# --- Darwin arm64 ---

setup_case 0
export FIXTURE_OS=Darwin
export FIXTURE_ARCH=arm64
export FIXTURE_NO_SYSTEMCTL=1
publish_release "edge" "$new_commit" "2026-06-02T12:00:00Z" "zavod-darwin-arm64"
# BSD chmod does not parse options after the mode.
POSIXLY_CORRECT=1 "$updater"
assert_commit "$ZAVOD_BIN" "$new_commit"
assert_commit "$ZAVOD_BIN.prev" "$old_commit"
[[ ! -e "$test_root/unexpected-systemctl" ]]
assert_lock_free
echo "PASS Darwin arm64 installs with shared flock and without systemd"
