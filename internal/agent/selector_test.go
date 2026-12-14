package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/refine"
	"github.com/bhavik/aurum/internal/skills"
)

func TestFullToolsExposedWithoutSmallModelPruningAndLoadSkillWorks(t *testing.T) {
	mainProv := &scripted{responses: []provider.Response{
		toolUse("1", loadSkillName, map[string]string{"name": "deploy-guide"}),
		text("done"),
	}}
	// Refiner must NOT be called for intent prediction or tool selection.
	smallProv := &scripted{responses: []provider.Response{
		text(`should not be called for routing`),
	}}
	a, dir := newAgent(t, mainProv)
	a.Refiner = &refine.Refiner{Provider: smallProv, Model: "small-fast"}

	skillDir := filepath.Join(dir, ".aurum", "skills", "deploy-guide")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: deploy-guide\ndescription: Zero-downtime rollout checklist\nkeywords: xyzzy_deploy\n---\n\nAlways run health checks before cutting over."), 0o644)
	a.Router.Skills = skills.Load(SkillDirs(dir, t.TempDir(), t.TempDir())...)

	out, err := a.Turn(context.Background(), "help me fix app.go and release it")
	if err != nil || out != "done" {
		t.Fatalf("Turn: %q err=%v", out, err)
	}
	if len(smallProv.requests) != 0 {
		t.Fatalf("expected 0 small-model routing/tool calls, got %d", len(smallProv.requests))
	}
	if len(mainProv.requests) < 2 {
		t.Fatalf("expected 2 main model calls (load_skill + final), got %d", len(mainProv.requests))
	}
	// All code-mode tools + load_skill should be exposed without top-5 pruning.
	req0 := mainProv.requests[0]
	if len(req0.Tools) < 10 {
		t.Fatalf("expected unpruned full tool set (>=10 tools), got %d", len(req0.Tools))
	}
	if !strings.Contains(req0.System, "<available_skills>") || !strings.Contains(req0.System, "deploy-guide: Zero-downtime rollout checklist") {
		t.Fatalf("expected all installed skills advertised in <available_skills>, got:\n%s", req0.System)
	}
	// Step 2 tool_result contains loaded SKILL.md body.
	raw2, _ := mainProv.requests[1].Messages[len(mainProv.requests[1].Messages)-1].Content[0].Content, ""
	if !strings.Contains(raw2, "Always run health checks before cutting over.") {
		t.Fatalf("expected load_skill to return SKILL.md body, got %q", raw2)
	}
}

func TestCustomizablePromptsSystemMDAndGlobalDotAgentsSkills(t *testing.T) {
	p := &scripted{responses: []provider.Response{text("ok")}}
	a, dir := newAgent(t, p)

	home := t.TempDir()
	aurumHome := t.TempDir()
	globalSkillDir := filepath.Join(home, ".agents", "skills", "fastapi-pro")
	if err := os.MkdirAll(globalSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(globalSkillDir, "SKILL.md"), []byte("---\nname: fastapi-pro\ndescription: FastAPI helper\nmodes: code\nkeywords: fastapi\n---\n\nUse AsyncClient tests."), 0o644)

	a.Router.Skills = skills.Load(SkillDirs(dir, home, aurumHome)...)
	a.Prompts = config.PromptConfig{
		SystemPrompt:       "CUSTOM BASE PROMPT",
		AppendInstructions: "ALWAYS KEEP FUNCTIONS PURE",
	}
	sysFile := filepath.Join(aurumHome, "SYSTEM.md")
	_ = os.WriteFile(sysFile, []byte("GLOBAL SYSTEM OVERRIDE"), 0o644)
	a.GlobalSystemPath = sysFile
	a.DisabledTools = []string{"bash"}
	a.DisabledComponents = []string{"taste"}

	if _, err := a.Turn(context.Background(), "fix and write code for fastapi route in app.py"); err != nil {
		t.Fatal(err)
	}
	req := p.requests[0]
	for _, want := range []string{"CUSTOM BASE PROMPT", "ALWAYS KEEP FUNCTIONS PURE", "GLOBAL SYSTEM OVERRIDE", "Use AsyncClient tests."} {
		if !strings.Contains(req.System, want) {
			t.Fatalf("expected %q in customized system prompt:\n%s", want, req.System)
		}
	}
	for _, ts := range req.Tools {
		if ts.Name == "bash" {
			t.Fatal("disabled tool bash should not be exposed to model")
		}
	}
}
