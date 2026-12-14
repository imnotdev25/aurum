package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bhavik/aurum/internal/hatchet"
)

const brickieWorkflow = "brickie-sandbox"

// runBrickie executes script inside a Brickie durable sandbox via Hatchet
// (Cloud or self-hosted) using Brickie's brickie-sandbox wire contract.
func runBrickie(ctx context.Context, r *RemoteConfig, script string) (string, error) {
	hc, err := hatchet.NewClient(hatchet.Config{
		Token:    r.resolveKey("HATCHET_CLIENT_TOKEN"),
		APIURL:   r.BaseURL,
		Client:   r.httpClient(),
		TenantID: "",
	})
	if err != nil {
		return "", fmt.Errorf("brickie: %w", err)
	}

	img := r.Image
	if img == "" {
		img = "alpine:3"
	}
	id := r.SandboxID
	ephemeral := id == ""
	fn := "$create"
	if !ephemeral {
		fn = "$connect"
	}
	initReq := map[string]any{
		"fn":        fn,
		"input":     map[string]any{},
		"image":     img,
		"idleTtlMs": 900_000,
	}
	if id != "" {
		initReq["sandboxId"] = id
	}
	initDet, err := hc.RunAndWait(ctx, brickieWorkflow, initReq, map[string]string{
		"hatchet.sandbox.fn":    fn,
		"hatchet.sandbox.image": img,
	})
	if err != nil {
		return "", fmt.Errorf("brickie %s: %w", fn, err)
	}
	var initOut struct {
		SandboxID string `json:"sandboxId"`
	}
	_ = json.Unmarshal(initDet.Output(), &initOut)
	if initOut.SandboxID != "" {
		id = initOut.SandboxID
	}
	if id == "" {
		return "", fmt.Errorf("brickie %s returned empty sandboxId", fn)
	}
	if ephemeral {
		defer func() {
			_, _ = hc.TriggerRun(context.Background(), brickieWorkflow, map[string]any{
				"fn":        "$destroy",
				"sandboxId": id,
				"input":     map[string]any{},
			}, map[string]string{"hatchet.sandbox.fn": "$destroy", "hatchet.sandbox.id": id})
		}()
	}

	execDet, err := hc.RunAndWait(ctx, brickieWorkflow, map[string]any{
		"fn":        "$command",
		"sandboxId": id,
		"input": map[string]any{
			"cmd":       script,
			"timeoutMs": 600_000,
		},
	}, map[string]string{
		"hatchet.sandbox.fn": "$command",
		"hatchet.sandbox.id": id,
	})
	if err != nil {
		return "", fmt.Errorf("brickie $command: %w", err)
	}
	var turn struct {
		Output struct {
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			ExitCode int    `json:"exitCode"`
		} `json:"output"`
		SnapshotID string `json:"snapshotId"`
	}
	if err := json.Unmarshal(execDet.Output(), &turn); err != nil {
		return "", fmt.Errorf("brickie decode output: %w", err)
	}
	out := strings.TrimSpace(turn.Output.Stdout)
	if errText := strings.TrimSpace(turn.Output.Stderr); errText != "" {
		if out != "" {
			out += "\n" + errText
		} else {
			out = errText
		}
	}
	if turn.Output.ExitCode != 0 {
		return fmt.Sprintf("%s\n[exit: %d]", out, turn.Output.ExitCode), nil
	}
	if out == "" {
		return "(no output)", nil
	}
	return out, nil
}
