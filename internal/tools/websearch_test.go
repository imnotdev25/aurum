package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseResultsAllShapes(t *testing.T) {
	cases := map[string]string{
		"firecrawl": `{"success":true,"data":{"web":[{"url":"https://a","title":"A","description":"d"}]}}`,
		"serper":    `{"knowledgeGraph":{},"organic":[{"link":"https://a","title":"A","snippet":"d"}]}`,
		"brave":     `{"web":{"results":[{"url":"https://a","title":"A","description":"<strong>d</strong>"}]}}`,
		"tavily":    `{"results":[{"url":"https://a","title":"A","content":"d"}]}`,
		"openserp":  `[{"rank":1,"url":"https://a","title":"A","snippet":"d"}]`,
	}
	for name, body := range cases {
		res := ParseResults(json.RawMessage(body))
		if len(res) != 1 || res[0].URL != "https://a" || res[0].Title != "A" || res[0].Snippet != "d" {
			t.Errorf("%s: %+v", name, res)
		}
	}
}

func clearSearchKeys(t *testing.T) {
	for _, b := range backends {
		if b.keyEnv != "" {
			t.Setenv(b.keyEnv, "")
		}
	}
	t.Setenv("AURUM_SEARCH", "")
}

func TestSearchOrder(t *testing.T) {
	clearSearchKeys(t)
	if got := strings.Join(SearchOrder(), ","); got != "openserp" {
		t.Fatalf("no keys: %s", got)
	}
	t.Setenv("SERPER_API_KEY", "k")
	t.Setenv("FIRECRAWL_API_KEY", "k")
	if got := strings.Join(SearchOrder(), ","); got != "firecrawl,serper,openserp" {
		t.Fatalf("keys: %s", got)
	}
	t.Setenv("AURUM_SEARCH", "openserp")
	if got := SearchOrder()[0]; got != "openserp" {
		t.Fatalf("override: %s", got)
	}
}

func TestWebSearchFallsBackToOpenSerp(t *testing.T) {
	clearSearchKeys(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mega/search" || r.URL.Query().Get("text") != "go iterators" {
			t.Errorf("bad request %s", r.URL)
		}
		io.WriteString(w, `[{"rank":1,"url":"https://go.dev","title":"Go","snippet":"iterators"}]`)
	}))
	defer srv.Close()
	t.Setenv("OPENSERP_URL", srv.URL)
	in, _ := json.Marshal(map[string]any{"query": "go iterators", "limit": 3})
	out, err := searchTool.Run(context.Background(), &Context{}, in)
	if err != nil || !strings.Contains(out, "via openserp") || !strings.Contains(out, "https://go.dev") {
		t.Fatalf("%q %v", out, err)
	}

	t.Setenv("OPENSERP_URL", "http://127.0.0.1:1")
	if _, err := searchTool.Run(context.Background(), &Context{}, in); err == nil || !strings.Contains(err.Error(), "docker run") {
		t.Fatalf("want OpenSerp hint, got %v", err)
	}
}

func TestTodoAndListDir(t *testing.T) {
	tc := &Context{Cwd: t.TempDir()}
	in, _ := json.Marshal(map[string]any{"todos": []Todo{{"write code", "done"}, {"test it", "in_progress"}}})
	out, err := todoTool.Run(context.Background(), tc, in)
	if err != nil || !strings.Contains(out, "[x] write code") || !strings.Contains(out, "[~] test it") || len(tc.Todos) != 2 {
		t.Fatalf("todo: %q %v", out, err)
	}
	if out, err := listTool.Run(context.Background(), tc, []byte(`{}`)); err != nil || out != "(empty)" {
		t.Fatalf("list: %q %v", out, err)
	}
}

func TestScratchIsReadableButNotWritable(t *testing.T) {
	tc := &Context{Cwd: t.TempDir(), ScratchDir: t.TempDir()}
	if _, err := tc.resolveRead(tc.ScratchDir + "/bash-1.txt"); err != nil {
		t.Fatal("scratch reads should be allowed")
	}
	if _, err := resolve(tc.Cwd, tc.ScratchDir+"/x"); err == nil {
		t.Fatal("writes outside the workspace must stay blocked")
	}
}
