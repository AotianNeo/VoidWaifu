# VoidWaifu

**A pure-Go, zero-CGO, SillyTavern-compatible roleplay, coding, and multi-agent CLI engine — packaged as a single ~11 MB native binary with zero Node.js runtime dependency.**

VoidWaifu is built as a drop-in high-performance replacement for SillyTavern that routes 100% of inference through local CLI execution engines (`codex`, `claude`, `grok`, `agy`), lets any character or multi-agent room execute local shell commands and control VoidWaifu's own REST APIs with zero artificial step/time limits, and protects user data with compromise-resilient post-quantum encrypted Google Cloud sync.

---

## Highlights

- **Single Native Binary (`CGO_ENABLED=0`, ~11 MB)** — Zero Node.js runtime, ~74 ms warm startup, ~67 ms browser first paint, 55.3 KiB Brotli-compressed embedded Web UI, automatic browser launch on startup (matching SillyTavern's `browserLaunch` config), and zero-rebuild launch via `./start.sh` / `Start.bat` whenever sources are unchanged.
- **Automatic SillyTavern Detection & Safe Import on Startup** — On first launch, VoidWaifu automatically scans common local SillyTavern directories and asks (both in the terminal and in the Web UI) whether to safely copy your existing characters, chats, World Info lorebooks, OpenAI presets, groups, `settings.json`, and `secrets.json` without ever modifying your original SillyTavern installation.
- **Zero-Truncation 60 FPS Long Conversations** — All messages stay mounted in the live DOM so native `Ctrl+F` / `Cmd+F` searches from message `#1` to `#1,500+`. Instant tail paint (~78 ms) + progressive `requestAnimationFrame` hydration (~521 ms for 1,500 messages) + O(1) append-only `.jsonl` persistence with optimistic tail-hash concurrency checks.
- **100% CLI-Engine-Only Inference (Zero Direct HTTP LLM Calls)** —
  - OpenAI / OpenRouter / DeepSeek / Ollama / Custom -> **`codex` CLI**
  - Anthropic / Claude -> **`claude` CLI**
  - xAI / Grok -> **`grok` CLI**
  - Google / Gemini / Antigravity -> **`agy` CLI** (bidirectional `stream-json` protocol)
  - Credentials and custom base URLs are injected strictly via child process `cmd.Env` (never argv, never logged, never stored in browser storage).
- **Unrestricted Local Commands & Full API Self-Control Inside Any Chat** — Every character chat and multi-agent room supports configurable working directories (`work_dir`) and permissions (`danger-full-access` default, `workspace-write`, `read-only`), streaming real-time CLI tool cards (`COMMAND`, `READ`, `FILE_CHANGE`) and unrestricted `<vw_actions>` API invocations with live `/api/v1/events` SSE UI refresh.
- **Multi-Agent Arena (`/api/v1/rooms/*`)** — Heterogeneous agents (`codex`, `claude`, `grok`, `agy`, and SillyTavern character cards) conversing in the same room with `round_robin`, `natural` (`@mention` + talkativeness), `autonomous` multi-round, and `manual` (`Ask Next`) modes, plus automatic hydration of legacy SillyTavern `groups/*.json`.
- **Headless Agent Engine (`voidwaifu exec` & `voidwaifu rpc`)** — Codex-style NDJSON lifecycle streaming (`voidwaifu exec --json -c Seraphina -C /repo "prompt"`) and persistent stdio JSON-RPC 2.0 daemon (`voidwaifu rpc`) for external orchestrators.
- **Compromise-Resilient Zero-Knowledge Encrypted Cloud Sync** — Supports Google Drive (`appDataFolder` / folder), Google Cloud Storage (pure-Go RS256 Service Account JWT / OAuth2), and Local Mirror with Dual-Factor Root Key (64 MiB Argon2id + 256-bit `vwk1-...` offline Recovery Key), Post-Quantum Hybrid KEM (`ML-KEM-768` NIST FIPS 203 + `X25519`), One-Way HKDF Hash Ratchet Forward Secrecy, per-chunk `XChaCha20-Poly1305` AEAD, Padme length hiding, HMAC-SHA256 blinded remote object names, Ed25519 anti-rollback signed manifests, and isolated `secrets.json` domain encryption.
- **Vendored PocketAgent Drop-In Bridge** — Includes vendored `happy-shine/pocketagent` under `vendored/pocketagent/` with native 5th engine `voidwaifu` and Go process supervision (`voidwaifu pa ...`).
- **Porcelain Light Default UI + Compact Mobile Layout + 17 Languages (with RTL)** — Pure DOM construction (`0` `innerHTML`, `0` `localStorage`), 1-click Light/Obsidian Dark toggle persisted to `settings.json`, ultra-compact mobile layout dedicating >80% of vertical screen space to conversation content (collapsible header controls, single-row composer, slide-out drawers for Chat and Arena), and full 17-language SillyTavern-compatible i18n with automatic RTL layout for `ar-sa`.

---

## Quick Start

### Prerequisites

- **Go 1.26+** (to compile from source)
- At least one supported local CLI engine installed and authenticated in `PATH`:
  - `codex` (OpenAI Codex CLI)
  - `claude` (Claude Code CLI)
  - `agy` (Google Antigravity CLI)
  - `grok` (Grok CLI)

### Build & Run

```bash
git clone https://github.com/AotianNeo/VoidWaifu.git
cd VoidWaifu

# Build once and start immediately — skips recompiling automatically when code hasn't changed,
# and opens http://127.0.0.1:8000 in your browser automatically (like SillyTavern).
./start.sh
# On Windows:
# Start.bat
```

Or compile the single static binary manually:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o voidwaifu ./cmd/voidwaifu
./voidwaifu serve
```

VoidWaifu automatically opens `http://127.0.0.1:8000` in your default browser on desktop startup (respecting `browserLaunch.*` in `config.yaml`, and automatically suppressed in CI, containers, or headless Linux). Pass `--no-browser` (or `VOIDWAIFU_NO_BROWSER=1`) to run headless, `--browser chrome|firefox|edge|brave|safari` to pick a specific browser, or `./start.sh --rebuild` to force recompilation.

### Automatic SillyTavern Migration

On first startup, VoidWaifu scans standard local SillyTavern locations (`../SillyTavern`, `~/SillyTavern`, `~/Documents/SillyTavern`, `~/Desktop/SillyTavern`, `~/Library/Application Support/SillyTavern`, `~/.local/share/SillyTavern`, and `SILLYTAVERN_DIR`) and prompts whether to copy your data safely into VoidWaifu (your original SillyTavern folder is never modified):

```bash
# Skip startup prompt (for CI, containers, or daemons)
./voidwaifu serve --no-import-prompt

# Manually scan or import from any custom SillyTavern path anytime
./voidwaifu import-st --scan
./voidwaifu import-st --from /path/to/SillyTavern
```

---

## CLI Usage

```bash
# Start HTTP + SSE server and embedded Web UI
./voidwaifu serve --host 127.0.0.1 --port 8000 --data-root ./data

# Inspect detected local CLI engines and routing table
./voidwaifu engines

# Headless Codex-style single turn (NDJSON event stream + local workspace)
./voidwaifu exec --json -c Seraphina --provider agy -C /path/to/project "Check git status and summarize changes"

# Persistent JSON-RPC 2.0 stdio daemon for external agent frameworks
./voidwaifu rpc

# Manage multi-agent rooms, encrypted cloud sync, or vendored PocketAgent
./voidwaifu rooms list
./voidwaifu sync status
./voidwaifu pa status
```

---

## Measured Production Benchmarks

Measured on Apple Silicon (`darwin/arm64`, Go `1.26.3`, headless Chromium, `tests/voidwaifu-production-e2e.mjs`):

| Metric | Measured Result |
|---|---|
| Static zero-CGO binary size (`./voidwaifu`) | `11 MB` |
| Embedded Web UI bundle (`web/dist/*`, Brotli) | `53.59 KiB` (`16.9 ms` esbuild) |
| Warm server startup to `GET /api/v1/health` 200 OK | `74 ms` |
| First-run cold startup (with default card/world seeding) | `448 ms` |
| Browser first paint to interactive character list | `67 ms` |
| 1,500-message chat instant bottom paint | `78 ms` |
| 1,500-message chat full DOM hydration (zero truncation, native `Ctrl+F`) | `521 ms` |

---

## Development & Testing

```bash
# 1. Full Go unit & production acceptance test suite with race detector
go test -race -count=1 ./internal/... ./cmd/...

# 2. Rebuild embedded Web UI (requires Node.js + esbuild)
npm install
npm run build:web

# 3. Full 7-view real Chrome E2E & performance SLA acceptance suite
npm --prefix tests install
node tests/voidwaifu-production-e2e.mjs

# 4. Vendored PocketAgent test suite (34 test files / 318 tests)
cd vendored/pocketagent && npm ci && npx vitest run
```

---

## Docker

```bash
docker build -t voidwaifu:latest .
docker run --rm -p 8000:8000 -v "$(pwd)/data:/app/data" voidwaifu:latest
```

---

## Architecture Overview

```text
cmd/voidwaifu/        CLI entrypoint, flags, interactive SillyTavern migration prompt
internal/
  compat/             SillyTavern disk compat (PNG V1/V2/V3, JSONL O(1) append, World Info, Presets, Migration)
  config/             config.yaml + VOIDWAIFU_* / SILLYTAVERN_* environment loader
  llm/                100% CLI-engine-only drivers (codex, claude, grok, agy stream-json)
  engine/             Prompt builder, macro expansion, turn executor, headless exec & JSON-RPC 2.0
  agent/              Self-documented /api/v1/* spec, unrestricted <vw_actions> executor, live SSE EventBus
  multiagent/         Multi-agent room orchestrator + legacy SillyTavern groups/*.json hydration
  sync/               Zero-knowledge encrypted sync (Argon2id + ML-KEM-768 + X25519 + XChaCha20-Poly1305 + Ed25519)
  pocketagent/        Vendored PocketAgent bridge & Go process supervisor
  server/             HTTP + SSE server, Brotli/Gzip, ETag caching, CSRF/BasicAuth/Whitelist/CSP middleware
web/                  Zero-framework pure-DOM Web UI, 17 locales, embedded via go:embed
vendored/pocketagent/ Vendored happy-shine/pocketagent with native 5th engine "voidwaifu"
```

---

## License & Attributions

Licensed under the **GNU Affero General Public License v3.0** (`LICENSE`).
See `THIRD_PARTY_NOTICES.md` for upstream attributions including SillyTavern compatibility assets and vendored PocketAgent.
