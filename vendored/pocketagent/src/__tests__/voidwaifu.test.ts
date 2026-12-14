import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import pino from "pino";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { parseConfig, resolveBots } from "../config/loader.js";
import { VoidWaifuEngineAdapter } from "../engines/voidwaifu/adapter.js";
import {
  clearVoidWaifuDiscoveryCache,
  discoverVoidWaifuCapabilities,
  parseVoidWaifuCharactersOutput,
  parseVoidWaifuPresetsOutput,
} from "../engines/voidwaifu/discovery.js";
import {
  buildVoidWaifuExecArgs,
  decodeVoidWaifuSessionId,
  encodeVoidWaifuSessionId,
  parseVoidWaifuJsonLine,
  VoidWaifuEventMapper,
} from "../engines/voidwaifu/parser.js";
import type { EngineEvent, EngineRuntimeConfig } from "../engines/types.js";
import { SessionManager } from "../sessions/manager.js";
import type { Session } from "../sessions/types.js";

const log = pino({ level: "silent" });

describe("VoidWaifu config backward compatibility & schema", () => {
  it("loads existing legacy PocketAgent config.yaml without voidwaifu and keeps default engine claude", () => {
    const legacyYaml = `
gateway:
  port: 18790
  dataDir: "~/.pocketagent"
bots:
  - name: "legacy-bot"
    channel: telegram
    token: "12345:LEGACY_TOKEN"
`;
    const cfg = parseConfig(legacyYaml);
    expect(cfg.engines.default).toBe("claude");
    expect(cfg.engines.voidwaifu.binary).toBe("voidwaifu");
    expect(cfg.engines.voidwaifu.worlds).toEqual([]);
    expect(cfg.engines.voidwaifu.extraArgs).toEqual([]);

    const bots = resolveBots(cfg);
    expect(bots).toHaveLength(1);
    expect(bots[0].engine).toBe("claude");
  });

  it("loads explicit voidwaifu config with character, preset, worlds, and dataRoot", () => {
    const yaml = `
defaultEngine: voidwaifu
engines:
  voidwaifu:
    binary: "/opt/bin/voidwaifu"
    dataRoot: "/var/data/st"
    character: "Seraphina"
    preset: "Creative-RP"
    worlds:
      - "Aethelgard"
      - "MagicSystem"
    provider: "deepseek"
    model: "deepseek-reasoner"
    baseUrl: "https://api.deepseek.com/v1"
    extraArgs:
      - "--temperature"
      - "0.8"
bots:
  - name: "rp-bot"
    channel: telegram
    token: "55555:RP_TOKEN"
    engine: voidwaifu
`;
    const cfg = parseConfig(yaml);
    expect(cfg.defaultEngine).toBe("voidwaifu");
    expect(cfg.engines.default).toBe("voidwaifu");
    expect(cfg.engines.voidwaifu).toMatchObject({
      binary: "/opt/bin/voidwaifu",
      dataRoot: "/var/data/st",
      character: "Seraphina",
      preset: "Creative-RP",
      worlds: ["Aethelgard", "MagicSystem"],
      provider: "deepseek",
      model: "deepseek-reasoner",
      baseUrl: "https://api.deepseek.com/v1",
      extraArgs: ["--temperature", "0.8"],
    });

    const bots = resolveBots(cfg);
    expect(bots).toHaveLength(1);
    expect(bots[0].engine).toBe("voidwaifu");
    expect(bots[0].model).toBe("deepseek-reasoner");
  });

  it("wires setEngineSessionId and getEngineSessionId for voidwaifu in SessionManager", () => {
    const sm = new SessionManager();
    const s = sm.resolve({ chatId: "chat-1", channelType: "telegram", defaultEngine: "voidwaifu" });
    sm.setEngineSessionId(s.sessionId, "voidwaifu", "Seraphina::2026-12-14@18h40m00s.jsonl");
    expect(sm.getEngineSessionId(s.sessionId, "voidwaifu")).toBe("Seraphina::2026-12-14@18h40m00s.jsonl");
    expect(s.voidwaifuSessionId).toBe("Seraphina::2026-12-14@18h40m00s.jsonl");
  });
});

describe("VoidWaifu parser & CLI argument builder", () => {
  it("builds exact CLI args for voidwaifu exec --json with stdin prompt marker", () => {
    const { cmd, args } = buildVoidWaifuExecArgs({
      binary: "/usr/local/bin/voidwaifu",
      dataRoot: "/data/st",
      character: "Seraphina",
      chatFile: "2026-12-14@18h40m00s.jsonl",
      preset: "Default",
      worlds: ["LoreA", "LoreB"],
      provider: "openai",
      model: "gpt-4o",
      baseUrl: "https://api.example.com/v1",
      ephemeral: true,
      user: "default-user",
      persona: "Traveler",
      extraArgs: ["--max-tokens", "512"],
    });

    expect(cmd).toBe("/usr/local/bin/voidwaifu");
    expect(args).toEqual([
      "exec",
      "--json",
      "--data-root", "/data/st",
      "--character", "Seraphina",
      "--chat", "2026-12-14@18h40m00s.jsonl",
      "--preset", "Default",
      "--world", "LoreA",
      "--world", "LoreB",
      "--provider", "openai",
      "--model", "gpt-4o",
      "--base-url", "https://api.example.com/v1",
      "--ephemeral",
      "--user", "default-user",
      "--persona", "Traveler",
      "--max-tokens", "512",
      "-",
    ]);
  });

  it("encodes and decodes character::chat_file session IDs cleanly", () => {
    const encoded = encodeVoidWaifuSessionId("Seraphina", "2026-12-14@18h40m00s.jsonl");
    expect(encoded).toBe("Seraphina::2026-12-14@18h40m00s.jsonl");
    expect(decodeVoidWaifuSessionId(encoded)).toEqual({
      character: "Seraphina",
      chatFile: "2026-12-14@18h40m00s.jsonl",
    });
    expect(decodeVoidWaifuSessionId("standalone.jsonl")).toEqual({
      chatFile: "standalone.jsonl",
    });
  });

  it("maps realistic VoidWaifu NDJSON lifecycle events into EngineEvents", () => {
    const mapper = new VoidWaifuEventMapper();
    const lines = [
      JSON.stringify({
        type: "engine.started",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:00Z",
        data: { provider: "deepseek", model: "deepseek-reasoner" },
      }),
      JSON.stringify({
        type: "context.loaded",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:01Z",
        data: { character: "Seraphina", chat_file: "2026-12-14@18h40m00s.jsonl" },
      }),
      JSON.stringify({ type: "turn.started", turn_id: "turn-1", timestamp: "2026-12-14T10:00:01Z" }),
      JSON.stringify({
        type: "item.delta",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:02Z",
        data: { reasoning: "Thinking about the tavern..." },
      }),
      JSON.stringify({
        type: "item.delta",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:02Z",
        data: { reasoning: "Still thinking..." },
      }),
      JSON.stringify({
        type: "item.delta",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:03Z",
        data: { content: "Welcome back, " },
      }),
      JSON.stringify({
        type: "item.delta",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:03Z",
        data: { content: "traveler." },
      }),
      JSON.stringify({
        type: "session.saved",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:04Z",
        data: { character: "Seraphina", chat_file: "2026-12-14@18h40m00s.jsonl" },
      }),
      JSON.stringify({
        type: "item.completed",
        turn_id: "turn-1",
        timestamp: "2026-12-14T10:00:04Z",
        data: { content: "Welcome back, traveler." },
      }),
    ];

    const events: EngineEvent[] = [];
    for (const line of lines) {
      const parsed = parseVoidWaifuJsonLine(line);
      expect(parsed).not.toBeNull();
      events.push(...mapper.map(parsed!));
    }

    expect(events).toEqual([
      { type: "thinking_started" },
      { type: "text", text: "Welcome back, " },
      { type: "text", text: "traveler." },
      { type: "session_started", sessionId: "Seraphina::2026-12-14@18h40m00s.jsonl" },
      { type: "result", result: "Welcome back, traveler.", isError: false },
    ]);
    expect(mapper.getMetadata()).toMatchObject({
      turnId: "turn-1",
      character: "Seraphina",
      chatFile: "2026-12-14@18h40m00s.jsonl",
      sessionId: "Seraphina::2026-12-14@18h40m00s.jsonl",
    });
  });

  it("maps error events cleanly", () => {
    const mapper = new VoidWaifuEventMapper();
    const events = mapper.map({
      type: "error",
      data: { message: "Character card not found" },
    });
    expect(events).toEqual([
      { type: "error", message: "Character card not found" },
      { type: "result", result: "Character card not found", isError: true },
    ]);
  });
});

describe("VoidWaifu discovery", () => {
  beforeEach(() => clearVoidWaifuDiscoveryCache());

  it("parses JSON and plain-text outputs for characters and presets", () => {
    expect(parseVoidWaifuCharactersOutput('[{"name":"Seraphina","avatar":"Seraphina.png"}]')).toEqual([
      { name: "Seraphina", avatar: "Seraphina.png", description: undefined },
    ]);
    expect(parseVoidWaifuCharactersOutput("- Alice (Alice.png)\n- Bob\n")).toEqual([
      { name: "Alice", avatar: "Alice.png" },
      { name: "Bob", avatar: undefined },
    ]);
    expect(parseVoidWaifuPresetsOutput('{"presets":["Default","Creative"]}')).toEqual([
      { name: "Default" },
      { name: "Creative" },
    ]);
    expect(parseVoidWaifuPresetsOutput("Presets:\n  * Storytelling\n  * Precise\n")).toEqual([
      { name: "Storytelling" },
      { name: "Precise" },
    ]);
  });

  it("falls back gracefully when voidwaifu binary does not exist", async () => {
    const caps = await discoverVoidWaifuCapabilities("/nonexistent/voidwaifu-binary", [], true);
    expect(caps.supportsCustomModel).toBe(true);
    expect(caps.models.length).toBeGreaterThan(0);
    expect(caps.models[0].isDefault).toBe(true);
  });
});

describe("VoidWaifuEngineAdapter end-to-end", () => {
  let testDir: string;
  let fakeBin: string;
  let logFile: string;

  const FAKE_VOIDWAIFU = `#!/usr/bin/env node
const fs = require("node:fs");
const args = process.argv.slice(2);
const logFile = process.env.FAKE_VW_LOG;

if (args.includes("characters") && args.includes("list")) {
  console.log(JSON.stringify([{ name: "Seraphina", avatar: "Seraphina.png" }]));
  process.exit(0);
}
if (args.includes("presets") && args.includes("list")) {
  console.log(JSON.stringify([{ name: "Default" }]));
  process.exit(0);
}

let stdin = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => { stdin += chunk; });
process.stdin.on("end", () => {
  if (logFile) {
    fs.appendFileSync(logFile, JSON.stringify({ args, stdin }) + "\\n");
  }
  const ephemeral = args.includes("--ephemeral");
  const charIdx = args.indexOf("--character");
  const character = charIdx >= 0 ? args[charIdx + 1] : "Seraphina";
  const chatIdx = args.indexOf("--chat");
  const chatFile = chatIdx >= 0 ? args[chatIdx + 1] : "2026-12-14@18h40m00s.jsonl";

  const emit = (obj) => process.stdout.write(JSON.stringify(obj) + "\\n");
  emit({ type: "engine.started", turn_id: "t-1", data: { provider: "openai", model: "gpt-4o" } });
  emit({ type: "context.loaded", turn_id: "t-1", data: { character, chat_file: chatFile } });
  emit({ type: "turn.started", turn_id: "t-1" });
  emit({ type: "item.delta", turn_id: "t-1", data: { reasoning: "Drafting reply..." } });
  const reply = ephemeral ? "Ephemeral answer to: " + stdin : "Hello from " + character + ": " + stdin;
  emit({ type: "item.delta", turn_id: "t-1", data: { content: reply.slice(0, 10) } });
  emit({ type: "item.delta", turn_id: "t-1", data: { content: reply.slice(10) } });
  if (!ephemeral) {
    emit({ type: "session.saved", turn_id: "t-1", data: { character, chat_file: chatFile } });
  }
  emit({ type: "item.completed", turn_id: "t-1", data: { content: reply } });
});
`;

  function makeSession(overrides: Partial<Session> = {}): Session {
    return {
      sessionId: "sess-vw-1",
      chatId: "chat-42",
      channelType: "telegram",
      activeEngine: "voidwaifu",
      createdAt: Date.now(),
      lastActiveAt: Date.now(),
      isActive: true,
      sessionNum: 1,
      turns: [],
      ...overrides,
    };
  }

  function makeConfig(binary: string): EngineRuntimeConfig {
    return {
      type: "voidwaifu",
      binary,
      model: "gpt-4o",
      extraArgs: [],
      maxProcesses: 4,
      idleTimeoutMs: 60000,
      workspaceDir: join(testDir, "workspaces"),
      apiPort: 18790,
      agentsDir: join(testDir, "agents"),
      voidwaifu: {
        dataRoot: join(testDir, "st-data"),
        character: "Seraphina",
        preset: "Default",
        worlds: ["LoreBook1"],
        provider: "openai",
      },
    };
  }

  beforeEach(() => {
    clearVoidWaifuDiscoveryCache();
    testDir = mkdtempSync(join(tmpdir(), "pa-voidwaifu-test-"));
    fakeBin = join(testDir, "voidwaifu");
    logFile = join(testDir, "calls.jsonl");
    writeFileSync(fakeBin, FAKE_VOIDWAIFU);
    chmodSync(fakeBin, 0o755);
    process.env.FAKE_VW_LOG = logFile;
  });

  afterEach(() => {
    delete process.env.FAKE_VW_LOG;
    rmSync(testDir, { recursive: true, force: true });
  });

  it("streams live events, binds session.voidwaifuSessionId, and resumes the .jsonl chat on turn 2", async () => {
    const adapter = new VoidWaifuEngineAdapter(makeConfig(fakeBin), log);
    const session = makeSession();

    const turn1Events: EngineEvent[] = [];
    for await (const ev of adapter.sendMessage(session, "Hi there!", "bot-1")) {
      turn1Events.push(ev);
    }

    expect(session.voidwaifuSessionId).toBe("Seraphina::2026-12-14@18h40m00s.jsonl");
    expect(turn1Events.some((e) => e.type === "thinking_started")).toBe(true);
    expect(turn1Events.filter((e) => e.type === "text").map((e) => e.text).join("")).toBe(
      "Hello from Seraphina: Hi there!",
    );
    expect(turn1Events.some((e) => e.type === "session_started" && e.sessionId === "Seraphina::2026-12-14@18h40m00s.jsonl")).toBe(true);
    expect(turn1Events.at(-1)).toEqual({
      type: "result",
      result: "Hello from Seraphina: Hi there!",
      isError: false,
    });

    // Turn 2: should pass --chat 2026-12-14@18h40m00s.jsonl and --character Seraphina
    const turn2Events: EngineEvent[] = [];
    for await (const ev of adapter.sendMessage(session, "Follow up", "bot-1")) {
      turn2Events.push(ev);
    }
    expect(turn2Events.at(-1)).toEqual({
      type: "result",
      result: "Hello from Seraphina: Follow up",
      isError: false,
    });

    const calls = readFileSync(logFile, "utf-8").trim().split("\n").map((l) => JSON.parse(l));
    expect(calls).toHaveLength(2);
    expect(calls[0].args).toContain("--data-root");
    expect(calls[0].args).toContain("--character");
    expect(calls[0].args).toContain("Seraphina");
    expect(calls[0].args).not.toContain("--chat");
    expect(calls[0].args.at(-1)).toBe("-");
    expect(calls[0].stdin).toBe("Hi there!");

    expect(calls[1].args).toContain("--chat");
    expect(calls[1].args).toContain("2026-12-14@18h40m00s.jsonl");
    expect(calls[1].stdin).toBe("Follow up");

    await adapter.shutdown();
  });

  it("hands over context when switching from claude to voidwaifu", async () => {
    const adapter = new VoidWaifuEngineAdapter(makeConfig(fakeBin), log);
    const session = makeSession({
      lastEngine: "claude",
      turns: [
        { id: "u1", ts: Date.now(), role: "user", engine: "claude", text: "Remember the secret code 42." },
        { id: "a1", ts: Date.now(), role: "assistant", engine: "claude", text: "Noted: secret code 42." },
      ],
    });

    for await (const _ev of adapter.sendMessage(session, "What was the code?", "bot-1")) {
      // consume stream
    }

    const calls = readFileSync(logFile, "utf-8").trim().split("\n").map((l) => JSON.parse(l));
    expect(calls[0].stdin).toContain("[Context Handover Notice]");
    expect(calls[0].stdin).toContain("secret code 42");
    expect(calls[0].stdin).toContain("What was the code?");

    await adapter.shutdown();
  });

  it("runs forkAndAsk with --ephemeral without polluting session.voidwaifuSessionId", async () => {
    const adapter = new VoidWaifuEngineAdapter(makeConfig(fakeBin), log);
    const session = makeSession({
      voidwaifuSessionId: "Seraphina::existing-chat.jsonl",
    });

    const events: EngineEvent[] = [];
    for await (const ev of adapter.forkAndAsk(session, "Quick side question", "bot-1")) {
      events.push(ev);
    }

    expect(session.voidwaifuSessionId).toBe("Seraphina::existing-chat.jsonl");
    expect(events.some((e) => e.type === "session_started")).toBe(false);
    expect(events.at(-1)).toEqual({
      type: "result",
      result: "Ephemeral answer to: Quick side question",
      isError: false,
    });

    const calls = readFileSync(logFile, "utf-8").trim().split("\n").map((l) => JSON.parse(l));
    expect(calls).toHaveLength(1);
    expect(calls[0].args).toContain("--ephemeral");
    expect(calls[0].args).toContain("--chat");
    expect(calls[0].args).toContain("existing-chat.jsonl");

    await adapter.shutdown();
  });

  it("discovers characters and presets from the voidwaifu binary", async () => {
    const adapter = new VoidWaifuEngineAdapter(makeConfig(fakeBin), log);
    const caps = await adapter.getCapabilities(true);
    expect(caps.supportsCustomModel).toBe(true);
    expect(caps.models.some((m) => m.id === "gpt-4o")).toBe(true);
    expect(caps.models.some((m) => m.id === "character:Seraphina.png")).toBe(true);
    expect(caps.models.some((m) => m.id === "preset:Default")).toBe(true);
  });
});
