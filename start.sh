#!/usr/bin/env bash
set -euo pipefail

# Ensure working directory is the repository root
cd "$(dirname "$0")"

# Heal cross-UID or missing TMPDIR (e.g. Termux processes spawned via usb-bridge/su wrappers)
if [ -z "${TMPDIR:-}" ] || [ ! -d "$TMPDIR" ] || [ ! -w "$TMPDIR" ]; then
    for cand in "${PREFIX:-}/tmp" "/data/data/com.termux/files/usr/tmp" "/tmp" "${HOME:-}/.cache/voidwaifu-tmp" "$PWD/.voidwaifu-tmp"; do
        [ -z "$cand" ] || [ "$cand" = "/tmp" -a ! -d "/tmp" ] && continue
        if [ "$cand" != "/tmp" ] && [ "$cand" != "/data/data/com.termux/files/usr/tmp" ] && [ ! -d "$cand" ]; then
            mkdir -p "$cand" 2>/dev/null || continue
        fi
        if [ -d "$cand" ] && [ -w "$cand" ]; then
            export TMPDIR="$cand"
            break
        fi
    done
fi

BINARY="./voidwaifu"
STAMP_FILE=".voidwaifu-build.sha256"
FORCE_BUILD="${VOIDWAIFU_FORCE_BUILD:-0}"

PASS_ARGS=()
for arg in "$@"; do
    if [ "$arg" = "--rebuild" ] || [ "$arg" = "--force-build" ]; then
        FORCE_BUILD=1
    else
        PASS_ARGS+=("$arg")
    fi
done

HASH_CMD=""
if command -v shasum &> /dev/null; then
    HASH_CMD="shasum -a 256"
elif command -v sha256sum &> /dev/null; then
    HASH_CMD="sha256sum"
fi

list_web_sources() {
    {
        [ -f "web/index.html" ] && printf '%s\n' "web/index.html"
        [ -f "scripts/build-web.mjs" ] && printf '%s\n' "scripts/build-web.mjs"
        if [ -d "web/src" ]; then
            find web/src -type f \( -name '*.js' -o -name '*.mjs' -o -name '*.css' \) 2>/dev/null
        fi
    } | LC_ALL=C sort
}

list_go_sources() {
    {
        [ -f "go.mod" ] && printf '%s\n' "go.mod"
        [ -f "go.sum" ] && printf '%s\n' "go.sum"
        [ -f "web/embed.go" ] && printf '%s\n' "web/embed.go"
        find cmd internal -type f -name '*.go' ! -name '*_test.go' 2>/dev/null || true
        if [ -d "web/dist" ]; then
            find web/dist -type f ! -name '.DS_Store' ! -name 'Thumbs.db' 2>/dev/null || true
        fi
        if [ -d "web/assets" ]; then
            find web/assets -type f ! -name '.DS_Store' ! -name 'Thumbs.db' 2>/dev/null || true
        fi
    } | LC_ALL=C sort
}

hash_file_list() {
    local files="$1"
    if [ -z "$HASH_CMD" ] || [ -z "$files" ]; then
        printf ''
        return
    fi
    # Single-pass batched hashing (~15ms) instead of spawning a shell per file.
    printf '%s\n' "$files" | tr '\n' '\0' | xargs -0 $HASH_CMD | $HASH_CMD | awk '{print $1}'
}

any_newer_than() {
    local files="$1"
    local ref="$2"
    [ ! -e "$ref" ] && return 0
    while IFS= read -r f; do
        [ -z "$f" ] && continue
        if [ "$f" -nt "$ref" ]; then
            return 0
        fi
    done <<< "$files"
    return 1
}

read_stamp_field() {
    local key="$1"
    if [ ! -f "$STAMP_FILE" ]; then
        printf ''
        return
    fi
    awk -F= -v k="$key" '$1 == k { print $2; exit }' "$STAMP_FILE" 2>/dev/null || true
}

STAMP_WEB="$(read_stamp_field web)"
STAMP_GO="$(read_stamp_field go)"

# 1. Rebuild embedded Web UI ONLY if web sources changed or dist artifacts are missing.
WEB_FILES="$(list_web_sources)"
WEB_HASH="$(hash_file_list "$WEB_FILES")"
WEB_DIST_OK=1
if [ ! -f "web/dist/app.js" ] || [ ! -f "web/dist/app.css" ] || [ ! -f "web/dist/index.html" ]; then
    WEB_DIST_OK=0
fi

NEED_WEB_BUILD=0
if [ "$FORCE_BUILD" = "1" ] || [ "$WEB_DIST_OK" = "0" ]; then
    NEED_WEB_BUILD=1
elif [ -n "$STAMP_WEB" ]; then
    if [ -n "$WEB_HASH" ] && [ "$WEB_HASH" != "$STAMP_WEB" ]; then
        NEED_WEB_BUILD=1
    fi
else
    # First run without a stamp file (e.g. fresh checkout or manual build): use mtime check.
    if any_newer_than "$WEB_FILES" "web/dist/index.html"; then
        NEED_WEB_BUILD=1
    fi
fi

if [ "$NEED_WEB_BUILD" = "1" ] && [ -f "scripts/build-web.mjs" ] && command -v node &> /dev/null && [ -d "node_modules/esbuild" ]; then
    echo "Web UI sources changed — rebuilding embedded web UI..."
    node scripts/build-web.mjs
fi

# 2. Rebuild Go binary ONLY if Go sources or embedded web assets changed (or binary is missing).
GO_FILES="$(list_go_sources)"
GO_HASH="$(hash_file_list "$GO_FILES")"

NEED_GO_BUILD=0
if [ "$FORCE_BUILD" = "1" ] || [ ! -x "$BINARY" ]; then
    NEED_GO_BUILD=1
elif [ -n "$STAMP_GO" ]; then
    if [ -n "$GO_HASH" ] && [ "$GO_HASH" != "$STAMP_GO" ]; then
        NEED_GO_BUILD=1
    fi
else
    # Binary already exists without a stamp (e.g. built via manual `go build`):
    # skip rebuilding when the binary is already newer than every source file.
    if any_newer_than "$GO_FILES" "$BINARY"; then
        NEED_GO_BUILD=1
    fi
fi

if [ "$NEED_GO_BUILD" = "1" ]; then
    if ! command -v go &> /dev/null; then
        if [ -x "$BINARY" ]; then
            echo "Go toolchain not found in PATH; running existing $BINARY binary."
        else
            echo "Error: Go toolchain not found in PATH and $BINARY does not exist." >&2
            exit 1
        fi
    else
        echo "Building VoidWaifu native Go binary (CGO_ENABLED=0)..."
        CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$BINARY" ./cmd/voidwaifu
    fi
fi

# Persist build stamp once binary is verified up to date so future launches skip compilation instantly.
if [ -x "$BINARY" ] && [ -n "$GO_HASH" ]; then
    if [ "$WEB_HASH" != "$STAMP_WEB" ] || [ "$GO_HASH" != "$STAMP_GO" ] || [ ! -f "$STAMP_FILE" ]; then
        printf 'web=%s\ngo=%s\n' "$WEB_HASH" "$GO_HASH" > "$STAMP_FILE"
    fi
fi

exec "$BINARY" ${PASS_ARGS[@]+"${PASS_ARGS[@]}"}
