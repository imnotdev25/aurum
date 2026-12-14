package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// ProviderSpec describes a supported sandbox execution backend.
type ProviderSpec struct {
	ID      string
	Name    string
	Kind    string // local | container | cloud
	KeyEnv  string
	BaseURL string
	Bin     string
}

var Providers = []ProviderSpec{
	{ID: "local", Name: "Native OS (Seatbelt / bwrap)", Kind: "local"},
	{ID: "docker", Name: "Docker Container", Kind: "container", Bin: "docker"},
	{ID: "daytona", Name: "Daytona Sandbox", Kind: "cloud", KeyEnv: "DAYTONA_API_KEY", BaseURL: "https://app.daytona.io/api", Bin: "daytona"},
	{ID: "modal", Name: "Modal Sandbox", Kind: "cloud", KeyEnv: "MODAL_TOKEN_ID", Bin: "modal"},
	{ID: "e2b", Name: "E2B MicroVM Sandbox", Kind: "cloud", KeyEnv: "E2B_API_KEY", BaseURL: "https://api.e2b.app", Bin: "e2b"},
	{ID: "nebius", Name: "Nebius Sandbox", Kind: "cloud", KeyEnv: "NEBIUS_API_KEY", BaseURL: "https://api.tokenfactory.nebius.com/v1", Bin: "nebius"},
	{ID: "brickie", Name: "Brickie Self-Hosted Sandbox (Hatchet)", Kind: "cloud", KeyEnv: "HATCHET_CLIENT_TOKEN", BaseURL: "http://localhost:8888", Bin: "brickie"},
}

// RemoteConfig holds optional connection settings for container or cloud sandboxes.
type RemoteConfig struct {
	Provider  string // local | docker | daytona | modal | e2b | nebius
	BaseURL   string
	APIKey    string
	APIKeyEnv string
	Image     string // container image or sandbox template/snapshot
	SandboxID string // optional persistent sandbox id to reuse
	Client    *http.Client
}

// IsRemote reports whether execution delegates to a container or cloud sandbox provider.
func (p *Policy) IsRemote() bool {
	return p != nil && p.Remote != nil && p.Remote.Provider != "" && p.Remote.Provider != "local"
}

// ProviderName returns the configured sandbox provider ID ("local" by default).
func (p *Policy) ProviderName() string {
	if p != nil && p.Remote != nil && p.Remote.Provider != "" {
		return p.Remote.Provider
	}
	return "local"
}

// ProviderStatus returns a short readiness label for a ProviderSpec.
func ProviderStatus(s ProviderSpec, cfg *RemoteConfig) string {
	if s.ID == "local" {
		if b := Backend(); b != "" {
			return "ready (" + b + ")"
		}
		return "fallback (host shell)"
	}
	if cfg != nil && (cfg.APIKey != "" || (cfg.APIKeyEnv != "" && os.Getenv(cfg.APIKeyEnv) != "")) {
		return "configured"
	}
	if s.KeyEnv != "" && os.Getenv(s.KeyEnv) != "" {
		return "key set ($" + s.KeyEnv + ")"
	}
	if s.Bin != "" {
		if _, err := exec.LookPath(s.Bin); err == nil {
			return "cli ready (" + s.Bin + ")"
		}
	}
	return "not configured"
}

func (r *RemoteConfig) resolveKey(defEnv string) string {
	if r != nil {
		if r.APIKeyEnv != "" {
			if v := os.Getenv(r.APIKeyEnv); v != "" {
				return v
			}
		}
		if r.APIKey != "" {
			return r.APIKey
		}
	}
	if defEnv != "" {
		return os.Getenv(defEnv)
	}
	return ""
}

func (r *RemoteConfig) baseURL(def string) string {
	if r != nil && r.BaseURL != "" {
		return strings.TrimRight(r.BaseURL, "/")
	}
	return strings.TrimRight(def, "/")
}

func (r *RemoteConfig) httpClient() *http.Client {
	if r != nil && r.Client != nil {
		return r.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

// Run executes script via the configured remote/container sandbox provider.
func (p *Policy) Run(ctx context.Context, dir, script string) (string, error) {
	if !p.IsRemote() {
		cmd := p.Cmd(ctx, dir, script)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		if err != nil {
			return fmt.Sprintf("%s\n[exit: %v]", out.String(), err), nil
		}
		if out.Len() == 0 {
			return "(no output)", nil
		}
		return out.String(), nil
	}

	r := p.Remote
	switch strings.ToLower(r.Provider) {
	case "docker":
		return runDocker(ctx, p, r, dir, script)
	case "daytona":
		return runDaytona(ctx, r, script)
	case "e2b":
		return runE2B(ctx, r, script)
	case "modal":
		return runModal(ctx, r, script)
	case "nebius":
		return runNebius(ctx, r, script)
	case "brickie":
		return runBrickie(ctx, r, script)
	default:
		return "", fmt.Errorf("unknown sandbox provider %q", r.Provider)
	}
}

func runDocker(ctx context.Context, p *Policy, r *RemoteConfig, dir, script string) (string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", fmt.Errorf("docker binary not found in PATH")
	}
	img := r.Image
	if img == "" {
		img = "alpine:latest"
	}
	args := []string{"run", "--rm", "-v", dir + ":/workspace", "-w", "/workspace"}
	if !p.Network {
		args = append(args, "--network=none")
	}
	args = append(args, img, "sh", "-c", script)
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		return fmt.Sprintf("%s\n[exit: %v]", out.String(), err), nil
	}
	if out.Len() == 0 {
		return "(no output)", nil
	}
	return out.String(), nil
}

func runDaytona(ctx context.Context, r *RemoteConfig, script string) (string, error) {
	key := r.resolveKey("DAYTONA_API_KEY")
	if key == "" {
		if bin, err := findFirstBin("daytona", "daytona-v0"); err == nil {
			return runCLI(ctx, bin, "exec", script)
		}
		return "", fmt.Errorf("daytona requires DAYTONA_API_KEY (or daytona CLI)")
	}
	base := r.baseURL("https://app.daytona.io/api")
	id := r.SandboxID
	ephemeral := id == ""
	if ephemeral {
		payload := map[string]any{}
		if r.Image != "" {
			payload["snapshot"] = r.Image
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := jsonReq(ctx, r.httpClient(), "POST", base+"/sandbox", key, payload, &created); err != nil {
			return "", fmt.Errorf("daytona create sandbox: %w", err)
		}
		if created.ID == "" {
			return "", fmt.Errorf("daytona create sandbox: empty id")
		}
		id = created.ID
		defer func() {
			delCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = jsonReq(delCtx, r.httpClient(), "DELETE", base+"/sandbox/"+id, key, nil, nil)
		}()
	}
	var execRes struct {
		ExitCode int    `json:"exitCode"`
		Result   string `json:"result"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	execURL := fmt.Sprintf("%s/toolbox/%s/toolbox/process/execute", base, id)
	if err := jsonReq(ctx, r.httpClient(), "POST", execURL, key, map[string]any{"command": script}, &execRes); err != nil {
		return "", fmt.Errorf("daytona exec: %w", err)
	}
	out := execRes.Result
	if out == "" {
		out = strings.TrimSpace(execRes.Stdout + "\n" + execRes.Stderr)
	}
	if execRes.ExitCode != 0 {
		return fmt.Sprintf("%s\n[exit: %d]", out, execRes.ExitCode), nil
	}
	if out == "" {
		return "(no output)", nil
	}
	return out, nil
}

func runE2B(ctx context.Context, r *RemoteConfig, script string) (string, error) {
	key := r.resolveKey("E2B_API_KEY")
	if key == "" {
		if bin, err := findFirstBin("e2b"); err == nil {
			return runCLI(ctx, bin, "sandbox", "exec", script)
		}
		return "", fmt.Errorf("e2b requires E2B_API_KEY")
	}
	base := r.baseURL("https://api.e2b.app")
	id := r.SandboxID
	if id == "" {
		tmpl := r.Image
		if tmpl == "" {
			tmpl = "base"
		}
		var created struct {
			SandboxID string `json:"sandboxID"`
		}
		if err := jsonReq(ctx, r.httpClient(), "POST", base+"/sandboxes", key, map[string]any{"templateID": tmpl}, &created); err != nil {
			return "", fmt.Errorf("e2b create sandbox: %w", err)
		}
		if created.SandboxID == "" {
			return "", fmt.Errorf("e2b create sandbox: empty sandboxID")
		}
		id = created.SandboxID
		defer func() {
			delCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = jsonReq(delCtx, r.httpClient(), "DELETE", base+"/sandboxes/"+id, key, nil, nil)
		}()
	}
	var res struct {
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		ExitCode int    `json:"exitCode"`
	}
	if err := jsonReq(ctx, r.httpClient(), "POST", fmt.Sprintf("%s/sandboxes/%s/commands", base, id), key, map[string]any{"cmd": script}, &res); err != nil {
		return "", fmt.Errorf("e2b exec: %w", err)
	}
	out := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	if res.ExitCode != 0 {
		return fmt.Sprintf("%s\n[exit: %d]", out, res.ExitCode), nil
	}
	if out == "" {
		return "(no output)", nil
	}
	return out, nil
}

func runModal(ctx context.Context, r *RemoteConfig, script string) (string, error) {
	if base := r.baseURL(""); base != "" {
		key := r.resolveKey("MODAL_TOKEN_SECRET")
		var res struct {
			Output   string `json:"output"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			ExitCode int    `json:"exit_code"`
		}
		if err := jsonReq(ctx, r.httpClient(), "POST", base+"/exec", key, map[string]any{
			"command": script, "image": r.Image, "sandbox_id": r.SandboxID,
		}, &res); err != nil {
			return "", fmt.Errorf("modal exec: %w", err)
		}
		out := res.Output
		if out == "" {
			out = strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
		}
		if res.ExitCode != 0 {
			return fmt.Sprintf("%s\n[exit: %d]", out, res.ExitCode), nil
		}
		if out == "" {
			return "(no output)", nil
		}
		return out, nil
	}
	bin, err := findFirstBin("modal")
	if err != nil {
		return "", fmt.Errorf("modal requires either base_url (Modal web endpoint) or modal CLI in PATH")
	}
	if r.SandboxID != "" {
		return runCLI(ctx, bin, "container", "exec", r.SandboxID, "--", "sh", "-c", script)
	}
	img := r.Image
	if img == "" {
		img = "python:3.12-slim"
	}
	return runCLI(ctx, bin, "shell", "--image", img, "-c", script)
}

func runNebius(ctx context.Context, r *RemoteConfig, script string) (string, error) {
	key := r.resolveKey("NEBIUS_API_KEY")
	if key == "" {
		if bin, err := findFirstBin("nebius"); err == nil {
			return runCLI(ctx, bin, "sandbox", "exec", script)
		}
		return "", fmt.Errorf("nebius requires NEBIUS_API_KEY (or nebius CLI)")
	}
	base := r.baseURL("https://api.tokenfactory.nebius.com/v1")
	id := r.SandboxID
	if id == "" {
		payload := map[string]any{}
		if r.Image != "" {
			payload["image"] = r.Image
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := jsonReq(ctx, r.httpClient(), "POST", base+"/sandboxes", key, payload, &created); err != nil {
			return "", fmt.Errorf("nebius create sandbox: %w", err)
		}
		id = created.ID
		if id != "" {
			defer func() {
				delCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = jsonReq(delCtx, r.httpClient(), "DELETE", base+"/sandboxes/"+id, key, nil, nil)
			}()
		}
	}
	var res struct {
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		ExitCode int    `json:"exit_code"`
	}
	execURL := fmt.Sprintf("%s/sandboxes/%s/exec", base, id)
	if err := jsonReq(ctx, r.httpClient(), "POST", execURL, key, map[string]any{"command": script}, &res); err != nil {
		return "", fmt.Errorf("nebius exec: %w", err)
	}
	out := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	if res.ExitCode != 0 {
		return fmt.Sprintf("%s\n[exit: %d]", out, res.ExitCode), nil
	}
	if out == "" {
		return "(no output)", nil
	}
	return out, nil
}

func findFirstBin(names ...string) (string, error) {
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("not found")
}

func runCLI(ctx context.Context, bin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		return fmt.Sprintf("%s\n[exit: %v]", out.String(), err), nil
	}
	if out.Len() == 0 {
		return "(no output)", nil
	}
	return out.String(), nil
}

func jsonReq(ctx context.Context, client *http.Client, method, url, key string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("http %d: %.300s", res.StatusCode, data)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}
