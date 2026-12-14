#!/usr/bin/env bash
set -euo pipefail

# Ensure working directory is the repository root
cd "$(dirname "$0")"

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

compute_source_hash() {
    local hash_cmd=""
    if command -v shasum &> /dev/null; then
        hash_cmd="shasum -a 256"
    elif command -v sha256sum &> /dev/null; then
        hash_cmd="sha256sum"
    else
        echo ""
        return
    fi

    {
        cat go.mod go.sum 2>/dev/null || true
        find cmd internal web/src web/index.html web/embed.go web/assets -type f 2>/dev/null \
            | LC_ALL=C sort \
            | while IFS= read -r f; do
                printf '%s\n' "$f"
                cat "$f"
            done
    } | eval "$hash_cmd" | awk '{print $1}'
}

SRC_HASH="$(compute_source_hash)"
BUILT_HASH=""
if [ -f "$STAMP_FILE" ]; then
    BUILT_HASH="$(cat "$STAMP_FILE" 2>/dev/null || true)"
fi

if [ "$FORCE_BUILD" = "1" ] || [ ! -x "$BINARY" ] || [ -z "$SRC_HASH" ] || [ "$SRC_HASH" != "$BUILT_HASH" ]; then
    if [ -f "scripts/build-web.mjs" ] && command -v node &> /dev/null && [ -d "node_modules/esbuild" ]; then
        echo "Building VoidWaifu embedded web UI..."
        node scripts/build-web.mjs
    fi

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
        if [ -n "$SRC_HASH" ]; then
            printf '%s' "$SRC_HASH" > "$STAMP_FILE"
        fi
    fi
fi

exec "$BINARY" ${PASS_ARGS[@]+"${PASS_ARGS[@]}"}
