import type { EngineEvent } from "../types.js";
import { appendText, TextBlocks } from "../text-blocks.js";

export interface VoidWaifuExecConfig {
  binary: string;
  dataRoot?: string;
  character?: string;
  chatFile?: string;
  preset?: string;
  worlds?: string[];
  provider?: string;
  model?: string;
  baseUrl?: string;
  ephemeral?: boolean;
  user?: string;
  persona?: string;
  extraArgs?: string[];
}

export interface VoidWaifuSpawnCommand {
  cmd: string;
  args: string[];
}

export interface VoidWaifuJsonEvent {
  type?: string;
  turn_id?: string;
  timestamp?: string;
  data?: Record<string, unknown>;
  [key: string]: unknown;
}

export interface VoidWaifuTurnMetadata {
  turnId?: string;
  character?: string;
  chatFile?: string;
  provider?: string;
  model?: string;
  preset?: string;
  sessionId?: string;
}

const SESSION_DELIMITER = "::";

/**
 * Encodes a VoidWaifu character + chat file pair into a single PocketAgent session ID string.
 */
export function encodeVoidWaifuSessionId(character: string, chatFile: string): string {
  const cleanChar = character.trim();
  const cleanChat = chatFile.trim();
  if (!cleanChar) return cleanChat;
  if (!cleanChat) return cleanChar;
  return `${cleanChar}${SESSION_DELIMITER}${cleanChat}`;
}

/**
 * Decodes a stored `<character>::<chat_file>` session ID back into its parts.
 */
export function decodeVoidWaifuSessionId(sessionId?: string): { character?: string; chatFile?: string } {
  if (!sessionId) return {};
  const trimmed = sessionId.trim();
  if (!trimmed) return {};
  const idx = trimmed.indexOf(SESSION_DELIMITER);
  if (idx === -1) {
    return { chatFile: trimmed };
  }
  const character = trimmed.slice(0, idx).trim() || undefined;
  const chatFile = trimmed.slice(idx + SESSION_DELIMITER.length).trim() || undefined;
  return { character, chatFile };
}

/**
 * Builds the exact argv for `voidwaifu exec --json ... -` with prompt delivered over stdin.
 */
export function buildVoidWaifuExecArgs(config: VoidWaifuExecConfig): VoidWaifuSpawnCommand {
  const args: string[] = ["exec", "--json"];

  if (config.dataRoot) args.push("--data-root", config.dataRoot);
  if (config.character) args.push("--character", config.character);
  if (config.chatFile) args.push("--chat", config.chatFile);
  if (config.preset) args.push("--preset", config.preset);

  if (config.worlds && config.worlds.length > 0) {
    for (const world of config.worlds) {
      const trimmed = world.trim();
      if (trimmed) args.push("--world", trimmed);
    }
  }

  if (config.provider) args.push("--provider", config.provider);
  if (config.model) args.push("--model", config.model);
  if (config.baseUrl) args.push("--base-url", config.baseUrl);
  if (config.ephemeral) args.push("--ephemeral");
  if (config.user) args.push("--user", config.user);
  if (config.persona) args.push("--persona", config.persona);

  if (config.extraArgs && config.extraArgs.length > 0) {
    args.push(...config.extraArgs);
  }

  // Always read the prompt from stdin so arbitrary prompt lengths and special characters never hit argv limits.
  args.push("-");

  return { cmd: config.binary, args };
}

/**
 * Parses a single NDJSON line emitted by `voidwaifu exec --json`.
 */
export function parseVoidWaifuJsonLine(line: string): VoidWaifuJsonEvent | null {
  const trimmed = line.trim();
  if (!trimmed || !trimmed.startsWith("{")) return null;
  try {
    const parsed: unknown = JSON.parse(trimmed);
    return isRecord(parsed) && !Array.isArray(parsed) ? (parsed as VoidWaifuJsonEvent) : null;
  } catch {
    return null;
  }
}

/**
 * Stateful mapper converting VoidWaifu NDJSON lifecycle events into PocketAgent `EngineEvent`s.
 */
export class VoidWaifuEventMapper {
  private metadata: VoidWaifuTurnMetadata = {};
  private inThought = false;
  private blocks = new TextBlocks();
  private accumulatedContent = "";
  private resultEmitted = false;

  getMetadata(): VoidWaifuTurnMetadata {
    return { ...this.metadata };
  }

  map(event: VoidWaifuJsonEvent): EngineEvent[] {
    const type = typeof event.type === "string" ? event.type : "";
    if (!type) return [];

    const data = isRecord(event.data) ? event.data : event;

    if (type === "engine.started") {
      this.captureMeta(event, data);
      return [];
    }

    if (type === "context.loaded") {
      this.captureMeta(event, data);
      return [];
    }

    if (type === "turn.started") {
      this.captureMeta(event, data);
      this.inThought = false;
      this.blocks = new TextBlocks();
      this.accumulatedContent = "";
      this.resultEmitted = false;
      return [];
    }

    if (type === "item.delta") {
      const delta = isRecord(data.delta) ? data.delta : data;
      const isReasoningChannel =
        delta.kind === "reasoning" ||
        delta.channel === "reasoning" ||
        data.kind === "reasoning" ||
        data.channel === "reasoning";

      const reasoning =
        pickString(delta, ["reasoning", "reasoning_content", "thought"]) ??
        (isReasoningChannel ? pickString(delta, ["content", "text"]) : undefined);

      const content = isReasoningChannel
        ? undefined
        : pickString(delta, ["content", "text"]) ?? pickString(data, ["content"]) ?? pickString(event, ["content"]);

      const out: EngineEvent[] = [];
      if (reasoning) {
        this.blocks.close();
        if (!this.inThought) {
          this.inThought = true;
          out.push({ type: "thinking_started" });
        }
      }

      if (content) {
        this.inThought = false;
        const textEv = this.blocks.text(content);
        this.accumulatedContent = appendText(
          this.accumulatedContent,
          content,
          textEv.type === "text" ? Boolean(textEv.newBlock) : false,
        );
        out.push(textEv);
      }
      return out;
    }

    if (type === "session.saved") {
      this.captureMeta(event, data);
      const explicitId = pickString(data, ["session_id", "sessionId"]) ?? pickString(event, ["session_id", "sessionId"]);
      const chatFile =
        pickString(data, ["chat_file", "chatFile", "file"]) ??
        pickString(event, ["chat_file", "chatFile"]) ??
        this.metadata.chatFile;
      const character =
        pickString(data, ["character", "character_avatar", "character_name", "avatar"]) ??
        pickString(event, ["character", "character_avatar"]) ??
        this.metadata.character;

      if (character) this.metadata.character = character;
      if (chatFile) this.metadata.chatFile = chatFile;

      const sessionId =
        explicitId ??
        (character && chatFile ? encodeVoidWaifuSessionId(character, chatFile) : chatFile);

      if (sessionId) {
        this.metadata.sessionId = sessionId;
        return [{ type: "session_started", sessionId }];
      }
      return [];
    }

    if (type === "item.completed") {
      this.captureMeta(event, data);
      const out: EngineEvent[] = [];

      if (data.saved === true && !this.metadata.sessionId && this.metadata.chatFile) {
        const sessionId = this.metadata.character
          ? encodeVoidWaifuSessionId(this.metadata.character, this.metadata.chatFile)
          : this.metadata.chatFile;
        this.metadata.sessionId = sessionId;
        out.push({ type: "session_started", sessionId });
      }

      const item = isRecord(data.item) ? data.item : data;
      const content =
        pickString(item, ["content", "text", "message"]) ??
        pickString(data, ["content", "text", "message"]) ??
        pickString(event, ["content", "text"]) ??
        this.accumulatedContent;

      this.resultEmitted = true;
      out.push({ type: "result", result: content || undefined, isError: false });
      return out;
    }

    if (type === "turn.completed") {
      this.captureMeta(event, data);
      if (this.resultEmitted) return [];
      const content =
        pickString(data, ["content", "text", "result"]) ??
        pickString(event, ["content", "text", "result"]) ??
        this.accumulatedContent;
      this.resultEmitted = true;
      return [{ type: "result", result: content || undefined, isError: false }];
    }

    if (type === "error" || type === "turn.failed") {
      const message =
        pickString(data, ["message", "error", "detail"]) ??
        pickString(event, ["message", "error"]) ??
        "VoidWaifu turn failed";
      this.resultEmitted = true;
      return [
        { type: "error", message },
        { type: "result", result: message, isError: true },
      ];
    }

    return [];
  }

  private captureMeta(event: VoidWaifuJsonEvent, data: Record<string, unknown>): void {
    const turnId = pickString(event, ["turn_id", "turnId"]) ?? pickString(data, ["turn_id", "turnId"]);
    if (turnId) this.metadata.turnId = turnId;

    const character =
      pickString(data, ["character", "character_avatar", "character_name", "avatar"]) ??
      pickString(event, ["character", "character_avatar"]);
    if (character) this.metadata.character = character;

    const chatFile =
      pickString(data, ["chat_file", "chatFile", "file"]) ??
      pickString(event, ["chat_file", "chatFile"]);
    if (chatFile) this.metadata.chatFile = chatFile;

    const provider = pickString(data, ["provider"]) ?? pickString(event, ["provider"]);
    if (provider) this.metadata.provider = provider;

    const model = pickString(data, ["model"]) ?? pickString(event, ["model"]);
    if (model) this.metadata.model = model;

    const preset = pickString(data, ["preset"]) ?? pickString(event, ["preset"]);
    if (preset) this.metadata.preset = preset;
  }
}

function pickString(obj: Record<string, unknown>, keys: string[]): string | undefined {
  for (const key of keys) {
    const val = obj[key];
    if (typeof val === "string" && val.length > 0) {
      return val;
    }
  }
  return undefined;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}
