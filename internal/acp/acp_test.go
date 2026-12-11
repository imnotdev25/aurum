package acp

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/mcp"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/tools"
)

type scripted struct {
	text string
}

func (s *scripted) Complete(_ context.Context, _ provider.Request) (provider.Response, error) {
	return provider.Response{
		Content: []provider.Block{{Type: "text", Text: s.text}},
	}, nil
}

type testClient struct {
	mu      sync.Mutex
	updates []sdk.SessionNotification
}

func (c *testClient) CompleteElicitation(context.Context, sdk.CompleteElicitationNotification) error {
	return nil
}
func (c *testClient) CreateElicitation(context.Context, sdk.CreateElicitationRequest) (sdk.CreateElicitationResponse, error) {
	return sdk.CreateElicitationResponse{}, nil
}
func (c *testClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, nil
}
func (c *testClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, nil
}
func (c *testClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{Outcome: sdk.NewRequestPermissionOutcomeSelected("allow_once")}, nil
}
func (c *testClient) SessionUpdate(_ context.Context, n sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, n)
	c.mu.Unlock()
	return nil
}
func (c *testClient) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, nil
}
func (c *testClient) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, nil
}
func (c *testClient) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, nil
}
func (c *testClient) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, nil
}
func (c *testClient) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, nil
}

func TestACPInitializeSessionAndPrompt(t *testing.T) {
	dir := t.TempDir()
	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()
	defer c2aR.Close()
	defer c2aW.Close()
	defer a2cR.Close()
	defer a2cW.Close()

	srv := NewServer(Options{
		Version:    "0.1.0",
		DefaultCwd: dir,
		NewAgent: func(cwd string, _ map[string]mcp.ServerConfig) (*agent.Agent, func()) {
			return &agent.Agent{
				Provider: &scripted{text: "hello from acp"},
				Model:    "test-model",
				Router:   router.New(nil),
				Tools:    &tools.Context{Cwd: cwd, ScratchDir: cwd + "/.scratch"},
				Out:      io.Discard,
			}, nil
		},
	})
	aConn := sdk.NewAgentSideConnection(srv, a2cW, c2aR)
	srv.Bind(aConn)

	cli := &testClient{}
	cConn := sdk.NewClientSideConnection(cli, c2aW, a2cR)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initRes, err := cConn.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		ClientInfo:      &sdk.Implementation{Name: "test-client"},
	})
	if err != nil || initRes.AgentInfo == nil || initRes.AgentInfo.Name != "aurum" {
		t.Fatalf("initialize: %+v err=%v", initRes, err)
	}

	sessRes, err := cConn.NewSession(ctx, sdk.NewSessionRequest{Cwd: dir, McpServers: []sdk.McpServer{}})
	if err != nil || sessRes.SessionId == "" {
		t.Fatalf("new session: %+v err=%v", sessRes, err)
	}

	promptRes, err := cConn.Prompt(ctx, sdk.PromptRequest{
		SessionId: sessRes.SessionId,
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("say hi")},
	})
	if err != nil || promptRes.StopReason != sdk.StopReasonEndTurn {
		t.Fatalf("prompt: %+v err=%v", promptRes, err)
	}

	cli.mu.Lock()
	defer cli.mu.Unlock()
	gotText := false
	for _, u := range cli.updates {
		if u.Update.AgentMessageChunk != nil && u.Update.AgentMessageChunk.Content.Text != nil &&
			strings.Contains(u.Update.AgentMessageChunk.Content.Text.Text, "hello from acp") {
			gotText = true
		}
	}
	if !gotText {
		t.Fatalf("expected agent message chunk update, got %+v", cli.updates)
	}
}
