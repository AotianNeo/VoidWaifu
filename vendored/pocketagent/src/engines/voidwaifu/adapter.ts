import { spawn } from "node:child_process";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { createInterface } from "node:readline";
import type { Logger } from "pino";
import type { Session } from "../../sessions/types.js";
import { buildContextHandoverPrimer, getDeltaTurnsForEngine } from "../../sessions/handover.js";
import { markMemorySeen, sessionMemorySnapshot, takeMemoryUpdate } from "../../memory/prompt.js";
import { buildSystemPromptParts, prioritizeSystemPromptParts } from "../prompt.js";
import { handleProcessErrors } from "../process-errors.js";
import type {
  BotIdentity,
  EngineAdapter,
  EngineCapabilities,
  EngineEvent,
  EngineProcess,
  EngineRuntimeConfig,
} from "../types.js";
import {
  discoverVoidWaifuCapabilities,
  resolveVoidWaifuBinary,
  VOIDWAIFU_DEFAULT_MODEL_ID,
} from "./discovery.js";
import {
  buildVoidWaifuExecArgs,
  decodeVoidWaifuSessionId,
  parseVoidWaifuJsonLine,
  VoidWaifuEventMapper,
} from "./parser.js";

const MAX_STDERR_LENGTH = 4000;

export class VoidWaifuEngineAdapter implements EngineAdapter {
  readonly type = "voidwaifu" as const;

  private processes = new Map<string, EngineProcess>();
  private interrupted = new Set<string>();
  private config: EngineRuntimeConfig;
  private log: Logger;

  constructor(config: EngineRuntimeConfig, log: Logger) {
    this.config = config;
    this.log = log.child({ module: "voidwaifu-engine-adapter" });
  }

  async getCapabilities(forceRefresh?: boolean): Promise<EngineCapabilities> {
    return discoverVoidWaifuCapabilities(
      this.config.binary,
      this.config.customModels,
      forceRefresh,
      {
        dataRoot: this.config.voidwaifu?.dataRoot,
        configuredModel: this.config.model,
      },
    );
  }

  acquire(session: Session, botId: string, _botExtraArgs?: string[], _identity?: BotIdentity): EngineProcess {
    const existing = this.processes.get(session.sessionId);
    if (existing) {
      this.resetIdleTimer(session.sessionId);
      return existing;
    }

    if (this.processes.size >= this.config.maxProcesses) {
      this.evictOldest();
    }

    const safeChatId = session.chatId.replace(/[^a-zA-Z0-9_-]/g, "_");
    const sessionDir = join(
      this.config.workspaceDir,
      botId,
      `${safeChatId}_${session.workspaceId ?? session.sessionId}`,
    );
    mkdirSync(sessionDir, { recursive: true });

    const ep: EngineProcess = {
      sessionId: session.sessionId,
      engineType: "voidwaifu",
      engineSessionId: session.voidwaifuSessionId,
      busy: false,
      lastActiveAt: Date.now(),
      workspaceDir: sessionDir,
    };

    this.processes.set(session.sessionId, ep);
    this.scheduleIdle(session.sessionId);
    return ep;
  }

  async *sendMessage(
    session: Session,
    text: string,
    botId: string,
    botExtraArgs?: string[],
    identity?: BotIdentity,
  ): AsyncGenerator<EngineEvent> {
    const ep = this.acquire(session, botId, botExtraArgs, identity);
    ep.busy = true;
    ep.lastActiveAt = Date.now();
    this.clearIdleTimer(session.sessionId);
    this.interrupted.delete(session.sessionId);

    try {
      yield* this.runTurn(session, ep, text, botId, botExtraArgs, identity);
    } finally {
      this.interrupted.delete(session.sessionId);
      ep.process = undefined;
      ep.busy = false;
      ep.lastActiveAt = Date.now();
      this.scheduleIdle(session.sessionId);
    }
  }

  async *forkAndAsk(
    session: Session,
    question: string,
    botId: string,
    botExtraArgs?: string[],
  ): AsyncGenerator<EngineEvent> {
    const ep = this.acquire(session, botId, botExtraArgs);
    const { character, chatFile, preset, model } = this.resolveTargetSelection(session);
    const binary = resolveVoidWaifuBinary(this.config.binary);

    const spawnCmd = buildVoidWaifuExecArgs({
      binary,
      dataRoot: this.config.voidwaifu?.dataRoot,
      character,
      chatFile,
      preset,
      worlds: this.config.voidwaifu?.worlds,
      provider: this.config.voidwaifu?.provider,
      model,
      baseUrl: this.config.voidwaifu?.baseUrl,
      ephemeral: true,
      extraArgs: [...this.config.extraArgs, ...(botExtraArgs ?? [])],
    });

    this.log.info(
      { sessionId: session.sessionId, character, chatFile, preset, model, ephemeral: true },
      "Spawning ephemeral VoidWaifu forkAndAsk process",
    );

    const proc = spawn(spawnCmd.cmd, spawnCmd.args, {
      stdio: ["pipe", "pipe", "pipe"],
      cwd: ep.workspaceDir,
      env: { ...process.env, POCKETAGENT_SESSION_ID: session.sessionId },
    });

    let stderr = "";
    proc.stderr?.on("data", (chunk: Buffer) => {
      stderr = (stderr + chunk.toString()).slice(-MAX_STDERR_LENGTH);
    });

    const exited = new Promise<{ code: number | null; spawnError?: Error }>((resolve) => {
      proc.once("error", (err) => resolve({ code: null, spawnError: err }));
      proc.once("close", (code) => resolve({ code }));
    });
    handleProcessErrors(proc, this.log, session.sessionId);

    if (proc.stdin) {
      proc.stdin.write(question);
      proc.stdin.end();
    }

    const mapper = new VoidWaifuEventMapper();
    let sawResult = false;
    const rl = createInterface({ input: proc.stdout!, crlfDelay: Infinity });

    try {
      for await (const line of rl) {
        const jsonEvent = parseVoidWaifuJsonLine(line);
        if (!jsonEvent) continue;
        for (const ev of mapper.map(jsonEvent)) {
          // Ephemeral side questions never mutate session.voidwaifuSessionId
          if (ev.type === "session_started") continue;
          if (ev.type === "result") sawResult = true;
          yield ev;
        }
      }

      const { code, spawnError } = await exited;
      if (sawResult) return;

      if (spawnError || code !== 0) {
        const detail = spawnError ? spawnError.message : stderr.trim().split("\n").slice(-3).join("\n");
        const message = `VoidWaifu ephemeral query exited${code !== null ? ` with code ${code}` : ""}${detail ? `: ${detail}` : ""}`;
        yield { type: "error", message };
        yield { type: "result", result: message, isError: true };
      } else {
        yield { type: "result", isError: false };
      }
    } finally {
      rl.close();
      if (proc.exitCode === null && proc.signalCode === null) proc.kill("SIGTERM");
    }
  }

  private async *runTurn(
    session: Session,
    ep: EngineProcess,
    text: string,
    botId: string,
    botExtraArgs?: string[],
    identity?: BotIdentity,
  ): AsyncGenerator<EngineEvent> {
    const resumeSessionId = session.voidwaifuSessionId;
    const prevMemorySeen = session.memorySeen?.voidwaifu;
    const memory = sessionMemorySnapshot(this.config.memoryDir, botId, session);

    const systemParts = buildSystemPromptParts({
      agentsDir: this.config.agentsDir,
      botId,
      apiPort: this.config.apiPort,
      chatId: session.chatId,
      channelType: session.channelType,
      isGroup: Boolean(session.isGroup),
      identity,
      backgroundJobs: this.config.backgroundJobs,
      steer: false,
      memory,
    });
    if (systemParts.length > 0) {
      const prioritized = prioritizeSystemPromptParts(systemParts).join("\n\n---\n\n");
      writeFileSync(join(ep.workspaceDir, "AGENTS.md"), prioritized);
    }

    let fullPrompt = text;
    if (!resumeSessionId) {
      markMemorySeen(session, "voidwaifu", memory);
      if (session.turns && session.turns.length > 0) {
        const primer = buildContextHandoverPrimer(session, "voidwaifu", ep.workspaceDir);
        if (primer) {
          fullPrompt = `${primer}\n\n${text}`;
        }
      }
    } else if (session.lastEngine && session.lastEngine !== "voidwaifu") {
      const deltaTurns = getDeltaTurnsForEngine(session, "voidwaifu");
      if (deltaTurns.length > 0) {
        const deltaLines = deltaTurns.map(
          (t) => `[${t.role === "assistant" ? `Assistant (${t.engine})` : "User"}]: ${t.text}`,
        );
        fullPrompt = `[Context Update while you were away]\n${deltaLines.join("\n")}\n\n${text}`;
      }
    }

    const memoryUpdate = takeMemoryUpdate(this.config.memoryDir, botId, session, "voidwaifu");
    if (memoryUpdate) {
      fullPrompt = `${memoryUpdate}\n\n${fullPrompt}`;
    }

    const { character, chatFile, preset, model } = this.resolveTargetSelection(session);
    const binary = resolveVoidWaifuBinary(this.config.binary);

    const spawnCmd = buildVoidWaifuExecArgs({
      binary,
      dataRoot: this.config.voidwaifu?.dataRoot,
      character,
      chatFile,
      preset,
      worlds: this.config.voidwaifu?.worlds,
      provider: this.config.voidwaifu?.provider,
      model,
      baseUrl: this.config.voidwaifu?.baseUrl,
      extraArgs: [...this.config.extraArgs, ...(botExtraArgs ?? [])],
    });

    this.log.info(
      { sessionId: session.sessionId, binary, character, chatFile, preset, model },
      "Spawning VoidWaifu turn process",
    );

    const proc = spawn(spawnCmd.cmd, spawnCmd.args, {
      stdio: ["pipe", "pipe", "pipe"],
      cwd: ep.workspaceDir,
      env: { ...process.env, POCKETAGENT_SESSION_ID: session.sessionId },
    });
    ep.process = proc;

    let stderr = "";
    proc.stderr?.on("data", (chunk: Buffer) => {
      stderr = (stderr + chunk.toString()).slice(-MAX_STDERR_LENGTH);
    });

    const exited = new Promise<{ code: number | null; spawnError?: Error }>((resolve) => {
      proc.once("error", (err) => resolve({ code: null, spawnError: err }));
      proc.once("close", (code) => resolve({ code }));
    });
    handleProcessErrors(proc, this.log, session.sessionId);

    if (proc.stdin) {
      proc.stdin.write(fullPrompt);
      proc.stdin.end();
    }

    const mapper = new VoidWaifuEventMapper();
    let sawResult = false;
    const rl = createInterface({ input: proc.stdout!, crlfDelay: Infinity });

    try {
      for await (const line of rl) {
        const jsonEvent = parseVoidWaifuJsonLine(line);
        if (!jsonEvent) continue;

        for (const ev of mapper.map(jsonEvent)) {
          if (ev.type === "session_started") {
            const changed = ev.sessionId !== session.voidwaifuSessionId;
            session.voidwaifuSessionId = ev.sessionId;
            ep.engineSessionId = ev.sessionId;
            if (!changed) continue;
          }
          if (ev.type === "result") sawResult = true;
          yield ev;
        }
      }

      const { code, spawnError } = await exited;
      if (sawResult) return;

      if (this.interrupted.has(session.sessionId)) {
        yield { type: "result", result: "(Interrupted)", isError: false };
        return;
      }

      if (spawnError || code !== 0) {
        if (!resumeSessionId && !session.voidwaifuSessionId && session.memorySeen) {
          if (prevMemorySeen === undefined) delete session.memorySeen.voidwaifu;
          else session.memorySeen.voidwaifu = prevMemorySeen;
        }
        const detail = spawnError ? spawnError.message : stderr.trim().split("\n").slice(-3).join("\n");
        const message = `VoidWaifu exited${code !== null ? ` with code ${code}` : ""}${detail ? `: ${detail}` : ""}`;
        yield { type: "error", message };
        yield { type: "result", result: message, isError: true };
      } else {
        yield { type: "result", isError: false };
      }
    } finally {
      rl.close();
      if (proc.exitCode === null && proc.signalCode === null) proc.kill("SIGTERM");
    }
  }

  private resolveTargetSelection(session: Session): {
    character?: string;
    chatFile?: string;
    preset?: string;
    model?: string;
  } {
    const decoded = decodeVoidWaifuSessionId(session.voidwaifuSessionId);
    let character = decoded.character ?? this.config.voidwaifu?.character;
    const chatFile = decoded.chatFile;
    let preset = this.config.voidwaifu?.preset;

    const selected = session.engineModels?.voidwaifu ?? session.model;
    let model = this.config.model;

    if (selected) {
      if (selected.startsWith("character:")) {
        const ch = selected.slice("character:".length).trim();
        if (ch) character = ch;
      } else if (selected.startsWith("preset:")) {
        const pr = selected.slice("preset:".length).trim();
        if (pr) preset = pr;
      } else if (selected !== VOIDWAIFU_DEFAULT_MODEL_ID) {
        model = selected;
      }
    }

    if (model === VOIDWAIFU_DEFAULT_MODEL_ID) {
      model = undefined;
    }

    return { character, chatFile, preset, model };
  }

  sendControl(sessionId: string, request: Record<string, unknown>): boolean {
    if (request.subtype !== "interrupt") return false;
    const ep = this.processes.get(sessionId);
    if (!ep?.busy || !ep.process || ep.process.exitCode !== null || ep.process.signalCode !== null) {
      return false;
    }
    this.interrupted.add(sessionId);
    return ep.process.kill("SIGTERM");
  }

  hasProcess(sessionId: string): boolean {
    const ep = this.processes.get(sessionId);
    return Boolean(ep?.process && ep.process.exitCode === null && ep.process.signalCode === null);
  }

  isBusy(sessionId: string): boolean {
    const ep = this.processes.get(sessionId);
    return Boolean(ep && ep.busy);
  }

  getWorkspaceDir(sessionId: string): string | undefined {
    return this.processes.get(sessionId)?.workspaceDir;
  }

  getRunningCount(): number {
    return this.processes.size;
  }

  updateConfig(config: Partial<EngineRuntimeConfig>): void {
    const mergedVoidWaifu = config.voidwaifu
      ? { ...(this.config.voidwaifu ?? {}), ...config.voidwaifu }
      : this.config.voidwaifu;
    Object.assign(this.config, config);
    if (mergedVoidWaifu) {
      this.config.voidwaifu = mergedVoidWaifu;
    }
  }

  release(sessionId: string): void {
    const ep = this.processes.get(sessionId);
    if (!ep) return;
    this.clearIdleTimer(sessionId);
    if (ep.process && ep.process.exitCode === null && ep.process.signalCode === null) {
      ep.process.kill("SIGTERM");
    }
    this.processes.delete(sessionId);
  }

  async shutdown(): Promise<void> {
    for (const [id, ep] of this.processes) {
      this.clearIdleTimer(id);
      if (ep.process && ep.process.exitCode === null && ep.process.signalCode === null) {
        ep.process.kill("SIGTERM");
      }
    }
    this.processes.clear();
  }

  private scheduleIdle(sessionId: string): void {
    this.clearIdleTimer(sessionId);
    const ep = this.processes.get(sessionId);
    if (!ep) return;
    ep.idleTimer = setTimeout(() => {
      this.processes.delete(sessionId);
    }, this.config.idleTimeoutMs);
  }

  private clearIdleTimer(sessionId: string): void {
    const ep = this.processes.get(sessionId);
    if (ep?.idleTimer) {
      clearTimeout(ep.idleTimer);
      ep.idleTimer = undefined;
    }
  }

  private resetIdleTimer(sessionId: string): void {
    this.clearIdleTimer(sessionId);
    this.scheduleIdle(sessionId);
  }

  private evictOldest(): void {
    let oldestId: string | null = null;
    let oldestTime = Infinity;

    for (const [id, ep] of this.processes) {
      if (!ep.busy && ep.lastActiveAt < oldestTime) {
        oldestTime = ep.lastActiveAt;
        oldestId = id;
      }
    }

    if (oldestId) {
      this.clearIdleTimer(oldestId);
      this.processes.delete(oldestId);
    }
  }
}
