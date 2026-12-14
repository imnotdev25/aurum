package hatchet

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func makeTestJWT(tenant, serverURL string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]string{"sub": tenant, "server_url": serverURL})
	return hdr + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestNewClientParsesTokenClaimsAndRunsWorkflowAndCron(t *testing.T) {
	const tenant = "707d0855-80ab-4e1f-a156-f1c4546cbf52"
	var sawTrigger, sawCron bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/stable/tenants/"+tenant+"/workflow-runs/trigger":
			sawTrigger = true
			_ = json.NewEncoder(w).Encode(map[string]any{"run": map[string]any{"metadata": map[string]any{"id": "run-123"}, "status": "QUEUED"}})
		case r.Method == "GET" && r.URL.Path == "/api/v1/stable/workflow-runs/run-123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"run":   map[string]any{"metadata": map[string]any{"id": "run-123"}, "status": "COMPLETED"},
				"tasks": []map[string]any{{"status": "COMPLETED", "output": map[string]any{"ok": true}}},
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/tenants/"+tenant+"/workflows/aurum-cron/crons":
			sawCron = true
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"id": "cron-1"}, "cronName": "nightly", "cronExpression": "0 0 * * *"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tok := makeTestJWT(tenant, srv.URL)
	c, err := NewClient(Config{Token: tok, TLSStrategy: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if c.TenantID != tenant || c.APIURL != srv.URL || c.Mode() != "self-hosted" {
		t.Fatalf("unexpected client fields: %+v", c)
	}

	det, err := c.RunAndWait(context.Background(), "demo-wf", map[string]any{"x": 1}, nil)
	if err != nil {
		t.Fatalf("RunAndWait: %v", err)
	}
	if !sawTrigger || !strings.Contains(string(det.Output()), `"ok":true`) {
		t.Fatalf("unexpected run output: %s", det.Output())
	}

	cron, err := c.CreateCron(context.Background(), "aurum-cron", "nightly", "0 0 * * *", map[string]any{"prompt": "hi"}, nil)
	if err != nil || !sawCron || cron.Metadata.ID != "cron-1" {
		t.Fatalf("CreateCron: %+v err=%v", cron, err)
	}
}
