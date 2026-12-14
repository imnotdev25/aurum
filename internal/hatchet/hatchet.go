// Package hatchet provides a lightweight REST client for Hatchet Cloud and
// self-hosted Hatchet instances (hatchet-lite / Docker Compose / Kubernetes),
// used by aurum's queue/cron delegation and Brickie sandboxes.
package hatchet

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const DefaultCloudAPIURL = "https://app.hatchet.run"

// Config configures connectivity to hosted Hatchet Cloud or self-hosted Hatchet.
type Config struct {
	Token       string
	TokenEnv    string
	APIURL      string // e.g. https://app.hatchet.run or http://localhost:8888
	ServerURL   string // optional gRPC/server URL override (HATCHET_CLIENT_SERVER_URL)
	TLSStrategy string // tls | mtls | none (self-hosted local)
	TenantID    string
	Client      *http.Client
}

// Client talks to Hatchet's HTTP/REST v1 API.
type Client struct {
	Token       string
	APIURL      string
	ServerURL   string
	TLSStrategy string
	TenantID    string
	HTTP        *http.Client
}

// NewClient builds a Client from explicit Config plus Hatchet env vars and JWT claims.
func NewClient(cfg Config) (*Client, error) {
	tok := cfg.Token
	if tok == "" && cfg.TokenEnv != "" {
		tok = os.Getenv(cfg.TokenEnv)
	}
	if tok == "" {
		tok = os.Getenv("HATCHET_CLIENT_TOKEN")
	}
	if tok == "" {
		return nil, fmt.Errorf("hatchet requires HATCHET_CLIENT_TOKEN (from Hatchet Cloud or self-hosted dashboard/hatchet-admin)")
	}

	claims := parseJWTClaims(tok)
	tenant := firstNonEmpty(cfg.TenantID, os.Getenv("HATCHET_CLIENT_TENANT_ID"), claims.Sub)
	if tenant == "" {
		return nil, fmt.Errorf("could not determine Hatchet tenant ID (set tenant_id or use a valid HATCHET_CLIENT_TOKEN)")
	}

	apiURL := firstNonEmpty(
		cfg.APIURL,
		os.Getenv("HATCHET_CLIENT_API_URL"),
		cfg.ServerURL,
		os.Getenv("HATCHET_CLIENT_SERVER_URL"),
		claims.ServerURL,
		DefaultCloudAPIURL,
	)
	apiURL = strings.TrimRight(apiURL, "/")

	serverURL := firstNonEmpty(
		cfg.ServerURL,
		os.Getenv("HATCHET_CLIENT_SERVER_URL"),
		claims.GRPCAddress,
	)
	tlsStrat := strings.ToLower(firstNonEmpty(
		cfg.TLSStrategy,
		os.Getenv("HATCHET_CLIENT_TLS_STRATEGY"),
	))

	hc := cfg.Client
	if hc == nil {
		tr := &http.Transport{}
		if tlsStrat == "none" {
			tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // self-hosted dev instances
		}
		hc = &http.Client{Timeout: 45 * time.Second, Transport: tr}
	}

	return &Client{
		Token:       tok,
		APIURL:      apiURL,
		ServerURL:   serverURL,
		TLSStrategy: tlsStrat,
		TenantID:    tenant,
		HTTP:        hc,
	}, nil
}

// Mode reports whether this client targets hosted Hatchet Cloud or self-hosted.
func (c *Client) Mode() string {
	if c == nil {
		return "unconfigured"
	}
	if strings.Contains(strings.ToLower(c.APIURL), "hatchet.run") {
		return "cloud"
	}
	return "self-hosted"
}

type jwtClaims struct {
	Sub         string `json:"sub"`
	ServerURL   string `json:"server_url"`
	GRPCAddress string `json:"grpc_broadcast_address"`
}

func parseJWTClaims(tok string) jwtClaims {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return jwtClaims{}
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return jwtClaims{}
	}
	var c jwtClaims
	_ = json.Unmarshal(b, &c)
	return c
}

// RunDetails mirrors V1WorkflowRunDetails from Hatchet's v1 OpenAPI schema.
type RunDetails struct {
	Run struct {
		Metadata struct {
			ID string `json:"id"`
		} `json:"metadata"`
		Status string `json:"status"` // QUEUED | RUNNING | COMPLETED | CANCELLED | FAILED
	} `json:"run"`
	Tasks []struct {
		Status       string          `json:"status"`
		Output       json.RawMessage `json:"output"`
		ErrorMessage string          `json:"errorMessage"`
	} `json:"tasks"`
}

// Output returns the first completed task's output payload or error details.
func (d RunDetails) Output() json.RawMessage {
	for _, t := range d.Tasks {
		if len(t.Output) > 0 && string(t.Output) != "null" && string(t.Output) != "{}" {
			return t.Output
		}
	}
	if len(d.Tasks) > 0 {
		return d.Tasks[0].Output
	}
	return nil
}

// ErrorMessage returns the task failure message if any task failed.
func (d RunDetails) ErrorMessage() string {
	for _, t := range d.Tasks {
		if t.ErrorMessage != "" {
			return t.ErrorMessage
		}
	}
	return ""
}

// CronTrigger describes a created Hatchet cron workflow trigger.
type CronTrigger struct {
	Metadata struct {
		ID string `json:"id"`
	} `json:"metadata"`
	CronName       string `json:"cronName"`
	CronExpression string `json:"cronExpression"`
}

// TriggerRun submits a workflow run via POST /api/v1/stable/tenants/{tenant}/workflow-runs/trigger.
func (c *Client) TriggerRun(ctx context.Context, workflowName string, input any, metadata map[string]string) (string, error) {
	if input == nil {
		input = map[string]any{}
	}
	if metadata == nil {
		metadata = map[string]string{}
	}
	reqBody := map[string]any{
		"workflowName":       workflowName,
		"input":              input,
		"additionalMetadata": metadata,
	}
	var out RunDetails
	u := fmt.Sprintf("%s/api/v1/stable/tenants/%s/workflow-runs/trigger", c.APIURL, c.TenantID)
	if err := c.doJSON(ctx, "POST", u, reqBody, &out); err != nil {
		return "", err
	}
	if out.Run.Metadata.ID == "" {
		return "", fmt.Errorf("hatchet trigger returned empty workflow run id")
	}
	return out.Run.Metadata.ID, nil
}

// GetRun retrieves run status and task outputs via GET /api/v1/stable/workflow-runs/{id}.
func (c *Client) GetRun(ctx context.Context, runID string) (RunDetails, error) {
	var out RunDetails
	u := fmt.Sprintf("%s/api/v1/stable/workflow-runs/%s", c.APIURL, runID)
	err := c.doJSON(ctx, "GET", u, nil, &out)
	return out, err
}

// RunAndWait triggers a workflow run and polls until COMPLETED, FAILED, or CANCELLED.
func (c *Client) RunAndWait(ctx context.Context, workflowName string, input any, metadata map[string]string) (RunDetails, error) {
	runID, err := c.TriggerRun(ctx, workflowName, input, metadata)
	if err != nil {
		return RunDetails{}, err
	}
	wait := 120 * time.Millisecond
	for {
		det, err := c.GetRun(ctx, runID)
		if err != nil {
			return RunDetails{}, err
		}
		switch det.Run.Status {
		case "COMPLETED":
			return det, nil
		case "FAILED", "CANCELLED":
			msg := det.ErrorMessage()
			if msg == "" {
				msg = "workflow run " + strings.ToLower(det.Run.Status)
			}
			return det, fmt.Errorf("hatchet run %s: %s", runID, msg)
		}
		select {
		case <-ctx.Done():
			return det, ctx.Err()
		case <-time.After(wait):
			if wait < time.Second {
				wait *= 2
			}
		}
	}
}

// CreateCron registers a cron schedule in Hatchet via POST /api/v1/tenants/{tenant}/workflows/{workflow}/crons.
func (c *Client) CreateCron(ctx context.Context, workflowName, cronName, expr string, input any, metadata map[string]string) (CronTrigger, error) {
	if input == nil {
		input = map[string]any{}
	}
	if metadata == nil {
		metadata = map[string]string{}
	}
	reqBody := map[string]any{
		"cronName":           cronName,
		"cronExpression":     expr,
		"input":              input,
		"additionalMetadata": metadata,
	}
	var out CronTrigger
	u := fmt.Sprintf("%s/api/v1/tenants/%s/workflows/%s/crons", c.APIURL, c.TenantID, workflowName)
	err := c.doJSON(ctx, "POST", u, reqBody, &out)
	return out, err
}

// CancelRuns cancels active workflow runs by ID.
func (c *Client) CancelRuns(ctx context.Context, runIDs []string) error {
	if len(runIDs) == 0 {
		return nil
	}
	u := fmt.Sprintf("%s/api/v1/tenants/%s/workflows/cancel", c.APIURL, c.TenantID)
	return c.doJSON(ctx, "POST", u, map[string]any{"workflowRunIds": runIDs}, nil)
}

// Ready checks whether the Hatchet API server responds on /api/ready.
func (c *Client) Ready(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "GET", c.APIURL+"/api/ready", nil)
	if err != nil {
		return err
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 400 {
		return fmt.Errorf("hatchet /api/ready returned %d", res.StatusCode)
	}
	return nil
}

func (c *Client) doJSON(ctx context.Context, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		return fmt.Errorf("hatchet %d: %.300s", res.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
