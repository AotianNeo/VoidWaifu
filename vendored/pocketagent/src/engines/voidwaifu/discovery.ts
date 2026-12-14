import { execFile } from "node:child_process";
import { accessSync, constants, existsSync } from "node:fs";
import { delimiter, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import type { EngineCapabilities, ModelInfo } from "../types.js";

const execFileAsync = promisify(execFile);

const CACHE_TTL_MS = 15 * 60 * 1000; // 15 minutes
const cacheByKey = new Map<string, { caps: EngineCapabilities; fetchedAt: number }>();

const MODULE_DIR = dirname(fileURLToPath(import.meta.url));
// <repo>/vendor/pocketagent/{src|dist}/engines/voidwaifu -> 5 levels up is <repo>
const REPO_ROOT = resolve(MODULE_DIR, "../../../../..");

export const VOIDWAIFU_DEFAULT_MODEL_ID = "voidwaifu-default";

export interface VoidWaifuCharacterEntry {
  name: string;
  avatar?: string;
  description?: string;
}

export interface VoidWaifuPresetEntry {
  name: string;
  description?: string;
}

function isExecutableFile(candidate: string): boolean {
  if (!existsSync(candidate)) return false;
  try {
    accessSync(candidate, constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function findInPath(binaryName: string): string | undefined {
  const pathEnv = process.env.PATH ?? "";
  const exts = process.platform === "win32" ? ["", ".exe", ".cmd", ".bat"] : [""];
  for (const dir of pathEnv.split(delimiter)) {
    if (!dir) continue;
    for (const ext of exts) {
      const candidate = join(dir, `${binaryName}${ext}`);
      if (isExecutableFile(candidate)) return candidate;
    }
  }
  return undefined;
}

/**
 * Resolves the VoidWaifu CLI binary:
 * 1. Explicit path or custom `config.binary`
 * 2. Sibling repo root `./voidwaifu` (or cwd `./voidwaifu`)
 * 3. `PATH` lookup
 */
export function resolveVoidWaifuBinary(configuredBinary?: string): string {
  const raw = (configuredBinary ?? "").trim();
  const isDefaultName = !raw || raw === "voidwaifu" || raw === "voidwaifu.exe";
  const binNames = process.platform === "win32" ? ["voidwaifu.exe", "voidwaifu"] : ["voidwaifu"];

  // Explicit path (contains path separator): honor as-is (do not silently mask explicit config or test paths).
  if (raw && (raw.includes("/") || raw.includes("\\"))) {
    return raw;
  }

  // Non-default bare binary name configured by user: check PATH first, then return as-is.
  if (!isDefaultName) {
    return findInPath(raw) ?? raw;
  }

  // Optional environment override when running under VoidWaifu supervisor.
  const envBin = process.env.VOIDWAIFU_BINARY?.trim();
  if (envBin && isExecutableFile(envBin)) {
    return envBin;
  }

  // Check sibling repository root (./voidwaifu) and current working directory.
  const candidateDirs = [REPO_ROOT, process.cwd(), resolve(process.cwd(), "../..")];
  for (const dir of candidateDirs) {
    for (const name of binNames) {
      const candidate = join(dir, name);
      if (isExecutableFile(candidate)) return candidate;
    }
  }

  // Fall back to PATH lookup, or bare "voidwaifu".
  for (const name of binNames) {
    const found = findInPath(name);
    if (found) return found;
  }
  return raw || "voidwaifu";
}

/**
 * Parses `voidwaifu characters list` output (supports JSON array/object or plain text lines).
 */
export function parseVoidWaifuCharactersOutput(stdout: string): VoidWaifuCharacterEntry[] {
  const trimmed = stdout.trim();
  if (!trimmed) return [];

  if (trimmed.startsWith("[") || trimmed.startsWith("{")) {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      const list = Array.isArray(parsed)
        ? parsed
        : isRecord(parsed) && Array.isArray(parsed.characters)
          ? parsed.characters
          : [];
      const entries: VoidWaifuCharacterEntry[] = [];
      for (const item of list) {
        if (typeof item === "string" && item.trim()) {
          entries.push({ name: item.trim() });
        } else if (isRecord(item)) {
          const name = asString(item.name) ?? asString(item.avatar) ?? asString(item.file);
          if (!name) continue;
          entries.push({
            name,
            avatar: asString(item.avatar) ?? asString(item.file),
            description: asString(item.description) ?? asString(item.creator_notes),
          });
        }
      }
      return entries;
    } catch {
      // Fall through to plain-text parsing
    }
  }

  const entries: VoidWaifuCharacterEntry[] = [];
  for (const rawLine of trimmed.split("\n")) {
    const line = rawLine.trim();
    if (!line || /^(characters|name|total|no characters)/i.test(line) || /^[-=]+$/.test(line)) {
      continue;
    }
    const cleaned = line.replace(/^[-*•]\s*/, "").trim();
    if (!cleaned) continue;
    const paren = cleaned.match(/^(.+?)\s+\(([^)]+\.png)\)$/i);
    if (paren) {
      entries.push({ name: paren[1].trim(), avatar: paren[2].trim() });
    } else {
      const parts = cleaned.split(/\t+|\s{2,}/).map((p) => p.trim()).filter(Boolean);
      entries.push({
        name: parts[0],
        avatar: parts[1]?.endsWith(".png") ? parts[1] : undefined,
      });
    }
  }
  return entries;
}

/**
 * Parses `voidwaifu presets list` output (supports JSON array/object or plain text lines).
 */
export function parseVoidWaifuPresetsOutput(stdout: string): VoidWaifuPresetEntry[] {
  const trimmed = stdout.trim();
  if (!trimmed) return [];

  if (trimmed.startsWith("[") || trimmed.startsWith("{")) {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      const list = Array.isArray(parsed)
        ? parsed
        : isRecord(parsed) && Array.isArray(parsed.presets)
          ? parsed.presets
          : [];
      const entries: VoidWaifuPresetEntry[] = [];
      for (const item of list) {
        if (typeof item === "string" && item.trim()) {
          entries.push({ name: item.trim() });
        } else if (isRecord(item)) {
          const name = asString(item.name) ?? asString(item.id) ?? asString(item.file);
          if (!name) continue;
          entries.push({
            name,
            description: asString(item.description),
          });
        }
      }
      return entries;
    } catch {
      // Fall through to plain-text parsing
    }
  }

  const entries: VoidWaifuPresetEntry[] = [];
  for (const rawLine of trimmed.split("\n")) {
    const line = rawLine.trim();
    if (!line || /^(presets|name|total|no presets)/i.test(line) || /^[-=]+$/.test(line)) {
      continue;
    }
    const cleaned = line.replace(/^[-*•]\s*/, "").trim();
    if (cleaned) {
      entries.push({ name: cleaned.split(/\t+|\s{2,}/)[0] });
    }
  }
  return entries;
}

async function queryList(binary: string, subcommand: "characters" | "presets", dataRoot?: string): Promise<string> {
  const baseArgs = dataRoot ? ["--data-root", dataRoot, subcommand, "list"] : [subcommand, "list"];
  try {
    const { stdout } = await execFileAsync(binary, [...baseArgs, "--json"], { timeout: 5000 });
    if (stdout.trim()) return stdout;
  } catch {
    // Fall back to plain listing without --json
  }
  try {
    const { stdout } = await execFileAsync(binary, baseArgs, { timeout: 5000 });
    return stdout;
  } catch {
    return "";
  }
}

export function clearVoidWaifuDiscoveryCache(): void {
  cacheByKey.clear();
}

export async function discoverVoidWaifuCapabilities(
  binary: string = "voidwaifu",
  customModels: ModelInfo[] = [],
  forceRefresh: boolean = false,
  opts?: { dataRoot?: string; configuredModel?: string },
): Promise<EngineCapabilities> {
  const resolvedBin = resolveVoidWaifuBinary(binary);
  const cacheKey = `${resolvedBin}\0${opts?.dataRoot ?? ""}\0${opts?.configuredModel ?? ""}\0${customModels.map((m) => m.id).join(",")}`;
  const now = Date.now();
  const cached = cacheByKey.get(cacheKey);
  if (!forceRefresh && cached && now - cached.fetchedAt < CACHE_TTL_MS) {
    return cached.caps;
  }

  const [charsOut, presetsOut] = await Promise.all([
    queryList(resolvedBin, "characters", opts?.dataRoot),
    queryList(resolvedBin, "presets", opts?.dataRoot),
  ]);

  const characters = parseVoidWaifuCharactersOutput(charsOut);
  const presets = parseVoidWaifuPresetsOutput(presetsOut);

  const models: ModelInfo[] = [];
  const seen = new Set<string>();
  const addModel = (m: ModelInfo) => {
    if (!m.id || seen.has(m.id)) return;
    seen.add(m.id);
    models.push(m);
  };

  for (const cm of customModels) {
    addModel({ ...cm });
  }

  if (opts?.configuredModel) {
    addModel({
      id: opts.configuredModel,
      label: opts.configuredModel,
      description: "Configured VoidWaifu model",
      isDefault: true,
    });
  }

  for (const ch of characters) {
    const key = ch.avatar || ch.name;
    addModel({
      id: `character:${key}`,
      label: `Character: ${ch.name}`,
      description: ch.avatar && ch.avatar !== ch.name ? ch.avatar : ch.description ?? "VoidWaifu character card",
    });
  }

  for (const preset of presets) {
    addModel({
      id: `preset:${preset.name}`,
      label: `Preset: ${preset.name}`,
      description: preset.description ?? "VoidWaifu OpenAI preset",
    });
  }

  // Graceful fallback when VoidWaifu binary is not yet built or data directory has no cards/presets yet.
  if (models.length === 0) {
    addModel({
      id: VOIDWAIFU_DEFAULT_MODEL_ID,
      label: "VoidWaifu Default",
      description: "Active SillyTavern-compatible preset & character",
      isDefault: true,
    });
  } else if (!models.some((m) => m.isDefault)) {
    models[0].isDefault = true;
  }

  const caps: EngineCapabilities = {
    models,
    efforts: [],
    supportsEffort: false,
    supportsCustomModel: true,
  };

  cacheByKey.set(cacheKey, { caps, fetchedAt: now });
  return caps;
}

function asString(value: unknown): string | undefined {
  return typeof value === "string" && value.trim().length > 0 ? value.trim() : undefined;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}
