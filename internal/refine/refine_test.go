package refine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bhavik/aurum/internal/provider"
)

type fake struct {
	reply string
	err   error
	calls int
}

func (f *fake) Complete(context.Context, provider.Request) (provider.Response, error) {
	f.calls++
	if f.err != nil {
		return provider.Response{}, f.err
	}
	r := provider.Response{Content: []provider.Block{{Type: "text", Text: f.reply}}}
	r.Usage.InputTokens, r.Usage.OutputTokens = 100, 10
	return r, nil
}

func lines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestSelectKeepsLinesVerbatim(t *testing.T) {
	f := &fake{reply: "Sure! ```json\n{\"ranges\": [[3,4],[99,120]], \"note\": \"two spots\"}\n```"}
	r := &Refiner{Provider: f, Model: "m"}
	out, err := r.Refine(context.Background(), "select", "x", lines(100))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"note: two spots", "line 3\nline 4\n", "line 99\nline 100\n", "[2 lines omitted]", "[94 lines omitted]"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "line 5\n") {
		t.Error("line 5 should be omitted")
	}
	if r.Calls != 1 || r.Usage.In != 100 {
		t.Errorf("usage not tracked: %+v", r.Usage)
	}
}

func TestSummarizeDropsUnverifiedQuotes(t *testing.T) {
	doc := "Go 1.27 adds iterator helpers.   It also\nspeeds up the GC."
	f := &fake{reply: `{"summary":"Release notes.","quotes":["It also speeds up the GC.","Go 2 removes generics."]}`}
	out, err := (&Refiner{Provider: f}).Refine(context.Background(), "summarize", "gc", doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "> It also speeds up the GC.") || strings.Contains(out, "Go 2") || !strings.Contains(out, "1 unverifiable") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestCacheAndErrors(t *testing.T) {
	f := &fake{reply: `{"ranges":[[1,1]]}`}
	r := &Refiner{Provider: f}
	r.Refine(context.Background(), "select", "q", lines(10))
	r.Refine(context.Background(), "select", "q", lines(10))
	if f.calls != 1 {
		t.Fatalf("cache miss: %d calls", f.calls)
	}
	if _, err := (&Refiner{Provider: &fake{reply: "no json here"}}).Refine(context.Background(), "select", "q", "a"); err == nil {
		t.Fatal("bad reply should error so the caller falls back")
	}
	var nilR *Refiner
	if nilR.Needed(strings.Repeat("x", 1e6)) {
		t.Fatal("nil refiner never refines")
	}
}

func TestMerge(t *testing.T) {
	got := Merge([][2]int{{10, 12}, {1, 3}, {4, 5}, {11, 20}, {50, 40}, {-5, 0}}, 15, 100)
	if fmt.Sprint(got) != "[[1 5] [10 15]]" {
		t.Fatalf("merge: %v", got)
	}
	if got := Merge([][2]int{{1, 10}, {20, 30}}, 100, 12); fmt.Sprint(got) != "[[1 10] [20 21]]" {
		t.Fatalf("cap: %v", got)
	}
}
