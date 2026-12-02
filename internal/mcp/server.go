package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const (
	protocolVersion20241105 = "2024-11-05"
	protocolVersion20250326 = "2025-03-26"

	serverName    = "hexnote"
	serverVersion = "1.0.0"

	errCodeParseError     = -32700
	errCodeInvalidRequest = -32600
	errCodeMethodNotFound = -32601
	errCodeInvalidParams  = -32602
	errCodeInternalError  = -32603
)

// RunStdio runs the HexNote MCP JSON-RPC 2.0 server over os.Stdin / os.Stdout.
// Exported for main.go (`hexnote --mcp`).
func RunStdio(ctx context.Context, appDataDir string) error {
	if appDataDir == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("resolve user config dir: %w", err)
		}
		appDataDir = filepath.Join(configDir, "HexNote")
	}
	client := NewDaemonClient(appDataDir)
	srv := NewServer(client)
	return srv.Serve(ctx, os.Stdin, os.Stdout)
}

// ToolDefinition describes an MCP tool returned by tools/list.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolCallResult is the MCP tools/call response payload.
type ToolCallResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// ToolContent represents a single content item in an MCP tool result.
type ToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ToolHandler executes an MCP tool with raw JSON arguments.
type ToolHandler func(ctx context.Context, args json.RawMessage) (*ToolCallResult, error)

type registeredTool struct {
	def     ToolDefinition
	handler ToolHandler
}

// Server implements the MCP JSON-RPC 2.0 protocol over stdio (newline-delimited JSON).
type Server struct {
	client *DaemonClient
	tools  []registeredTool
	byName map[string]registeredTool

	writeMu sync.Mutex
}

// NewServer creates an MCP Server backed by the given DaemonClient with all
// HexNote wiki and Unreal Engine grounding tools registered.
func NewServer(client *DaemonClient) *Server {
	s := &Server{
		client: client,
		byName: make(map[string]registeredTool),
	}
	s.registerAllTools()
	return s
}

func (s *Server) registerTool(def ToolDefinition, handler ToolHandler) {
	rt := registeredTool{def: def, handler: handler}
	s.tools = append(s.tools, rt)
	s.byName[def.Name] = rt
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Serve reads newline-delimited JSON-RPC 2.0 requests from r and writes
// responses to w until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	type readResult struct {
		line []byte
		err  error
	}

	lines := make(chan readResult)
	go func() {
		defer close(lines)
		br := bufio.NewReaderSize(r, 64*1024)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				lines <- readResult{line: line}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					lines <- readResult{err: err}
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case res, ok := <-lines:
			if !ok {
				return nil
			}
			if res.err != nil {
				return res.err
			}
			trimmed := bytes.TrimSpace(res.line)
			if len(trimmed) == 0 {
				continue
			}
			resp := s.handleMessage(ctx, trimmed)
			if resp != nil {
				if err := s.writeResponse(w, resp); err != nil {
					return err
				}
			}
		}
	}
}

func (s *Server) writeResponse(w io.Writer, resp *jsonRPCResponse) error {
	encoded, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = w.Write(encoded)
	return err
}

func (s *Server) handleMessage(ctx context.Context, raw []byte) *jsonRPCResponse {
	var req jsonRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error: &jsonRPCError{
				Code:    errCodeParseError,
				Message: "Parse error: " + err.Error(),
			},
		}
	}

	isNotification := len(bytes.TrimSpace(req.ID)) == 0
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &jsonRPCError{
				Code:    errCodeInvalidRequest,
				Message: "Invalid Request: jsonrpc must be \"2.0\"",
			},
		}
	}
	if req.Method == "" {
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &jsonRPCError{
				Code:    errCodeInvalidRequest,
				Message: "Invalid Request: missing method",
			},
		}
	}

	switch req.Method {
	case "initialize":
		result := s.handleInitialize(req.Params)
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result}

	case "notifications/initialized", "initialized", "notifications/cancelled":
		// Notifications never produce a response.
		return nil

	case "ping":
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		if isNotification {
			return nil
		}
		defs := make([]ToolDefinition, 0, len(s.tools))
		for _, rt := range s.tools {
			defs = append(defs, rt.def)
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": defs},
		}

	case "tools/call":
		if isNotification {
			return nil
		}
		return s.handleToolsCall(ctx, req.ID, req.Params)

	default:
		if isNotification {
			return nil
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &jsonRPCError{
				Code:    errCodeMethodNotFound,
				Message: fmt.Sprintf("Method not found: %s", req.Method),
			},
		}
	}
}

func (s *Server) handleInitialize(rawParams json.RawMessage) map[string]any {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(rawParams, &params)

	negotiated := protocolVersion20250326
	switch params.ProtocolVersion {
	case protocolVersion20241105:
		negotiated = protocolVersion20241105
	case protocolVersion20250326:
		negotiated = protocolVersion20250326
	}

	return map[string]any{
		"protocolVersion": negotiated,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    serverName,
			"version": serverVersion,
		},
		"instructions": "HexNote wiki and Unreal Engine 5.9 MCP server. Document writes always save as Draft until published explicitly via hexnote_publish_doc. Use ue_* tools to obtain verified ue:// URIs before citing Unreal assets, actors, Blueprint nodes, or C++ symbols.",
	}
}

func (s *Server) handleToolsCall(ctx context.Context, id json.RawMessage, rawParams json.RawMessage) *jsonRPCResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || params.Name == "" {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error: &jsonRPCError{
				Code:    errCodeInvalidParams,
				Message: "Invalid params: expected {\"name\": string, \"arguments\": object}",
			},
		}
	}

	rt, ok := s.byName[params.Name]
	if !ok {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error: &jsonRPCError{
				Code:    errCodeInvalidParams,
				Message: fmt.Sprintf("Unknown tool: %s", params.Name),
			},
		}
	}

	args := params.Arguments
	if len(bytes.TrimSpace(args)) == 0 || string(bytes.TrimSpace(args)) == "null" {
		args = json.RawMessage("{}")
	}

	result, err := rt.handler(ctx, args)
	if err != nil {
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  errorToolResult(err.Error(), nil),
		}
	}
	return &jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
}

func jsonToolResult(payload any) (*ToolCallResult, error) {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode tool result: %w", err)
	}
	return &ToolCallResult{
		Content: []ToolContent{{Type: "text", Text: string(b)}},
	}, nil
}

func errorToolResult(message string, details any) *ToolCallResult {
	body := map[string]any{
		"error": message,
	}
	if details != nil {
		body["details"] = details
	}
	b, _ := json.MarshalIndent(body, "", "  ")
	return &ToolCallResult{
		Content: []ToolContent{{Type: "text", Text: string(b)}},
		IsError: true,
	}
}
