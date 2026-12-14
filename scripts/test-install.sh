#!/usr/bin/env bash
set -euo pipefail

installer="$(cd -- "$(dirname -- "$0")" && pwd)/install.sh"
test_root="$(mktemp -d)"

cleanup() {
    rm -rf -- "$test_root"
}
trap cleanup EXIT

mkdir -p "$test_root/commands" "$test_root/release" "$test_root/install"
export FIXTURE_ROOT="$test_root"
unset ZAVOD_REPO ZAVOD_RELEASE_TAG ZAVOD_BIN

cat > "$test_root/commands/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
out=""
proto=""
tlsv12=false
url=""
while (( $# )); do
    case "$1" in
        --fail|--silent|--show-error|--location) shift ;;
        --tlsv1.2) tlsv12=true; shift ;;
        --proto) proto="$2"; shift 2 ;;
        --output) out="$2"; shift 2 ;;
        --write-out) shift 2 ;;
        --) url="$2"; shift 2 ;;
        *) exit 2 ;;
    esac
done
[[ "$proto" == "=https" ]]
[[ "$tlsv12" == true ]]
prefix="https://github.com/${FIXTURE_EXPECTED_REPO:-kaktusss123/zavod-next}/releases/download/${FIXTURE_EXPECTED_TAG:-edge}/"
[[ "$url" == "$prefix"* ]]
asset="${url#"$prefix"}"
printf '%s\n' "$asset" >> "$FIXTURE_ROOT/downloads"
if [[ -f "$FIXTURE_ROOT/release/$asset" ]]; then
    cp -- "$FIXTURE_ROOT/release/$asset" "$out"
    printf '200'
    exit 0
fi
printf '404'
echo "curl: (22) The requested URL returned error: 404" >&2
exit 22
EOF
chmod 0755 "$test_root/commands/curl"

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{ print $1 }'
    else
        shasum -a 256 "$1" | awk '{ print $1 }'
    fi
}

make_fake_binary() {
    local path="$1"
    local label="$2"
    cat > "$path" <<EOF
#!/bin/sh
if [ "\$1" = "version" ]; then
    printf 'zavod %s (commit=1111111111111111111111111111111111111111 built=2026-12-14T00:00:00Z)\n' "$label"
    exit 0
fi
exit 2
EOF
    chmod 0755 "$path"
}

set_uname() {
    local os="$1"
    local arch="$2"
    cat > "$test_root/commands/uname" <<EOF
#!/bin/sh
case "\$1" in
    -s) printf '%s\n' "$os" ;;
    -m) printf '%s\n' "$arch" ;;
    *) exit 2 ;;
esac
EOF
    chmod 0755 "$test_root/commands/uname"
}

write_sums() {
    local out="$test_root/release/SHA256SUMS"
    : > "$out"
    for f in "$@"; do
        printf '%s  %s\n' "$(sha256_file "$test_root/release/$f")" "$f" >> "$out"
    done
}

# 1. Darwin arm64 fresh install (dir not in PATH -> prints PATH hint)
: > "$test_root/downloads"
set_uname Darwin arm64
make_fake_binary "$test_root/release/zavod-darwin-arm64" "edge-v1"
write_sums zavod-darwin-arm64
dest="$test_root/install/zavod-next"
out="$(PATH="$test_root/commands:$PATH" sh "$installer" --bin "$dest" 2>&1)"
[[ -x "$dest" ]]
[[ "$("$dest" version)" == *"edge-v1"* ]]
[[ "$out" == *"export PATH="* ]]
[[ "$(cat "$test_root/downloads")" == $'SHA256SUMS\nzavod-darwin-arm64' ]]
echo "PASS darwin/arm64 fresh install + PATH hint"

# 2. Idempotent re-run skips binary download when checksum matches
: > "$test_root/downloads"
out="$(PATH="$test_root/commands:$test_root/install:$PATH" sh "$installer" --bin "$dest" 2>&1)"
[[ "$out" == *"Already up to date"* ]]
[[ "$(cat "$test_root/downloads")" == "SHA256SUMS" ]]
echo "PASS idempotent re-run skips binary download"

# 3. Upgrade when release changes (dir in PATH -> prints direct start command)
: > "$test_root/downloads"
make_fake_binary "$test_root/release/zavod-darwin-arm64" "edge-v2"
write_sums zavod-darwin-arm64
out="$(PATH="$test_root/commands:$test_root/install:$PATH" sh "$installer" --bin "$dest" 2>&1)"
[[ "$("$dest" version)" == *"edge-v2"* ]]
[[ "$out" == *"Start server: zavod-next serve"* ]]
echo "PASS upgrade binary + in-PATH output"

# 4. Linux x86_64 fresh install via stdin pipe (curl | sh simulation) with custom tag
: > "$test_root/downloads"
set_uname Linux x86_64
make_fake_binary "$test_root/release/zavod-linux-amd64" "v0.1.0"
write_sums zavod-linux-amd64
linux_dest="$test_root/install/zavod-linux"
FIXTURE_EXPECTED_TAG="v0.1.0" PATH="$test_root/commands:$PATH" \
    sh -s -- --tag v0.1.0 --bin "$linux_dest" < "$installer" 2>/dev/null
[[ -x "$linux_dest" ]]
[[ "$("$linux_dest" version)" == *"v0.1.0"* ]]
echo "PASS linux/amd64 pipe install with --tag"

# 5. HTTP 404 produces clear public-repo/tag message
rm -f "$test_root/release/SHA256SUMS"
err="$(PATH="$test_root/commands:$PATH" sh "$installer" --bin "$linux_dest" 2>&1 || true)"
[[ "$err" == *"HTTP 404"* && "$err" == *"is public"* ]]
echo "PASS HTTP 404 reports helpful error"

# 6. Checksum mismatch leaves existing binary untouched
make_fake_binary "$test_root/release/zavod-linux-amd64" "v0.2.0"
write_sums zavod-linux-amd64
printf '# corrupted\n' >> "$test_root/release/zavod-linux-amd64"
if PATH="$test_root/commands:$PATH" sh "$installer" --bin "$linux_dest" --force 2>/dev/null; then
    echo "Expected checksum failure" >&2
    exit 1
fi
[[ "$("$linux_dest" version)" == *"v0.1.0"* ]]
echo "PASS checksum mismatch preserves existing install"

# 7. Broken binary failing 'version' check is rejected
cat > "$test_root/release/zavod-linux-amd64" <<'EOF'
#!/bin/sh
exit 1
EOF
chmod 0755 "$test_root/release/zavod-linux-amd64"
write_sums zavod-linux-amd64
if PATH="$test_root/commands:$PATH" sh "$installer" --bin "$linux_dest" 2>/dev/null; then
    echo "Expected broken binary rejection" >&2
    exit 1
fi
[[ "$("$linux_dest" version)" == *"v0.1.0"* ]]
echo "PASS broken binary rejected"

# 8. Unsupported platform rejected clearly
set_uname Darwin x86_64
err="$(PATH="$test_root/commands:$PATH" sh "$installer" --bin "$test_root/install/nope" 2>&1 || true)"
[[ "$err" == *"unsupported platform: Darwin x86_64"* ]]
[[ ! -e "$test_root/install/nope" ]]
echo "PASS unsupported platform error"

# 9. Symlink target rejected
set_uname Linux x86_64
make_fake_binary "$test_root/release/zavod-linux-amd64" "v0.2.0"
write_sums zavod-linux-amd64
ln -s "$linux_dest" "$test_root/install/link-target"
if PATH="$test_root/commands:$PATH" sh "$installer" --bin "$test_root/install/link-target" 2>/dev/null; then
    echo "Expected symlink rejection" >&2
    exit 1
fi
echo "PASS symlink destination rejected"

# 10. Invalid repo/tag rejected and --help exits 0
if PATH="$test_root/commands:$PATH" sh "$installer" --repo "a/b/c" 2>/dev/null; then
    echo "Expected invalid repo rejection" >&2
    exit 1
fi
sh "$installer" --help >/dev/null
echo "PASS validation and --help"
