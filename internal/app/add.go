package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/mcp"
	"github.com/bhavik/aurum/internal/skills"
	"github.com/bhavik/aurum/internal/tools"
	"github.com/bhavik/aurum/internal/ui"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func (ap *app) runAdd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, addUsage())
		return 2
	}
	switch args[0] {
	case "mcp":
		return ap.addMCPCmd(args[1:])
	case "provider":
		return ap.addProviderCmd(args[1:])
	case "skill":
		return ap.addSkillCmd(args[1:])
	case "sandbox":
		return ap.addSandboxCmd(args[1:])
	case "-h", "--help", "help":
		fmt.Println(addUsage())
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown add target %q (expected mcp, provider, skill, or sandbox)\n", args[0])
		return 2
	}
}

func addUsage() string {
	return strings.TrimSpace(`
Usage:
  aurum add mcp <name> [--transport stdio|http|sse] [--command cmd] [--arg a] [--env K=V] [--url u] [--header "K: V"] [--bearer-env ENV] [--oauth] [--project]
  aurum add provider <name> [--type anthropic-compatible|openai-compatible|openai-responses] [--api chat|responses] [--base-url u] [--model m] [--key k | --key-env ENV] [--context N] [--default]
  aurum add skill <name> [--from path] [--description d] [--keywords k1,k2] [--modes code,research] [--global] [--home dir]
  aurum add sandbox <provider> [--type local|docker|daytona|modal|e2b|nebius|brickie] [--base-url u] [--image img] [--key k | --key-env ENV] [--sandbox-id id] [--default]
`)
}

// parseAnyOrder parses flags whether positional arguments appear before or after flags.
func parseAnyOrder(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") {
				if f := fs.Lookup(name); f != nil {
					type boolFlag interface{ IsBoolFlag() bool }
					if bf, ok := f.Value.(boolFlag); !ok || !bf.IsBoolFlag() {
						if i+1 < len(args) {
							i++
							flags = append(flags, args[i])
						}
					}
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	if err := fs.Parse(flags); err != nil {
		return nil, err
	}
	return append(pos, fs.Args()...), nil
}

func (ap *app) addMCPCmd(args []string) int {
	fs := flag.NewFlagSet("add mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	tr := fs.String("transport", "", "stdio | http | sse")
	cmd := fs.String("command", "", "command for stdio transport")
	url := fs.String("url", "", "endpoint URL for http/sse transport")
	bearerEnv := fs.String("bearer-env", "", "env var name for Bearer token")
	oauth := fs.Bool("oauth", false, "enable OAuth 2.1")
	clientID := fs.String("client-id", "", "OAuth client_id")
	project := fs.Bool("project", false, "save to project .aurum/mcp.json instead of ~/.aurum/mcp.json")
	var extraArgs, envVars, headers stringList
	fs.Var(&extraArgs, "arg", "argument for stdio command (repeatable)")
	fs.Var(&envVars, "env", "KEY=VAL for stdio command (repeatable)")
	fs.Var(&headers, "header", `"Key: Value" header for HTTP/SSE (repeatable)`)
	pos, err := parseAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		if !ui.IsTTY(os.Stdin) {
			fmt.Fprintln(os.Stderr, addUsage())
			return 2
		}
		if err := ap.interactiveAddMCP(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	name := pos[0]
	if *cmd == "" && *url == "" && ui.IsTTY(os.Stdin) {
		if err := ap.interactiveAddMCPNamed(name); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	sc := mcp.ServerConfig{Type: *tr, Command: *cmd, Args: extraArgs, URL: *url}
	if len(pos) > 1 && sc.Command != "" {
		sc.Args = append(sc.Args, pos[1:]...)
	}
	if len(envVars) > 0 {
		sc.Env = map[string]string{}
		for _, kv := range envVars {
			k, v, ok := strings.Cut(kv, "=")
			if ok {
				sc.Env[strings.TrimSpace(k)] = v
			}
		}
	}
	if len(headers) > 0 || *bearerEnv != "" {
		sc.Headers = map[string]string{}
		for _, h := range headers {
			k, v, ok := strings.Cut(h, ":")
			if ok {
				sc.Headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		if *bearerEnv != "" {
			sc.Headers["Authorization"] = fmt.Sprintf("Bearer ${%s}", *bearerEnv)
		}
	}
	if *oauth || *clientID != "" {
		sc.OAuth = &struct {
			ClientID string `json:"client_id,omitempty"`
		}{ClientID: *clientID}
	}
	if sc.Kind() == "stdio" && sc.Command == "" {
		fmt.Fprintln(os.Stderr, "stdio MCP server requires --command")
		return 2
	}
	if sc.Kind() != "stdio" && sc.URL == "" {
		fmt.Fprintln(os.Stderr, "http/sse MCP server requires --url")
		return 2
	}
	target := filepath.Join(ap.base, "mcp.json")
	if *project {
		target = filepath.Join(ap.cwd, ".aurum", "mcp.json")
	}
	if err := mcp.SaveServer(target, name, &sc); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if ap.agent != nil && ap.agent.MCP != nil {
		ap.agent.MCP.Add(name, sc)
	}
	fmt.Printf("%s saved MCP server %q (%s) to %s\n", ui.Green("✓"), name, sc.Kind(), target)
	return 0
}

func (ap *app) addProviderCmd(args []string) int {
	fs := flag.NewFlagSet("add provider", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	kind := fs.String("type", "openai-compatible", "anthropic-compatible | openai-compatible | openai-responses")
	apiMode := fs.String("api", "", "wire API for OpenAI providers: chat or responses")
	baseURL := fs.String("base-url", "", "base URL")
	model := fs.String("model", "", "default model ID")
	smallModel := fs.String("small-model", "", "small model ID (optional)")
	key := fs.String("key", "", "API key stored in config.toml (0600)")
	keyEnv := fs.String("key-env", "", "environment variable holding the API key")
	ctxWin := fs.Int("context", 0, "context window in tokens (optional)")
	makeDefault := fs.Bool("default", true, "set as default provider in config.toml")
	pos, err := parseAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		if !ui.IsTTY(os.Stdin) {
			fmt.Fprintln(os.Stderr, addUsage())
			return 2
		}
		if err := ap.interactiveAddProvider(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	name := pos[0]
	if *baseURL == "" || *model == "" {
		fmt.Fprintln(os.Stderr, "provider requires --base-url and --model")
		return 2
	}
	if ap.cfg.Providers == nil {
		ap.cfg.Providers = map[string]config.CustomProvider{}
	}
	ap.cfg.Providers[name] = config.CustomProvider{
		Name:          name,
		Type:          *kind,
		API:           *apiMode,
		BaseURL:       *baseURL,
		Model:         *model,
		SmallModel:    *smallModel,
		Key:           *key,
		KeyEnv:        *keyEnv,
		ContextWindow: *ctxWin,
	}
	if *makeDefault {
		ap.cfg.Provider = name
		ap.cfg.Model = *model
	}
	if err := config.Save(ap.cfgPath, ap.cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s saved provider %q (%s) to %s\n", ui.Green("✓"), name, *kind, ap.cfgPath)
	return 0
}

func (ap *app) addSkillCmd(args []string) int {
	fs := flag.NewFlagSet("add skill", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	from := fs.String("from", "", "local directory or SKILL.md path to copy")
	desc := fs.String("description", "", "short skill description")
	keywords := fs.String("keywords", "", "comma-separated routing keywords")
	modes := fs.String("modes", "code,research", "comma-separated modes (normal,code,research)")
	global := fs.Bool("global", false, "install to global skill home (~/.agents/skills) instead of .aurum/skills")
	skillHome := fs.String("home", "", "override target skills directory")
	pos, err := parseAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		if !ui.IsTTY(os.Stdin) {
			fmt.Fprintln(os.Stderr, addUsage())
			return 2
		}
		if err := ap.interactiveAddSkill(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	name := pos[0]
	baseDir := filepath.Join(ap.cwd, ".aurum", "skills")
	if *global {
		baseDir = ap.globalSkillHome()
	}
	if *skillHome != "" {
		baseDir = *skillHome
	}
	destDir := filepath.Join(baseDir, name)
	if *from != "" {
		if err := copySkillFrom(*from, destDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("%s installed skill %q to %s\n", ui.Green("✓"), name, destDir)
		return 0
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *desc == "" {
		*desc = "Custom skill for " + name
	}
	content := fmt.Sprintf("---\nname: %s\ndescription: %s\nmodes: %s\nkeywords: %s\n---\n\n# %s\n\nInstructions for %s.\n",
		name, *desc, *modes, or(*keywords, name), name, name)
	skillPath := filepath.Join(destDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(content), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s created skill %q at %s\n", ui.Green("✓"), name, skillPath)
	return 0
}

func copySkillFrom(src, destDir string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	if !info.IsDir() {
		return copyFile(src, filepath.Join(destDir, "SKILL.md"))
	}
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(destDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(p, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func promptLine(label string) string {
	fmt.Fprint(os.Stderr, label)
	line, _ := tools.Stdin.ReadString('\n')
	return strings.TrimSpace(line)
}

func (ap *app) interactiveAdd(kind string) {
	if kind == "" {
		pick, err := tools.Pick("add", []string{"mcp", "provider", "skill", "sandbox"}, false)
		if err != nil {
			return
		}
		kind = pick
	}
	var err error
	switch kind {
	case "mcp":
		err = ap.interactiveAddMCP()
	case "provider":
		err = ap.interactiveAddProvider()
	case "skill":
		err = ap.interactiveAddSkill()
	case "sandbox":
		err = ap.interactiveAddSandbox()
	default:
		fmt.Println(ui.Yellow("usage: /add [mcp|provider|skill|sandbox]"))
		return
	}
	if err != nil {
		fmt.Println(ui.Red("add: ") + err.Error())
	}
}

func (ap *app) addSandboxCmd(args []string) int {
	fs := flag.NewFlagSet("add sandbox", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	kind := fs.String("type", "", "local | docker | daytona | modal | e2b | nebius | brickie")
	baseURL := fs.String("base-url", "", "API endpoint URL (optional)")
	image := fs.String("image", "", "container image, snapshot, or template")
	key := fs.String("key", "", "API key stored in config.toml (0600)")
	keyEnv := fs.String("key-env", "", "env var holding the API key")
	sbID := fs.String("sandbox-id", "", "persistent sandbox id to reuse (optional)")
	makeDefault := fs.Bool("default", true, "activate as default sandbox_provider")
	pos, err := parseAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		if !ui.IsTTY(os.Stdin) {
			fmt.Fprintln(os.Stderr, addUsage())
			return 2
		}
		if err := ap.interactiveAddSandbox(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	name := pos[0]
	typ := *kind
	if typ == "" {
		typ = name
	}
	if ap.cfg.SandboxConfigs == nil {
		ap.cfg.SandboxConfigs = map[string]config.SandboxConfig{}
	}
	ap.cfg.SandboxConfigs[name] = config.SandboxConfig{
		Type:      typ,
		BaseURL:   *baseURL,
		Image:     *image,
		APIKey:    *key,
		APIKeyEnv: *keyEnv,
		SandboxID: *sbID,
	}
	if *makeDefault {
		ap.cfg.SandboxProvider = name
	}
	if err := config.Save(ap.cfgPath, ap.cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if ap.agent != nil && ap.agent.Tools != nil {
		ap.agent.Tools.Sandbox = newSandboxPolicy(ap.cfg, ap.cfg.Sandbox, "")
	}
	fmt.Printf("%s saved sandbox provider %q (%s) to %s\n", ui.Green("✓"), name, typ, ap.cfgPath)
	return 0
}

func (ap *app) interactiveAddSandbox() error {
	prov, err := tools.Pick("sandbox provider", []string{"local", "docker", "daytona", "modal", "e2b", "nebius", "brickie"}, false)
	if err != nil {
		return err
	}
	args := []string{prov, "--type", prov}
	if prov != "local" {
		if img := promptLine("Image / template (optional): "); img != "" {
			args = append(args, "--image", img)
		}
	}
	if prov == "daytona" || prov == "modal" || prov == "e2b" || prov == "nebius" || prov == "brickie" {
		if base := promptLine("Base URL override (optional): "); base != "" {
			args = append(args, "--base-url", base)
		}
		if ke := promptLine("API key env var (optional, e.g. DAYTONA_API_KEY): "); ke != "" {
			args = append(args, "--key-env", ke)
		}
	}
	if code := ap.addSandboxCmd(args); code != 0 {
		return fmt.Errorf("failed to configure sandbox provider")
	}
	return nil
}

func (ap *app) interactiveAddMCP() error {
	name := promptLine("MCP server name: ")
	if name == "" {
		return fmt.Errorf("cancelled")
	}
	return ap.interactiveAddMCPNamed(name)
}

func (ap *app) interactiveAddMCPNamed(name string) error {
	tr, err := tools.Pick("transport", []string{"stdio", "http", "sse"}, false)
	if err != nil {
		return err
	}
	var sc mcp.ServerConfig
	sc.Type = tr
	if tr == "stdio" {
		sc.Command = promptLine("Command (e.g. npx): ")
		if sc.Command == "" {
			return fmt.Errorf("command required")
		}
		if rawArgs := promptLine("Args (space-separated, optional): "); rawArgs != "" {
			sc.Args = strings.Fields(rawArgs)
		}
		if rawEnv := promptLine("Env KEY=VAL (space-separated, optional): "); rawEnv != "" {
			sc.Env = map[string]string{}
			for _, kv := range strings.Fields(rawEnv) {
				if k, v, ok := strings.Cut(kv, "="); ok {
					sc.Env[k] = v
				}
			}
		}
	} else {
		sc.URL = promptLine("Server URL: ")
		if sc.URL == "" {
			return fmt.Errorf("URL required")
		}
		authKind, err := tools.Pick("auth", []string{"none", "bearer-env", "oauth"}, false)
		if err == nil {
			switch authKind {
			case "bearer-env":
				envName := promptLine("Bearer token env var (e.g. MCP_TOKEN): ")
				if envName != "" {
					sc.Headers = map[string]string{"Authorization": fmt.Sprintf("Bearer ${%s}", envName)}
				}
			case "oauth":
				cid := promptLine("OAuth client_id (optional): ")
				sc.OAuth = &struct {
					ClientID string `json:"client_id,omitempty"`
				}{ClientID: cid}
			}
		}
	}
	target := filepath.Join(ap.base, "mcp.json")
	if err := mcp.SaveServer(target, name, &sc); err != nil {
		return err
	}
	if ap.agent != nil && ap.agent.MCP != nil {
		ap.agent.MCP.Add(name, sc)
	}
	fmt.Printf("%s added MCP server %q (%s)\n", ui.Green("✓"), name, sc.Kind())
	return nil
}

func (ap *app) interactiveAddProvider() error {
	name := promptLine("Provider profile name (e.g. my-proxy): ")
	if name == "" {
		return fmt.Errorf("cancelled")
	}
	kind, err := tools.Pick("protocol", []string{"anthropic-compatible", "openai-compatible"}, false)
	if err != nil {
		return err
	}
	baseURL := promptLine("Base URL: ")
	model := promptLine("Model name: ")
	if baseURL == "" || model == "" {
		return fmt.Errorf("base URL and model are required")
	}
	keyEnv := promptLine("API key env var (leave blank to enter key directly): ")
	key := ""
	if keyEnv == "" {
		key = readSecret("API key (optional for local): ")
	}
	if ap.cfg.Providers == nil {
		ap.cfg.Providers = map[string]config.CustomProvider{}
	}
	ap.cfg.Providers[name] = config.CustomProvider{
		Name: name, Type: kind, BaseURL: baseURL, Model: model, Key: key, KeyEnv: keyEnv,
	}
	ap.cfg.Provider, ap.cfg.Model = name, model
	ap.saveConfig()
	if ap.agent != nil {
		ap.connect(context.Background())
	}
	fmt.Printf("%s added provider %q (%s · %s)\n", ui.Green("✓"), name, kind, model)
	return nil
}

func (ap *app) interactiveAddSkill() error {
	name := promptLine("Skill name (kebab-case): ")
	if name == "" {
		return fmt.Errorf("cancelled")
	}
	desc := promptLine("Description: ")
	kw := promptLine("Keywords (comma-separated): ")
	scope, _ := tools.Pick("scope", []string{"project (.aurum/skills)", "global (~/.agents/skills)", "aurum (~/.aurum/skills)"}, false)
	args := []string{name}
	if desc != "" {
		args = append(args, "--description", desc)
	}
	if kw != "" {
		args = append(args, "--keywords", kw)
	}
	if strings.HasPrefix(scope, "global") {
		args = append(args, "--global")
	} else if strings.HasPrefix(scope, "aurum") {
		args = append(args, "--home", filepath.Join(ap.base, "skills"))
	}
	if code := ap.addSkillCmd(args); code != 0 {
		return fmt.Errorf("failed to create skill")
	}
	if ap.router != nil {
		ap.router.Skills = skills.Load(ap.skillDirs(ap.cwd)...)
	}
	return nil
}

func (ap *app) globalSkillHome() string {
	if h := os.Getenv("AURUM_SKILLS_HOME"); h != "" {
		return h
	}
	if ap.cfg.SkillsHome != "" {
		return ap.cfg.SkillsHome
	}
	return filepath.Join(ap.home, ".agents", "skills")
}

func (ap *app) skillDirs(cwd string) []string {
	dirs := agent.SkillDirs(cwd, ap.home, ap.base)
	if gh := ap.globalSkillHome(); gh != "" {
		dirs = append([]string{
			filepath.Join(cwd, ".aurum", "skills"),
			filepath.Join(cwd, ".agents", "skills"),
			filepath.Join(cwd, ".claude", "skills"),
			gh,
		}, dirs[3:]...)
	}
	return dirs
}
