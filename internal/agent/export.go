package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/provider"
)

// ExportSession renders a session into "html", "markdown"/"md", or "jsonl".
func ExportSession(s Session, model string, u provider.Usage, format string) (string, error) {
	if s.Title == "" {
		s.Title = title(s.History)
	}
	if s.Created.IsZero() {
		s.Created = time.Now()
	}
	if s.Updated.IsZero() {
		s.Updated = time.Now()
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jsonl":
		return exportJSONL(s)
	case "md", "markdown", "":
		return exportMarkdown(s, model, u), nil
	case "html", "htm":
		return exportHTML(s, model, u), nil
	default:
		return "", fmt.Errorf("unsupported export format %q (use html, markdown, or jsonl)", format)
	}
}

// Export renders the agent's current live session into html, markdown, or jsonl.
func (a *Agent) Export(format string) (string, error) {
	snap := a.HistorySnapshot()
	if len(snap) == 0 {
		return "", fmt.Errorf("nothing to export: current session has no messages")
	}
	sess := Session{
		ID:      or(a.Session, "current"),
		Cwd:     a.Tools.Cwd,
		Title:   or(a.SessionTitle, title(snap)),
		Created: a.created,
		Updated: time.Now(),
		History: snap,
	}
	todos, _ := json.Marshal(a.Tools.Todos)
	sess.Todos = todos
	a.mu.Lock()
	u := a.Usage
	a.mu.Unlock()
	return ExportSession(sess, a.Model, u, format)
}

func exportJSONL(s Session) (string, error) {
	var buf bytes.Buffer
	meta, err := json.Marshal(sessionLine{
		Type:    "meta",
		ID:      s.ID,
		Cwd:     s.Cwd,
		Title:   s.Title,
		Created: s.Created,
		Updated: s.Updated,
		Todos:   s.Todos,
	})
	if err != nil {
		return "", err
	}
	buf.Write(meta)
	buf.WriteByte('\n')
	for i := range s.History {
		m := s.History[i]
		line, err := json.Marshal(sessionLine{Type: "message", Message: &m})
		if err != nil {
			continue
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.String(), nil
}

func exportMarkdown(s Session, model string, u provider.Usage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", or(s.Title, "Aurum Conversation"))
	fmt.Fprintf(&b, "- **Session ID**: `%s`\n", or(s.ID, "current"))
	if s.Cwd != "" {
		fmt.Fprintf(&b, "- **Workspace**: `%s`\n", s.Cwd)
	}
	if model != "" {
		fmt.Fprintf(&b, "- **Model**: `%s`\n", model)
	}
	fmt.Fprintf(&b, "- **Exported**: %s\n", time.Now().Format(time.RFC3339))
	if u.In > 0 || u.Out > 0 {
		cost := provider.EstimateCost(model, u)
		fmt.Fprintf(&b, "- **Usage**: %s in / %s out (est. $%.4f)\n", tok(u.In), tok(u.Out), cost)
	}
	b.WriteString("\n---\n\n")

	for _, m := range s.History {
		speaker := "Aurum"
		if m.Role == "user" {
			speaker = "You"
		}
		fmt.Fprintf(&b, "## %s\n\n", speaker)
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if strings.TrimSpace(blk.Text) != "" {
					b.WriteString(blk.Text)
					b.WriteString("\n\n")
				}
			case "image":
				if blk.Source != nil {
					fmt.Fprintf(&b, "*[Attached image: %s]*\n\n", blk.Source.MediaType)
				}
			case "thinking":
				if strings.TrimSpace(blk.Thinking) != "" {
					fmt.Fprintf(&b, "<details>\n<summary>Thinking</summary>\n\n```\n%s\n```\n\n</details>\n\n", blk.Thinking)
				}
			case "tool_use":
				fmt.Fprintf(&b, "> **Tool call:** `%s`\n> ```json\n> %s\n> ```\n\n", blk.Name, strings.ReplaceAll(string(blk.Input), "\n", "\n> "))
			case "tool_result":
				status := "Result"
				if blk.IsError {
					status = "Error"
				}
				fmt.Fprintf(&b, "<details>\n<summary>Tool %s</summary>\n\n```\n%s\n```\n\n</details>\n\n", status, blk.Content)
			}
		}
	}
	return strings.TrimSpace(b.String()) + "\n"
}

func exportHTML(s Session, model string, u provider.Usage) string {
	var b strings.Builder
	cost := provider.EstimateCost(model, u)
	esc := html.EscapeString
	fmt.Fprintf(&b, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>%s — aurum export</title>
<style>
  :root {
    --bg: #0f1014;
    --panel: #171921;
    --border: #2a2e3d;
    --text: #e6e8ef;
    --muted: #9aa0b4;
    --gold: #f5c451;
    --cyan: #56d4dd;
    --green: #69db7c;
    --red: #ff6b6b;
  }
  * { box-sizing: border-box; }
  body {
    margin: 0; padding: 32px 18px;
    background: var(--bg); color: var(--text);
    font-family: ui-sans-serif, system-ui, -apple-system, Segoe UI, Roboto, sans-serif;
    line-height: 1.6;
  }
  .wrap { max-width: 920px; margin: 0 auto; }
  header {
    background: var(--panel); border: 1px solid var(--border);
    border-left: 4px solid var(--gold); border-radius: 10px;
    padding: 18px 22px; margin-bottom: 24px;
  }
  header h1 { margin: 0 0 8px; font-size: 1.35rem; color: var(--gold); }
  .meta { display: flex; flex-wrap: wrap; gap: 10px 18px; font-size: 0.85rem; color: var(--muted); }
  .badge { background: rgba(245,196,81,0.12); color: var(--gold); padding: 2px 8px; border-radius: 999px; font-family: ui-monospace, monospace; }
  .msg {
    background: var(--panel); border: 1px solid var(--border);
    border-radius: 10px; padding: 16px 20px; margin-bottom: 14px;
  }
  .msg.user { border-left: 3px solid var(--cyan); }
  .msg.assistant { border-left: 3px solid var(--gold); }
  .role { font-weight: 700; font-size: 0.92rem; margin-bottom: 8px; }
  .user .role { color: var(--cyan); }
  .assistant .role { color: var(--gold); }
  .text { white-space: pre-wrap; word-break: break-word; }
  .tool {
    margin-top: 10px; padding: 10px 12px; border-radius: 8px;
    background: #11131a; border: 1px solid var(--border);
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 0.85rem;
  }
  .tool-name { color: var(--cyan); font-weight: 600; }
  details { margin-top: 8px; }
  summary { cursor: pointer; color: var(--muted); font-size: 0.85rem; }
  summary.ok { color: var(--green); }
  summary.err { color: var(--red); }
  pre {
    margin: 8px 0 0; padding: 10px; border-radius: 6px;
    background: #0b0c10; overflow-x: auto; font-size: 0.82rem; color: var(--text);
  }
</style>
</head>
<body>
<div class="wrap">
<header>
  <h1>◇ %s</h1>
  <div class="meta">
    <span class="badge">₇₉Au aurum</span>
    <span>Session: <code>%s</code></span>`,
		esc(or(s.Title, "Aurum Conversation")),
		esc(or(s.Title, "Aurum Conversation")),
		esc(or(s.ID, "current")),
	)
	if model != "" {
		fmt.Fprintf(&b, `<span>Model: <code>%s</code></span>`, esc(model))
	}
	if s.Cwd != "" {
		fmt.Fprintf(&b, `<span>Workspace: <code>%s</code></span>`, esc(s.Cwd))
	}
	if u.In > 0 || u.Out > 0 {
		fmt.Fprintf(&b, `<span>Tokens: %s in / %s out (est. $%.4f)</span>`, esc(tok(u.In)), esc(tok(u.Out)), cost)
	}
	fmt.Fprintf(&b, `<span>Exported: %s</span></div></header>`, esc(time.Now().Format("2006-01-02 15:04:05")))

	for _, m := range s.History {
		cls := "assistant"
		label := "Aurum:"
		if m.Role == "user" {
			cls = "user"
			label = "You:"
		}
		fmt.Fprintf(&b, `<section class="msg %s"><div class="role">%s</div>`, cls, label)
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if strings.TrimSpace(blk.Text) != "" {
					fmt.Fprintf(&b, `<div class="text">%s</div>`, esc(blk.Text))
				}
			case "image":
				if blk.Source != nil && blk.Source.Data != "" {
					fmt.Fprintf(&b, `<div class="text"><img src="data:%s;base64,%s" alt="attached image" style="max-width:480px;border-radius:8px;border:1px solid #2b2923;" /></div>`, esc(blk.Source.MediaType), esc(blk.Source.Data))
				}
			case "thinking":
				if strings.TrimSpace(blk.Thinking) != "" {
					fmt.Fprintf(&b, `<details><summary>Thinking</summary><pre>%s</pre></details>`, esc(blk.Thinking))
				}
			case "tool_use":
				fmt.Fprintf(&b, `<div class="tool"><span class="tool-name">→ %s</span><pre>%s</pre></div>`, esc(blk.Name), esc(string(blk.Input)))
			case "tool_result":
				clsSum := "ok"
				lbl := "Tool output"
				if blk.IsError {
					clsSum = "err"
					lbl = "Tool error"
				}
				fmt.Fprintf(&b, `<details><summary class="%s">%s</summary><pre>%s</pre></details>`, clsSum, lbl, esc(blk.Content))
			}
		}
		b.WriteString(`</section>`)
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}

// WriteExport writes the exported conversation to outPath (or a default path under .aurum/exports).
func WriteExport(outPath, dir, sessionID, format, content string) (string, error) {
	if outPath == "" {
		ext := "md"
		switch strings.ToLower(strings.TrimSpace(format)) {
		case "html", "htm":
			ext = "html"
		case "jsonl":
			ext = "jsonl"
		}
		name := or(sessionID, "session_"+time.Now().Format("20060102_150405"))
		outPath = filepath.Join(dir, "exports", name+"."+ext)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
		return "", err
	}
	return outPath, nil
}
