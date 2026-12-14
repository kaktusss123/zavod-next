#!/bin/sh
set -eu

repo="${ZAVOD_REPO:-kaktusss123/zavod-next}"
tag="${ZAVOD_RELEASE_TAG:-edge}"
bin="${ZAVOD_BIN:-}"
force=false

log() {
    printf '%s\n' "$*" >&2
}

fail() {
    log "zavod install: $*"
    exit 1
}

usage() {
    cat <<'EOF'
Usage: install.sh [--repo OWNER/REPO] [--tag TAG] [--bin PATH] [--force]

Downloads a verified ZAVOD release binary for linux/amd64 or darwin/arm64
and installs it to ~/.local/bin/zavod-next by default.

Options:
  --repo OWNER/REPO  GitHub repository (default: kaktusss123/zavod-next)
  --tag TAG          Release tag to install (default: edge)
  --bin PATH         Destination binary path (default: ~/.local/bin/zavod-next)
  --force            Re-download and replace even if checksum already matches
  -h, --help         Show this help
EOF
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --repo|--tag|--bin)
            [ "$#" -ge 2 ] && [ -n "$2" ] || fail "$1 requires a value"
            case "$2" in
                -*) fail "$1 requires a value, got flag: $2" ;;
            esac
            case "$1" in
                --repo) repo="$2" ;;
                --tag) tag="$2" ;;
                --bin) bin="$2" ;;
            esac
            shift 2
            ;;
        --force)
            force=true
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            fail "unknown argument: $1"
            ;;
    esac
done

case "$repo" in
    *[!A-Za-z0-9._/-]*|""|*..*|/*|*/|*/*/*)
        fail "invalid repository: $repo (expected owner/name)"
        ;;
    */*)
        ;;
    *)
        fail "invalid repository: $repo (expected owner/name)"
        ;;
esac

case "$tag" in
    *[!A-Za-z0-9._+-]*|""|-*|*..*)
        fail "invalid release tag: $tag"
        ;;
esac

if [ -z "$bin" ]; then
    [ -n "${HOME:-}" ] || fail "HOME is not set; pass --bin PATH"
    bin="$HOME/.local/bin/zavod-next"
fi

case "$bin" in
    /*) ;;
    *) bin="$PWD/$bin" ;;
esac

os="$(uname -s)"
arch="$(uname -m)"
case "$os:$arch" in
    Linux:x86_64)
        asset="zavod-linux-amd64"
        ;;
    Darwin:arm64)
        asset="zavod-darwin-arm64"
        ;;
    *)
        fail "unsupported platform: $os $arch (prebuilt releases cover linux/amd64 and darwin/arm64; build from source with 'make build')"
        ;;
esac

command -v curl >/dev/null 2>&1 || fail "curl is required"
command -v awk >/dev/null 2>&1 || fail "awk is required"

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{ print tolower($1) }'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{ print tolower($1) }'
    else
        fail "sha256sum or shasum is required for checksum verification"
    fi
}

if [ -L "$bin" ] || { [ -e "$bin" ] && [ ! -f "$bin" ]; }; then
    fail "expected a regular file or absent path: $bin"
fi

base_url="https://github.com/$repo/releases/download/$tag"
bin_dir="$(dirname "$bin")"
mkdir -p "$bin_dir"

scratch=""
cleanup() {
    if [ -n "$scratch" ] && [ -d "$scratch" ]; then
        rm -rf "$scratch"
    fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# Stage beside the destination so replacing the binary is an atomic rename.
scratch="$(mktemp -d "$bin_dir/.zavod-install.XXXXXX")"

download() {
    src_url="$1"
    dst_path="$2"
    http_code="$(curl --fail --silent --show-error --location \
        --proto '=https' --tlsv1.2 \
        --output "$dst_path" \
        --write-out '%{http_code}' \
        -- "$src_url" 2>"$scratch/curl.err")" || {
        err_msg="$(cat "$scratch/curl.err" 2>/dev/null || true)"
        if [ "$http_code" = "404" ]; then
            fail "failed to download $src_url (HTTP 404). Check that release '$tag' exists and repository '$repo' is public."
        fi
        fail "failed to download $src_url: ${err_msg:-HTTP $http_code}"
    }
}

log "Checking release $tag ($asset) from $repo..."
download "$base_url/SHA256SUMS" "$scratch/SHA256SUMS"

expected_sha="$(awk -v file="$asset" '
    $2 == file || $2 == "*" file {
        if (NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-fA-F]/) exit 1
        print tolower($1)
        found++
    }
    END { if (found != 1) exit 1 }
' "$scratch/SHA256SUMS")" || fail "missing or malformed SHA256SUMS entry for $asset"

if [ "$force" != "true" ] && [ -f "$bin" ] && [ -x "$bin" ]; then
    current_sha="$(sha256_file "$bin" 2>/dev/null || true)"
    if [ "$current_sha" = "$expected_sha" ]; then
        version_line="$("$bin" version 2>/dev/null || true)"
        log "Already up to date: ${version_line:-$tag} ($bin)"
        exit 0
    fi
fi

log "Downloading $asset..."
download "$base_url/$asset" "$scratch/$asset"

actual_sha="$(sha256_file "$scratch/$asset")"
if [ "$actual_sha" != "$expected_sha" ]; then
    fail "checksum mismatch for $asset (expected $expected_sha, got $actual_sha)"
fi

chmod 0755 "$scratch/$asset"
version_line="$("$scratch/$asset" version 2>/dev/null)" || fail "downloaded binary failed 'version' check"

mv -f "$scratch/$asset" "$bin"
log "Installed $version_line to $bin"

bin_name="$(basename "$bin")"
case ":${PATH:-}:" in
    *":$bin_dir:"*)
        log "Start server: $bin_name serve"
        ;;
    *)
        log ""
        log "Add $bin_dir to your PATH to run '$bin_name' directly:"
        log "  export PATH=\"$bin_dir:\$PATH\""
        log ""
        log "Or start immediately:"
        log "  $bin serve"
        ;;
esac
