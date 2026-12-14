# Third-Party Notices & Attributions

VoidWaifu is licensed under the GNU Affero General Public License v3.0 (`LICENSE`).
It builds upon and maintains compatibility with the following open-source projects:

1. **SillyTavern** (`https://github.com/SillyTavern/SillyTavern`) — GNU Affero General Public License v3.0 (AGPL-3.0)
   - Disk format compatibility specifications (V1/V2/V3 PNG Character Cards, World Info lorebooks, OpenAI Presets, `.jsonl` chat transcripts, `groups/*.json`).
   - Default sample assets under `default/content/` (`default_Seraphina.png`, `Eldoria.json`, default preset templates).

2. **PocketAgent** (`https://github.com/happy-shine/pocketagent`)
   - Vendored under `vendored/pocketagent/` (see `vendored/pocketagent/VENDORED_UPSTREAM.json` for pinned upstream commit metadata).

3. **Go Dependencies** (see `go.mod`)
   - `github.com/andybalholm/brotli` (MIT)
   - `golang.org/x/crypto` & `golang.org/x/image` (BSD-3-Clause)
   - `gopkg.in/yaml.v3` (MIT / Apache-2.0)
