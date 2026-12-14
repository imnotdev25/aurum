// Package acp exposes aurum over the Agent Client Protocol (ACP) using
// github.com/coder/acp-go-sdk so editors and IDEs can drive sessions, stream
// tool updates, load saved JSONL sessions, and approve edits/commands.
package acp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"sync"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/mcp"
	"github.com/bhavik/aurum/internal/memory"
)

// Options configures an ACP server instance.
type Options struct {
	Version    string
	DefaultCwd string
	NewAgent   func(cwd string, extraMCP map[string]mcp.ServerConfig) (ag *agent.Agent, cleanup func())
}

type sess struct {
	id      sdk.SessionId
	cwd     string
	agent   *agent.Agent
	cleanup func()

	mu     sync.Mutex
	cancel context.CancelFunc
}

// Server implements acp.Agent and acp.AgentLoader on top of agent.Agent.
type Server struct {
	opts Options
	conn *sdk.AgentSideConnection

	mu       sync.Mutex
	sessions map[sdk.SessionId]*sess
}

// Serve runs the ACP stdio loop until the peer disconnects or ctx is cancelled.
func Serve(ctx context.Context, out io.Writer, in io.Reader, opts Options) error {
	s := NewServer(opts)
	conn := sdk.NewAgentSideConnection(s, out, in)
	s.conn = conn
	select {
	case <-conn.Done():
		s.closeAll()
		return nil
	case <-ctx.Done():
		s.closeAll()
		return ctx.Err()
	}
}

func NewServer(opts Options) *Server {
	if opts.Version == "" {
		opts.Version = "0.1.0"
	}
	return &Server{opts: opts, sessions: map[sdk.SessionId]*sess{}}
}

// Bind attaches a connection (useful in in-memory pipe tests).
func (s *Server) Bind(conn *sdk.AgentSideConnection) { s.conn = conn }

func (s *Server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, ss := range s.sessions {
		if ss.cleanup != nil {
			ss.cleanup()
		}
		delete(s.sessions, id)
	}
}

func (s *Server) Initialize(_ context.Context, req sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	pv := req.ProtocolVersion
	if pv == 0 {
		pv = sdk.ProtocolVersionNumber
	}
	return sdk.InitializeResponse{
		ProtocolVersion: pv,
		AgentInfo: &sdk.Implementation{
			Name:    "aurum",
			Version: s.opts.Version,
		},
		AgentCapabilities: sdk.AgentCapabilities{
			LoadSession: true,
			McpCapabilities: sdk.McpCapabilities{
				Http: true,
				Sse:  true,
			},
			PromptCapabilities: sdk.PromptCapabilities{
				EmbeddedContext: true,
			},
		},
	}, nil
}

func (s *Server) Authenticate(_ context.Context, _ sdk.AuthenticateRequest) (sdk.AuthenticateResponse, error) {
	return sdk.AuthenticateResponse{}, nil
}

func (s *Server) Logout(_ context.Context, _ sdk.LogoutRequest) (sdk.LogoutResponse, error) {
	return sdk.LogoutResponse{}, nil
}

func (s *Server) NewSession(_ context.Context, req sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	cwd := req.Cwd
	if cwd == "" {
		cwd = s.opts.DefaultCwd
	}
	ss := s.createSession(newSessionID(), cwd, req.McpServers)
	return sdk.NewSessionResponse{
		SessionId: ss.id,
		Modes:     modeState(ss.agent),
	}, nil
}

func (s *Server) LoadSession(ctx context.Context, req sdk.LoadSessionRequest) (sdk.LoadSessionResponse, error) {
	cwd := req.Cwd
	if cwd == "" {
		cwd = s.opts.DefaultCwd
	}
	ss := s.createSession(req.SessionId, cwd, req.McpServers)
	dir := ss.agent.SessionDir
	if dir == "" {
		dir = config.Home() + "/sessions"
	}
	var found *agent.Session
	for _, saved := range agent.Sessions(dir, cwd) {
		if saved.ID == string(req.SessionId) {
			cp := saved
			found = &cp
			break
		}
	}
	if found == nil {
		return sdk.LoadSessionResponse{}, fmt.Errorf("session %q not found", req.SessionId)
	}
	ss.agent.Resume(*found)
	if s.conn != nil {
		for _, m := range found.History {
			for _, b := range m.Content {
				if b.Type != "text" || b.Text == "" {
					continue
				}
				upd := sdk.UpdateAgentMessageText(b.Text)
				if m.Role == "user" {
					upd = sdk.UpdateUserMessageText(b.Text)
				}
				_ = s.conn.SessionUpdate(ctx, sdk.SessionNotification{SessionId: ss.id, Update: upd})
			}
		}
	}
	return sdk.LoadSessionResponse{Modes: modeState(ss.agent)}, nil
}

func (s *Server) ResumeSession(_ context.Context, req sdk.ResumeSessionRequest) (sdk.ResumeSessionResponse, error) {
	cwd := req.Cwd
	if cwd == "" {
		cwd = s.opts.DefaultCwd
	}
	ss := s.createSession(req.SessionId, cwd, req.McpServers)
	for _, saved := range agent.Sessions(ss.agent.SessionDir, cwd) {
		if saved.ID == string(req.SessionId) {
			ss.agent.Resume(saved)
			break
		}
	}
	return sdk.ResumeSessionResponse{Modes: modeState(ss.agent)}, nil
}

func (s *Server) ListSessions(_ context.Context, req sdk.ListSessionsRequest) (sdk.ListSessionsResponse, error) {
	cwd := s.opts.DefaultCwd
	if req.Cwd != nil && *req.Cwd != "" {
		cwd = *req.Cwd
	}
	dir := config.Home() + "/sessions"
	var infos []sdk.SessionInfo
	for _, saved := range agent.Sessions(dir, cwd) {
		title := saved.Title
		updated := saved.Updated.Format("2006-01-02T15:04:05Z07:00")
		infos = append(infos, sdk.SessionInfo{
			SessionId: sdk.SessionId(saved.ID),
			Cwd:       saved.Cwd,
			Title:     &title,
			UpdatedAt: &updated,
		})
	}
	return sdk.ListSessionsResponse{Sessions: infos}, nil
}

func (s *Server) CloseSession(_ context.Context, req sdk.CloseSessionRequest) (sdk.CloseSessionResponse, error) {
	s.mu.Lock()
	ss := s.sessions[req.SessionId]
	delete(s.sessions, req.SessionId)
	s.mu.Unlock()
	if ss != nil {
		ss.mu.Lock()
		if ss.cancel != nil {
			ss.cancel()
		}
		ss.mu.Unlock()
		if ss.cleanup != nil {
			ss.cleanup()
		}
	}
	return sdk.CloseSessionResponse{}, nil
}

func (s *Server) DeleteSession(_ context.Context, _ sdk.DeleteSessionRequest) (sdk.DeleteSessionResponse, error) {
	return sdk.DeleteSessionResponse{}, nil
}

func (s *Server) SetSessionMode(_ context.Context, req sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	ss, ok := s.getSession(req.SessionId)
	if !ok {
		return sdk.SetSessionModeResponse{}, fmt.Errorf("unknown session %q", req.SessionId)
	}
	switch string(req.ModeId) {
	case "plan":
		ss.agent.ReadOnly = true
	case "auto":
		ss.agent.ReadOnly = false
		ss.agent.Pinned = ""
	case "normal", "chat":
		ss.agent.ReadOnly = false
		ss.agent.Pinned = "normal"
	case "code", "coding":
		ss.agent.ReadOnly = false
		ss.agent.Pinned = "code"
	case "research":
		ss.agent.ReadOnly = false
		ss.agent.Pinned = "research"
	default:
		return sdk.SetSessionModeResponse{}, fmt.Errorf("unknown mode %q", req.ModeId)
	}
	return sdk.SetSessionModeResponse{}, nil
}

func (s *Server) SetSessionConfigOption(_ context.Context, _ sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	return sdk.SetSessionConfigOptionResponse{}, nil
}

func (s *Server) Prompt(ctx context.Context, req sdk.PromptRequest) (sdk.PromptResponse, error) {
	ss, ok := s.getSession(req.SessionId)
	if !ok {
		return sdk.PromptResponse{}, fmt.Errorf("unknown session %q", req.SessionId)
	}
	text := renderPrompt(req.Prompt)
	if strings.TrimSpace(text) == "" {
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	turnCtx, cancel := context.WithCancel(ctx)
	ss.mu.Lock()
	ss.cancel = cancel
	ss.mu.Unlock()
	defer func() {
		cancel()
		ss.mu.Lock()
		ss.cancel = nil
		ss.mu.Unlock()
	}()

	_, err := ss.agent.Turn(turnCtx, text)
	if turnCtx.Err() != nil {
		ss.agent.LearnTaste(memory.SignalCancel, "turn", ss.agent.Last.Mode, text)
		return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
	}
	if err != nil {
		return sdk.PromptResponse{}, err
	}
	return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
}

func (s *Server) Cancel(_ context.Context, req sdk.CancelNotification) error {
	if ss, ok := s.getSession(req.SessionId); ok {
		ss.mu.Lock()
		if ss.cancel != nil {
			ss.cancel()
		}
		ss.mu.Unlock()
	}
	return nil
}

func (s *Server) getSession(id sdk.SessionId) (*sess, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.sessions[id]
	return ss, ok
}

func (s *Server) createSession(id sdk.SessionId, cwd string, mcpList []sdk.McpServer) *sess {
	extra := convertMCPServers(mcpList)
	ag, cleanup := s.opts.NewAgent(cwd, extra)
	ag.Out = io.Discard
	if ag.Session == "" {
		ag.Session = string(id)
	}
	ag.OnEvent = func(ev agent.Event) {
		if s.conn == nil {
			return
		}
		ctx := context.Background()
		switch ev.Kind {
		case "text":
			_ = s.conn.SessionUpdate(ctx, sdk.SessionNotification{
				SessionId: id,
				Update:    sdk.UpdateAgentMessageText(ev.Text),
			})
		case "thinking":
			_ = s.conn.SessionUpdate(ctx, sdk.SessionNotification{
				SessionId: id,
				Update:    sdk.UpdateAgentThoughtText(ev.Text),
			})
		case "tool_start":
			_ = s.conn.SessionUpdate(ctx, sdk.SessionNotification{
				SessionId: id,
				Update: sdk.StartToolCall(
					sdk.ToolCallId(ev.ID),
					ev.Name,
					sdk.WithStartKind(toolKind(ev.Name)),
					sdk.WithStartStatus(sdk.ToolCallStatusInProgress),
					sdk.WithStartRawInput(ev.Input),
				),
			})
		case "tool_end":
			st := sdk.ToolCallStatusCompleted
			if ev.IsErr {
				st = sdk.ToolCallStatusFailed
			}
			_ = s.conn.SessionUpdate(ctx, sdk.SessionNotification{
				SessionId: id,
				Update: sdk.UpdateToolCall(
					sdk.ToolCallId(ev.ID),
					sdk.WithUpdateStatus(st),
					sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(ev.Text))}),
				),
			})
		case "usage":
			if ev.Window > 0 {
				_ = s.conn.SessionUpdate(ctx, sdk.SessionNotification{
					SessionId: id,
					Update: sdk.SessionUpdate{
						UsageUpdate: &sdk.SessionUsageUpdate{
							SessionUpdate: "usage_update",
							Used:          int64(ev.InTok),
							Size:          int64(ev.Window),
						},
					},
				})
			}
		}
	}
	if ag.Tools != nil {
		ag.Tools.ConfirmAction = func(kind, target, detail string) bool {
			if s.conn == nil {
				return false
			}
			resp, err := s.conn.RequestPermission(context.Background(), sdk.RequestPermissionRequest{
				SessionId: id,
				ToolCall: sdk.ToolCallUpdate{
					ToolCallId: sdk.ToolCallId(target),
					Title:      sdk.PatchSet(detail),
					Kind:       sdk.PatchSet(toolKind(kind)),
					Status:     sdk.PatchSet(sdk.ToolCallStatusPending),
				},
				Options: []sdk.PermissionOption{
					{OptionId: "allow_once", Name: "Allow once", Kind: sdk.PermissionOptionKindAllowOnce},
					{OptionId: "reject_once", Name: "Deny", Kind: sdk.PermissionOptionKindRejectOnce},
				},
			})
			if err != nil || resp.Outcome.Selected == nil {
				return false
			}
			return resp.Outcome.Selected.OptionId == "allow_once"
		}
	}
	ss := &sess{id: id, cwd: cwd, agent: ag, cleanup: cleanup}
	s.mu.Lock()
	s.sessions[id] = ss
	s.mu.Unlock()
	return ss
}

func convertMCPServers(in []sdk.McpServer) map[string]mcp.ServerConfig {
	if len(in) == 0 {
		return nil
	}
	out := map[string]mcp.ServerConfig{}
	for _, m := range in {
		switch {
		case m.Stdio != nil:
			env := map[string]string{}
			for _, e := range m.Stdio.Env {
				env[e.Name] = e.Value
			}
			out[m.Stdio.Name] = mcp.ServerConfig{Type: "stdio", Command: m.Stdio.Command, Args: m.Stdio.Args, Env: env}
		case m.Http != nil:
			hdr := map[string]string{}
			for _, h := range m.Http.Headers {
				hdr[h.Name] = h.Value
			}
			out[m.Http.Name] = mcp.ServerConfig{Type: "http", URL: m.Http.Url, Headers: hdr}
		case m.Sse != nil:
			hdr := map[string]string{}
			for _, h := range m.Sse.Headers {
				hdr[h.Name] = h.Value
			}
			out[m.Sse.Name] = mcp.ServerConfig{Type: "sse", URL: m.Sse.Url, Headers: hdr}
		}
	}
	return out
}

func renderPrompt(blocks []sdk.ContentBlock) string {
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			parts = append(parts, b.Text.Text)
		case b.ResourceLink != nil:
			parts = append(parts, fmt.Sprintf("[resource %s](%s)", b.ResourceLink.Name, b.ResourceLink.Uri))
		case b.Resource != nil && b.Resource.Resource.TextResourceContents != nil:
			tc := b.Resource.Resource.TextResourceContents
			parts = append(parts, fmt.Sprintf("<resource uri=%q>\n%s\n</resource>", tc.Uri, tc.Text))
		}
	}
	return strings.Join(parts, "\n\n")
}

func toolKind(name string) sdk.ToolKind {
	switch name {
	case "read_file", "list_dir", "recall":
		return sdk.ToolKindRead
	case "grep", "find_files", "web_search":
		return sdk.ToolKindSearch
	case "write_file", "edit_file", "edit":
		return sdk.ToolKindEdit
	case "bash", "shell":
		return sdk.ToolKindExecute
	case "fetch_url":
		return sdk.ToolKindFetch
	default:
		return sdk.ToolKindOther
	}
}

func modeState(ag *agent.Agent) *sdk.SessionModeState {
	cur := sdk.SessionModeId("auto")
	if ag.ReadOnly {
		cur = "plan"
	} else if ag.Pinned != "" {
		cur = sdk.SessionModeId(ag.Pinned)
	}
	return &sdk.SessionModeState{
		CurrentModeId: cur,
		AvailableModes: []sdk.SessionMode{
			{Id: "auto", Name: "Auto (intent router)"},
			{Id: "code", Name: "Code"},
			{Id: "research", Name: "Research"},
			{Id: "normal", Name: "Normal (no special mode)"},
			{Id: "plan", Name: "Plan (read-only)"},
		},
	}
}

func newSessionID() sdk.SessionId {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return sdk.SessionId("acp-" + hex.EncodeToString(b[:]))
}
