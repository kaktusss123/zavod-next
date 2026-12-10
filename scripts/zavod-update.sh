#!/usr/bin/env bash
set -euo pipefail

repo="${ZAVOD_REPO:-kaktusss123/zavod-next}"
tag="${ZAVOD_RELEASE_TAG:-edge}"
bin="${ZAVOD_BIN:-$HOME/.local/bin/zavod-next}"
health_url="${ZAVOD_HEALTH_URL:-http://127.0.0.1:7420/api/health}"
health_timeout="${ZAVOD_HEALTH_TIMEOUT:-15}"
service="${ZAVOD_SERVICE:-zavod-next.service}"
check_only=false
force=false
no_restart=false

log() { printf '%s\n' "$*" >&2; }
fail() { log "$*"; exit 1; }

usage() {
    cat <<'EOF'
Usage: zavod-update [--repo REPO] [--tag TAG] [--bin PATH] [--health-url URL]
                    [--service UNIT] [--check] [--force] [--no-restart]

--check       Report whether an update is available without installing it.
--force       Allow restarting the Linux service even if sessions are active.
--no-restart  Install the binary without restarting the service.
EOF
}

while (( $# )); do
    case "$1" in
        --repo|--tag|--bin|--health-url|--service)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || fail "$1 requires a value"
            case "$1" in
                --repo) repo="$2" ;;
                --tag) tag="$2" ;;
                --bin) bin="$2" ;;
                --health-url) health_url="$2" ;;
                --service) service="$2" ;;
            esac
            shift
            ;;
        --check) check_only=true ;;
        --force) force=true ;;
        --no-restart) no_restart=true ;;
        --help|-h) usage; exit 0 ;;
        *) fail "Unknown argument: $1" ;;
    esac
    shift
done

[[ "$tag" != -* ]] || fail "Invalid release tag: $tag"
[[ "$health_timeout" =~ ^[1-9][0-9]*$ ]] || fail "Invalid health timeout: $health_timeout"
[[ "$bin" == /* ]] || bin="$PWD/$bin"

linux=false
case "$(uname -s):$(uname -m)" in
    Linux:x86_64)
        linux=true
        asset=zavod-linux-amd64
        checksum_cmd=(sha256sum -c -)
        ;;
    Darwin:arm64)
        asset=zavod-darwin-arm64
        checksum_cmd=(shasum -a 256 -c -)
        ;;
    *) fail "Unsupported platform: $(uname -s) $(uname -m)" ;;
esac

scratch=
lock_dir=
rollback_pending=false

rollback() {
    log "Restoring $bin.prev after failed update"
    if ! cp -p -- "$bin.prev" "$scratch/restore" || ! mv -f -- "$scratch/restore" "$bin"; then
        log "Could not restore $bin; the backup is $bin.prev"
        return 1
    fi
    systemctl --user reset-failed -- "$service" >/dev/null 2>&1 || true
    if ! systemctl --user restart -- "$service"; then
        log "Restored $bin, but $service could not be restarted"
        return 1
    fi
    log "Previous binary restored and $service restarted"
}

cleanup() {
    local status=$?
    trap - EXIT
    trap '' HUP INT TERM
    if $rollback_pending && [[ ! -e "$scratch/$asset" ]]; then
        rollback || true
        status=1
    fi
    if [[ -n "$scratch" ]]; then
        rm -rf -- "$scratch"
    fi
    if [[ -n "$lock_dir" ]]; then
        rmdir -- "$lock_dir"
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

if $check_only; then
    scratch="$(mktemp -d "${TMPDIR:-/tmp}/zavod-update.XXXXXX")"
else
    mkdir -p -- "$(dirname -- "$bin")"
    if $linux && command -v flock >/dev/null; then
        exec 9>"$bin.update.lock"
        if flock -n -E 75 9; then
            :
        else
            status=$?
            [[ "$status" == 75 ]] || fail "Could not lock $bin"
            log "Another update is in progress"
            exit 0
        fi
    else
        if mkdir -- "$bin.update.lock.d" 2>/dev/null; then
            lock_dir="$bin.update.lock.d"
        elif [[ -d "$bin.update.lock.d" ]]; then
            log "Another update is in progress"
            exit 0
        else
            fail "Could not lock $bin"
        fi
    fi
    # Stage beside the destination so replacing the binary is a single rename.
    scratch="$(mktemp -d "$(dirname -- "$bin")/.zavod-update.XXXXXX")"
fi

download() {
    GH_PROMPT_DISABLED=1 gh release download "$tag" -R "$repo" -D "$scratch" "$@"
}

download -p release-meta.json
wanted="$(jq -ers --arg tag "$tag" '
    select(length == 1) | .[0] | select(.tag == $tag)
    | .commit | select(type == "string" and test("^[0-9a-f]{40}$"))
' "$scratch/release-meta.json")" || fail "Invalid release metadata for $tag"

current=
if [[ -f "$bin" && -x "$bin" ]]; then
    current="$("$bin" version --json 2>/dev/null | jq -ers 'select(length == 1) | .[0].commit | strings' 2>/dev/null)" || current=
fi
if [[ "$wanted" == "$current" ]]; then
    log "Already on $tag ($wanted)"
    exit 0
fi
if $check_only; then
    log "Update available: $tag ($wanted)"
    exit 0
fi

check_replaceable() {
    local path="$1"
    if [[ -L "$path" || ( -e "$path" && ! -f "$path" ) ]]; then
        fail "Expected a regular file or absent path: $path"
    fi
}
check_replaceable "$bin"
check_replaceable "$bin.prev"

get_health() {
    local status
    status="$(curl --disable --noproxy '*' --proto '=http,https' --fail --silent --show-error \
        --max-time "$1" --output "$scratch/health.json" --write-out '%{http_code}' -- "$health_url")" &&
        [[ "$status" == 200 ]]
}

check_activity() {
    local count
    get_health 3 || fail "Cannot read health at $health_url; leaving the running service untouched"
    count="$(jq -ers '
        select(length == 1) | .[0] | select(.ok == true)
        | .activeSessions | select(type == "number" and . >= 0 and . == floor)
    ' "$scratch/health.json")" || fail "Invalid health activity; leaving the running service untouched"
    if [[ "$count" != 0 ]]; then
        log "Deferring update: $count active session(s)"
        exit 0
    fi
}

restart=false
if $linux && ! $no_restart; then
    state="$(systemctl --user is-active -- "$service")" || {
        status=$?
        [[ "$status" == 3 || "$status" == 4 ]] || fail "Could not determine whether $service is active"
    }
    case "$state" in
        active)
            restart=true
            [[ -f "$bin" && -x "$bin" ]] || fail "Active $service has no binary to back up at $bin"
            if ! $force; then
                check_activity
            fi
            ;;
        inactive|failed|unknown) ;;
        *)
            log "Deferring update while $service is $state"
            exit 0
            ;;
    esac
fi

download -p "$asset" -p SHA256SUMS
checksum="$(awk -v file="$asset" '
    $2 == file || $2 == "*" file {
        if (NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-fA-F]/) exit 1
        print $1 "  " file
        found++
    }
    END { if (found != 1) exit 1 }
' "$scratch/SHA256SUMS")" || fail "Missing or ambiguous checksum for $asset"
(cd -- "$scratch" && printf '%s\n' "$checksum" | "${checksum_cmd[@]}") || fail "Checksum verification failed for $asset"
chmod 0755 "$scratch/$asset"
"$scratch/$asset" version --json | jq -es --arg commit "$wanted" '
    length == 1 and .[0].commit == $commit
' >/dev/null || fail "Downloaded binary commit does not match release metadata"

if [[ -f "$bin" ]]; then
    cp -p -- "$bin" "$scratch/previous"
fi
if $restart && ! $force; then
    check_activity
fi
if [[ -f "$scratch/previous" ]]; then
    mv -f -- "$scratch/previous" "$bin.prev"
fi
rollback_pending="$restart"
mv -f -- "$scratch/$asset" "$bin"

wait_for_health() {
    local deadline=$((SECONDS + health_timeout))
    local remaining
    while :; do
        remaining=$((deadline - SECONDS))
        (( remaining > 0 )) || return 1
        if get_health "$remaining" 2>/dev/null &&
            jq -es --arg commit "$wanted" 'length == 1 and .[0].ok == true and .[0].commit == $commit' \
                "$scratch/health.json" >/dev/null; then
            return 0
        fi
        if (( SECONDS < deadline )); then
            sleep 0.25
        fi
    done
}

if $restart; then
    if ! systemctl --user restart -- "$service" || ! wait_for_health; then
        fail "$service did not become healthy on $wanted within the update window"
    fi
fi
rollback_pending=false
log "Installed $tag ($wanted) to $bin"
