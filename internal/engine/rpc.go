package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/llm"
)

const (
	rpcErrParseError     = -32700
	rpcErrInvalidRequest = -32600
	rpcErrMethodNotFound = -32601
	rpcErrInvalidParams  = -32602
	rpcErrExecution      = -32000
)

var rpcSupportedMethods = []string{
	"engine.ping",
	"engine.info",
	"characters.list",
	"characters.get",
	"worldinfo.list",
	"worldinfo.get",
	"worldinfo.scan",
	"presets.list",
	"presets.get",
	"chats.list",
	"chats.get",
	"chats.append",
	"prompt.build",
	"exec.run",
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErrorObj struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErrorObj    `json:"error,omitempty"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// ServeRPC runs a persistent newline-delimited JSON-RPC 2.0 stdio server suitable for
// Codex, OpenClaw, LangGraph, MCP-style, and other external agent orchestrators.
func (e *Engine) ServeRPC(ctx context.Context, r io.Reader, w io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if r == nil || w == nil {
		return errors.New("rpc reader and writer are required")
	}

	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
	)

	writeLine := func(v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		writeMu.Lock()
		_, _ = w.Write(raw)
		writeMu.Unlock()
	}

	writeError := func(id json.RawMessage, code int, msg string) {
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		writeLine(rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error: &rpcErrorObj{
				Code:    code,
				Message: msg,
			},
		})
	}

	writeResult := func(id json.RawMessage, result any) {
		writeLine(rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  result,
		})
	}

	sendNotification := func(method string, params any) {
		writeLine(rpcNotification{
			JSONRPC: "2.0",
			Method:  method,
			Params:  params,
		})
	}

	br := bufio.NewReaderSize(r, 64*1024)
	for {
		if ctx.Err() != nil {
			break
		}

		line, err := br.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			var req rpcRequest
			if unmarshalErr := json.Unmarshal([]byte(trimmed), &req); unmarshalErr != nil {
				writeError(json.RawMessage("null"), rpcErrParseError, "parse error: "+unmarshalErr.Error())
			} else if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
				writeError(req.ID, rpcErrInvalidRequest, "invalid JSON-RPC 2.0 request")
			} else {
				reqCopy := req
				wg.Add(1)
				go func() {
					defer wg.Done()
					result, rpcErr := e.dispatchRPC(ctx, reqCopy.Method, reqCopy.Params, sendNotification)
					// Per JSON-RPC 2.0, omit responses for notifications (requests without id).
					if len(reqCopy.ID) == 0 {
						return
					}
					if rpcErr != nil {
						writeLine(rpcResponse{
							JSONRPC: "2.0",
							ID:      reqCopy.ID,
							Error:   rpcErr,
						})
						return
					}
					writeResult(reqCopy.ID, result)
				}()
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			wg.Wait()
			return err
		}
	}

	wg.Wait()
	return nil
}

func (e *Engine) dispatchRPC(ctx context.Context, method string, rawParams json.RawMessage, notify func(string, any)) (any, *rpcErrorObj) {
	switch method {
	case "engine.ping":
		return map[string]any{
			"ok":   true,
			"pong": true,
		}, nil

	case "engine.info":
		dataRoot := ""
		if e != nil && e.Config != nil {
			dataRoot = e.Config.DataRoot
		} else if e != nil && e.Store != nil && e.Store.Dirs != nil {
			dataRoot = e.Store.Dirs.Root
		}
		return map[string]any{
			"version":       config.GetVersion(),
			"data_root":     dataRoot,
			"cli_providers": llm.DetectCLIProviders(),
			"methods":       rpcSupportedMethods,
		}, nil

	case "characters.list":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		chars, err := e.Store.Characters.List()
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		if chars == nil {
			chars = []*compat.CharacterCard{}
		}
		return map[string]any{"characters": chars}, nil

	case "characters.get":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Avatar string `json:"avatar"`
			Name   string `json:"name"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		ref := strings.TrimSpace(params.Avatar)
		if ref == "" {
			ref = strings.TrimSpace(params.Name)
		}
		if ref == "" {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: "avatar or name is required"}
		}
		card, err := e.Store.Characters.Get(ref)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return card, nil

	case "worldinfo.list":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		worlds, err := e.Store.Worlds.List()
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		if worlds == nil {
			worlds = []string{}
		}
		return map[string]any{"worlds": worlds}, nil

	case "worldinfo.get":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Name string `json:"name"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		if strings.TrimSpace(params.Name) == "" {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: "name is required"}
		}
		book, err := e.Store.Worlds.Get(params.Name)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return book, nil

	case "worldinfo.scan":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Worlds          []string `json:"worlds"`
			Character       string   `json:"character"`
			Texts           []string `json:"texts"`
			ScanDepth       int      `json:"scan_depth"`
			TokenBudget     int      `json:"token_budget"`
			CaseSensitive   bool     `json:"case_sensitive"`
			MatchWholeWords *bool    `json:"match_whole_words"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		var char *compat.CharacterCard
		if strings.TrimSpace(params.Character) != "" {
			var err error
			char, err = e.Store.Characters.Get(params.Character)
			if err != nil {
				return nil, &rpcErrorObj{Code: rpcErrExecution, Message: fmt.Errorf("load character: %w", err).Error()}
			}
		}
		books := e.ResolveWorlds(char, params.Worlds)
		scanDepth := params.ScanDepth
		if scanDepth <= 0 {
			scanDepth = 4
		}
		matchWholeWords := true
		if params.MatchWholeWords != nil {
			matchWholeWords = *params.MatchWholeWords
		}
		matches := compat.ScanWorldInfo(books, params.Texts, compat.WorldScanOptions{
			ScanDepth:       scanDepth,
			TokenBudget:     params.TokenBudget,
			CaseSensitive:   params.CaseSensitive,
			MatchWholeWords: matchWholeWords,
		})
		if matches == nil {
			matches = []compat.WorldScanMatch{}
		}
		return map[string]any{"matches": matches}, nil

	case "presets.list":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		presets, err := e.Store.Presets.ListOpenAI()
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		if presets == nil {
			presets = []string{}
		}
		return map[string]any{"presets": presets}, nil

	case "presets.get":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Name string `json:"name"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		if strings.TrimSpace(params.Name) == "" {
			preset, _ := e.ResolvePreset("")
			return preset, nil
		}
		preset, err := e.Store.Presets.GetOpenAI(params.Name)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return preset, nil

	case "chats.list":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Character string `json:"character"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		if strings.TrimSpace(params.Character) == "" {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: "character is required"}
		}
		chats, err := e.Store.Chats.ListChats(params.Character)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		if chats == nil {
			chats = []compat.ChatFileInfo{}
		}
		return map[string]any{"chats": chats}, nil

	case "chats.get":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Character string `json:"character"`
			File      string `json:"file"`
			ChatFile  string `json:"chat_file"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		fileName := strings.TrimSpace(params.File)
		if fileName == "" {
			fileName = strings.TrimSpace(params.ChatFile)
		}
		if strings.TrimSpace(params.Character) == "" || fileName == "" {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: "character and file are required"}
		}
		res, err := e.Store.Chats.GetChat(params.Character, fileName)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return res, nil

	case "chats.append":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		var params struct {
			Character        string               `json:"character"`
			File             string               `json:"file"`
			ChatFile         string               `json:"chat_file"`
			Messages         []compat.ChatMessage `json:"messages"`
			ExpectedSize     int64                `json:"expected_size"`
			ExpectedTailHash string               `json:"expected_tail_hash"`
		}
		if err := decodeRPCParams(rawParams, &params); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		fileName := strings.TrimSpace(params.File)
		if fileName == "" {
			fileName = strings.TrimSpace(params.ChatFile)
		}
		if strings.TrimSpace(params.Character) == "" || fileName == "" {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: "character and file are required"}
		}
		if len(params.Messages) == 0 {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: "messages must be non-empty"}
		}
		expSize := params.ExpectedSize
		expHash := params.ExpectedTailHash
		if expSize == 0 && expHash == "" {
			cur, err := e.Store.Chats.GetChat(params.Character, fileName)
			if err != nil {
				return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
			}
			expSize = cur.FileSize
			expHash = cur.TailHash
		}
		newSize, newHash, err := e.Store.Chats.AppendMessages(params.Character, fileName, expSize, expHash, params.Messages)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return map[string]any{
			"file_size": newSize,
			"tail_hash": newHash,
		}, nil

	case "prompt.build":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		opts, err := decodeExecOptionsParams(rawParams)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		built, _, _, _, err := e.BuildPromptForTurn(opts)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return built, nil

	case "exec.run":
		if err := e.requireStore(); err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		opts, err := decodeExecOptionsParams(rawParams)
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrInvalidParams, Message: err.Error()}
		}
		res, err := e.RunTurn(ctx, opts, func(ev Event) {
			notify("exec/event", ev)
		})
		if err != nil {
			return nil, &rpcErrorObj{Code: rpcErrExecution, Message: err.Error()}
		}
		return res, nil

	default:
		return nil, &rpcErrorObj{
			Code:    rpcErrMethodNotFound,
			Message: fmt.Sprintf("method not found: %s", method),
		}
	}
}

func (e *Engine) requireStore() error {
	if e == nil || e.Store == nil {
		return errors.New("engine store is not initialized")
	}
	return nil
}

func decodeRPCParams(raw json.RawMessage, dst any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}

func decodeExecOptionsParams(raw json.RawMessage) (ExecOptions, error) {
	var opts ExecOptions
	if err := decodeRPCParams(raw, &opts); err != nil {
		return opts, err
	}
	// Accept common parameter aliases ("chat", "user") for ergonomic agent integration.
	var aliases struct {
		Chat string `json:"chat"`
		User string `json:"user"`
	}
	if err := decodeRPCParams(raw, &aliases); err == nil {
		if opts.ChatFile == "" && aliases.Chat != "" {
			opts.ChatFile = aliases.Chat
		}
		if opts.UserName == "" && aliases.User != "" {
			opts.UserName = aliases.User
		}
	}
	return opts, nil
}
