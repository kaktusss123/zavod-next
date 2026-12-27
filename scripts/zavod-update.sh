#!/usr/bin/env bash
set -euo pipefail

repo="${ZAVOD_REPO:-kaktusss123/zavod-next}"
tag_arg=""
env_tag="${ZAVOD_RELEASE_TAG:-}"
bin="${ZAVOD_BIN:-$HOME/.local/bin/zavod-next}"
data_dir="${ZAVOD_DATA_DIR:-$HOME/.zavod-next}"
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
Usage: zavod-update [--repo REPO] [--tag TAG] [--bin PATH] [--data-dir PATH]
                    [--health-url URL] [--service UNIT] [--check] [--force]
                    [--no-restart]

--check       Report whether an update is available without installing it.
--force       Allow restarting the Linux service even if sessions are active.
--no-restart  Install the binary without restarting the service.
EOF
}

while (( $# )); do
    case "$1" in
        --repo|--tag|--bin|--data-dir|--health-url|--service)
            [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || fail "$1 requires a value"
            case "$1" in
                --repo) repo="$2" ;;
                --tag) tag_arg="$2" ;;
                --bin) bin="$2" ;;
                --data-dir) data_dir="$2" ;;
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

if [[ -n "$tag_arg" ]]; then
    [[ "$tag_arg" != -* ]] || fail "Invalid release tag: $tag_arg"
elif [[ -n "$env_tag" ]]; then
    [[ "$env_tag" != -* ]] || fail "Invalid release tag: $env_tag"
fi
[[ "$health_timeout" =~ ^[1-9][0-9]*$ ]] || fail "Invalid health timeout: $health_timeout"
[[ "$bin" == /* ]] || bin="$PWD/$bin"
[[ "$data_dir" == /* ]] || data_dir="$PWD/$data_dir"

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
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

if $check_only; then
    scratch="$(mktemp -d "${TMPDIR:-/tmp}/zavod-update.XXXXXX")"
else
    command -v flock >/dev/null || fail "flock is required to lock $bin during update; install flock (util-linux)"
    mkdir -p -- "$(dirname -- "$bin")"
    exec 9>"$bin.update.lock"
    if flock -n -E 75 9; then
        :
    else
        status=$?
        [[ "$status" == 75 ]] || fail "Could not lock $bin"
        log "Another update is in progress"
        exit 0
    fi
    # Stage beside the destination so replacing the binary is a single rename.
    scratch="$(mktemp -d "$(dirname -- "$bin")/.zavod-update.XXXXXX")"
fi

stable_re='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'

infer_channel() {
    local version="$1"
    if [[ "$version" == "edge" ]]; then
        printf 'edge\n'
    elif [[ "$version" =~ $stable_re ]]; then
        printf 'stable\n'
    else
        return 1
    fi
}

read_saved_channel() {
    local path="$1"
    local raw trimmed
    [[ -e "$path" || -L "$path" ]] || return 2
    [[ -f "$path" && -r "$path" ]] || return 1
    raw="$(cat -- "$path")" || return 1
    trimmed="$(printf '%s' "$raw" | jq -Rrs 'sub("^\\s+"; "") | sub("\\s+$"; "")')" || return 1
    case "$trimmed" in
        edge|stable) printf '%s\n' "$trimmed" ;;
        *) return 1 ;;
    esac
}

inspect_installed_binary() {
    local out
    current_version=""
    current_commit=""
    current_built_at=""
    build_channel=""
    if [[ ! -e "$bin" && ! -L "$bin" ]]; then
        return 0
    fi
    if [[ ! -f "$bin" || ! -x "$bin" ]]; then
        return 1
    fi
    out="$("$bin" version --json 2>/dev/null)" || return 1
    if ! printf '%s\n' "$out" | jq -es 'length == 1 and (.[0] | type == "object")' >/dev/null 2>&1; then
        return 1
    fi
    current_version="$(printf '%s\n' "$out" | jq -er '.version // "" | strings' 2>/dev/null || true)"
    current_commit="$(printf '%s\n' "$out" | jq -er '.commit // "" | strings' 2>/dev/null || true)"
    current_built_at="$(printf '%s\n' "$out" | jq -er '.builtAt // "" | strings' 2>/dev/null || true)"
    if build_channel="$(infer_channel "$current_version")"; then
        return 0
    fi
    build_channel=""
    return 2
}

channel_file="$data_dir/update-channel"
pinned=false
tag=""
channel=""
selection_source=""
remote_published_at=""

if [[ -n "$tag_arg" || -n "$env_tag" ]]; then
    pinned=true
    if [[ -n "$tag_arg" ]]; then
        tag="$tag_arg"
        selection_source="--tag"
    else
        tag="$env_tag"
        selection_source="ZAVOD_RELEASE_TAG"
    fi
    if channel="$(infer_channel "$tag")"; then
        :
    else
        channel="custom"
    fi
    if [[ -e "$channel_file" || -L "$channel_file" ]]; then
        if saved_channel="$(read_saved_channel "$channel_file")"; then
            if [[ "$saved_channel" != "$channel" ]]; then
                log "Warning: pinned tag $tag (from $selection_source) overrides saved update channel '$saved_channel' in $channel_file"
            fi
        else
            log "Warning: pinned tag $tag (from $selection_source) overrides invalid or unreadable saved update channel in $channel_file"
        fi
    fi
    inspect_installed_binary || true
else
    inspect_status=0
    inspect_installed_binary || inspect_status=$?
    if [[ "$inspect_status" -eq 1 ]]; then
        fail "Cannot inspect installed binary at $bin via 'version --json'; pass --tag or ZAVOD_RELEASE_TAG to override"
    elif [[ "$inspect_status" -eq 2 ]]; then
        fail "Unrecognized build version '${current_version:-<empty>}' for $bin; refusing to choose channel automatically (pass --tag or ZAVOD_RELEASE_TAG to override)"
    fi

    saved_status=0
    saved_channel="$(read_saved_channel "$channel_file")" || saved_status=$?
    if [[ "$saved_status" -eq 0 ]]; then
        channel="$saved_channel"
        selection_source="$channel_file"
    elif [[ "$saved_status" -eq 2 ]]; then
        if [[ -n "$build_channel" ]]; then
            channel="$build_channel"
            selection_source="installed binary ($current_version)"
        else
            channel="edge"
            selection_source="default (fresh install)"
        fi
    else
        fail "Invalid or unreadable saved update channel in $channel_file (expected 'edge' or 'stable')"
    fi

    if [[ "$channel" == "edge" ]]; then
        tag="edge"
    else
        releases_json="$(GH_PROMPT_DISABLED=1 gh api "repos/$repo/releases?per_page=30" --paginate)" || fail "Could not query releases for $repo"
        best_stable="$(printf '%s\n' "$releases_json" | jq -ers '
            select(length > 0 and all(.[]; type == "array"))
            | [
                .[][]
                | select((.draft // false) == false and (.prerelease // false) == false)
                | select((.tag_name | type == "string") and (.tag_name | test("^v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")))
                | {
                    tag: .tag_name,
                    published_at: (.published_at // "" | if type == "string" then . else "" end),
                    ver: (.tag_name | ltrimstr("v") | split(".") | map(tonumber))
                  }
              ]
            | sort_by(.ver) | last // {}
        ')" || fail "Invalid releases response for $repo"
        tag="$(printf '%s\n' "$best_stable" | jq -er '.tag // ""')" || fail "Invalid releases response for $repo"
        remote_published_at="$(printf '%s\n' "$best_stable" | jq -er '.published_at // ""')" || remote_published_at=""
        if [[ -z "$tag" ]]; then
            log "Update selection: channel=$channel tag=none source=$selection_source"
            log "No stable releases available for $repo"
            exit 0
        fi
    fi
fi

log "Update selection: channel=$channel tag=$tag source=$selection_source"

if ! $pinned && [[ "$channel" == "stable" && "$build_channel" == "stable" ]]; then
    ver_cmp="$(jq -nr --arg target "$tag" --arg cur "$current_version" '
        def ver(s): s | ltrimstr("v") | split(".") | map(tonumber);
        if ver($target) > ver($cur) then "gt"
        elif ver($target) == ver($cur) then "eq"
        else "lt"
        end
    ')" || fail "Could not compare versions $current_version and $tag"
    if [[ "$ver_cmp" != "gt" ]]; then
        log "Already up to date on $current_version (latest stable: $tag)"
        exit 0
    fi
fi

download() {
    GH_PROMPT_DISABLED=1 gh release download "$tag" -R "$repo" -D "$scratch" "$@"
}

download -p release-meta.json
wanted="$(jq -ers --arg tag "$tag" '
    select(length == 1) | .[0] | select(.tag == $tag)
    | .commit | select(type == "string" and test("^[0-9a-f]{40}$"))
' "$scratch/release-meta.json")" || fail "Invalid release metadata for $tag"
remote_built_at="$(jq -ers 'select(length == 1) | .[0].builtAt // "" | strings' "$scratch/release-meta.json" 2>/dev/null || true)"

if [[ "$wanted" == "$current_commit" ]]; then
    log "Already on $tag ($wanted)"
    exit 0
fi

if ! $pinned && [[ "$channel" == "stable" && "$build_channel" == "edge" ]]; then
    effective_remote_ts="$remote_built_at"
    if [[ -z "$effective_remote_ts" ]]; then
        effective_remote_ts="$remote_published_at"
    fi
    is_newer_stable="$(jq -nr --arg rem "$effective_remote_ts" --arg cur "$current_built_at" '
        def parse_ts:
            capture("^(?<base>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\\.(?<frac>[0-9]+))?(?<tz>Z|[+-][0-9]{2}:[0-9]{2})$")
            | ((.base + "Z") | fromdateiso8601) as $sec
            | (if .tz == "Z" then 0
               else
                 (.tz[0:1] | if . == "+" then 1 else -1 end) as $sign
                 | ((.tz[1:3] | tonumber) * 3600 + (.tz[4:6] | tonumber) * 60) * $sign
               end) as $off
            | [$sec - $off, (((.frac // "") + "000000000")[0:9] | tonumber)];
        try (($rem | parse_ts) > ($cur | parse_ts)) catch false
    ')"
    if [[ "$is_newer_stable" != "true" ]]; then
        log "Waiting for a newer stable release: installed edge (${current_built_at:-unknown}) is not older than $tag (${effective_remote_ts:-unknown})"
        exit 0
    fi
fi

if $check_only; then
    log "Update available: $tag ($wanted) [channel=$channel source=$selection_source]"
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
log "Installed $tag ($wanted) to $bin [channel=$channel source=$selection_source]"
