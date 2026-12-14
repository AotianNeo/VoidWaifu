package multiagent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
)

func TestMultiAgentGroupAutonomousConversationAndMentionRouting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test skipped on Windows")
	}

	dataRoot := filepath.Join(t.TempDir(), "data")
	store, err := compat.OpenStore(dataRoot, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.DataRoot = dataRoot

	stubDir := t.TempDir()
	codexStub := filepath.Join(stubDir, "codex")
	claudeStub := filepath.Join(stubDir, "claude")

	// Codex mentions @Claude so mention routing + autonomous chaining are both verified.
	_ = os.WriteFile(codexStub, []byte(`#!/bin/sh
cat >/dev/null
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"Codex proposes lock-free ring buffers. @Claude what do you think?"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":30,"output_tokens":14}}'
`), 0o755)

	_ = os.WriteFile(claudeStub, []byte(`#!/bin/sh
cat >/dev/null
printf '%s\n' '{"type":"result","result":"Claude agrees with @Codex and recommends adding backpressure tests.","usage":{"input_tokens":35,"output_tokens":15}}'
`), 0o755)

	client := llm.NewClient("")
	client.BinaryResolver = func(engName string) (string, error) {
		switch engName {
		case "codex":
			return codexStub, nil
		case "claude":
			return claudeStub, nil
		default:
			return codexStub, nil
		}
	}

	eng := engine.NewEngine(cfg, store, client)
	orch := NewOrchestrator(eng)

	room, err := orch.SaveRoom(&Room{
		Name:          "Systems Council",
		Mode:          ModeAutonomous,
		MaxAutoRounds: 3,
		Agents: []AgentParticipant{
			{ID: "ag_codex", Name: "Codex", Driver: DriverCodex, SystemPrompt: "Systems architect", Enabled: true},
			{ID: "ag_claude", Name: "Claude", Driver: DriverClaude, SystemPrompt: "Verification engineer", Enabled: true},
		},
	})
	if err != nil {
		t.Fatalf("SaveRoom: %v", err)
	}

	var events []RoomEvent
	res, err := orch.Run(context.Background(), RunOptions{
		RoomID:   room.ID,
		Prompt:   "Design a high-throughput event bus for VoidWaifu.",
		UserName: "Neo",
		Rounds:   3,
	}, func(ev RoomEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Orchestrator.Run failed: %v", err)
	}

	if len(res.Turns) != 3 {
		t.Fatalf("expected 3 agent turns, got %d", len(res.Turns))
	}
	if res.Turns[0].AgentID != "ag_codex" || res.Turns[1].AgentID != "ag_claude" || res.Turns[2].AgentID != "ag_codex" {
		t.Fatalf("unexpected multi-agent turn sequence: %+v", res.Turns)
	}
	if !strings.Contains(res.Turns[0].Content, "@Claude") || !strings.Contains(res.Turns[1].Content, "@Codex") {
		t.Fatalf("unexpected agent contents: %+v", res.Turns)
	}

	// Verify group chat .jsonl persistence (1 user prompt + 3 agent replies = 4 messages)
	_, msgs, err := orch.GetRoomMessages(room.ID)
	if err != nil {
		t.Fatalf("GetRoomMessages: %v", err)
	}
	if len(msgs) != 4 {
		t.Fatalf("expected 4 persisted group chat messages, got %d", len(msgs))
	}
	if msgs[1].Extra["driver"] != "codex" || msgs[2].Extra["driver"] != "claude" {
		t.Fatalf("expected driver metadata persisted in extra, got %+v / %+v", msgs[1].Extra, msgs[2].Extra)
	}

	// Verify event lifecycle emitted room.started and room.completed
	if len(events) < 5 || events[0].Type != EventRoomStarted || events[len(events)-1].Type != EventRoomCompleted {
		t.Fatalf("unexpected room event lifecycle (count=%d)", len(events))
	}
}
