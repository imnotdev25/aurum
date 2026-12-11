package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

type bm25Chunk struct {
	Path   string
	Start  int
	End    int
	Lines  []string
	TF     map[string]int
	Length int
}

var bm25SearchTool = Tool{
	Name: "bm25_search", Pack: "search", Refine: "",
	Description: "Ranked BM25 semantic/lexical code search returning top-K relevant line ranges (saves tokens vs broad grep).",
	Schema: obj([]string{"query"}, map[string]any{
		"query": str("Natural language or symbol query, e.g. 'session jsonl resume'"),
		"path":  str("Directory or file relative to workspace (default .)"),
		"glob":  str("Optional filename glob, e.g. *.go"),
		"top_k": intp("Number of ranked chunks to return (default 8, max 20)"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Query, Path, Glob string
			TopK              int `json:"top_k"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		root, err := tc.resolveRead(or(in.Path, "."))
		if err != nil {
			return "", err
		}
		topK := clamp(in.TopK, 8, 20)
		res := SearchBM25(tc.Cwd, root, in.Query, in.Glob, topK)
		return res, nil
	},
}

// SearchBM25 indexes source files under root into ~40-line chunks and ranks them with BM25Okapi.
func SearchBM25(cwd, root, query, glob string, topK int) string {
	qTerms := codeTokens(query)
	if len(qTerms) == 0 {
		return "empty query"
	}
	var chunks []bm25Chunk
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if glob != "" {
			if ok, _ := filepath.Match(glob, d.Name()); !ok {
				return nil
			}
		}
		if info, _ := d.Info(); info == nil || info.Size() > 1<<20 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		rel, err := filepath.Rel(cwd, p)
		if err != nil {
			rel = p
		}
		chunks = append(chunks, chunkFile(rel, string(data), 40, 10)...)
		return nil
	})
	if len(chunks) == 0 {
		return "no searchable files"
	}

	// Document frequency and average document length.
	df := map[string]int{}
	totalLen := 0
	for _, ch := range chunks {
		totalLen += ch.Length
		for term := range ch.TF {
			df[term]++
		}
	}
	avgDL := float64(totalLen) / float64(len(chunks))
	if avgDL == 0 {
		avgDL = 1
	}

	const k1 = 1.5
	const b = 0.75
	N := float64(len(chunks))

	type scored struct {
		chunk bm25Chunk
		score float64
	}
	var hits []scored
	for _, ch := range chunks {
		score := 0.0
		dl := float64(ch.Length)
		for _, term := range qTerms {
			tf := float64(ch.TF[term])
			if tf == 0 {
				continue
			}
			n := float64(df[term])
			idf := math.Log(1.0 + (N-n+0.5)/(n+0.5))
			denom := tf + k1*(1.0-b+b*(dl/avgDL))
			score += idf * (tf * (k1 + 1.0)) / denom
		}
		if score > 0 {
			hits = append(hits, scored{chunk: ch, score: score})
		}
	}
	if len(hits) == 0 {
		return "no matches"
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > topK {
		hits = hits[:topK]
	}

	var out strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&out, "%s:%d-%d (score %.2f)\n", h.chunk.Path, h.chunk.Start, h.chunk.End, h.score)
		for _, line := range bestLines(h.chunk.Lines, h.chunk.Start, qTerms, 4) {
			fmt.Fprintf(&out, "  %s\n", line)
		}
	}
	return strings.TrimRight(out.String(), "\n")
}

func chunkFile(rel, text string, size, overlap int) []bm25Chunk {
	lines := strings.Split(text, "\n")
	if len(lines) == 0 {
		return nil
	}
	step := max(1, size-overlap)
	var out []bm25Chunk
	for i := 0; i < len(lines); i += step {
		end := min(len(lines), i+size)
		seg := lines[i:end]
		tf := map[string]int{}
		length := 0
		for _, l := range seg {
			for _, tok := range codeTokens(l) {
				tf[tok]++
				length++
			}
		}
		if length > 0 {
			out = append(out, bm25Chunk{
				Path:   rel,
				Start:  i + 1,
				End:    end,
				Lines:  seg,
				TF:     tf,
				Length: length,
			})
		}
		if end == len(lines) {
			break
		}
	}
	return out
}

func bestLines(lines []string, startLine int, qTerms []string, limit int) []string {
	type lineScore struct {
		ln   int
		text string
		hits int
	}
	var scored []lineScore
	for i, l := range lines {
		toks := codeTokens(l)
		h := 0
		for _, qt := range qTerms {
			for _, lt := range toks {
				if lt == qt {
					h++
					break
				}
			}
		}
		if h > 0 {
			scored = append(scored, lineScore{ln: startLine + i, text: trunc(strings.TrimSpace(l), 140), hits: h})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].hits > scored[j].hits })
	var out []string
	for i := 0; i < len(scored) && i < limit; i++ {
		out = append(out, fmt.Sprintf("%d: %s", scored[i].ln, scored[i].text))
	}
	if len(out) == 0 && len(lines) > 0 {
		out = append(out, fmt.Sprintf("%d: %s", startLine, trunc(strings.TrimSpace(lines[0]), 140)))
	}
	return out
}

// codeTokens splits identifiers on punctuation, underscores, and camelCase boundaries.
func codeTokens(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		word := string(cur)
		cur = cur[:0]
		lower := strings.ToLower(word)
		if len(lower) >= 2 {
			out = append(out, lower)
		}
		// Split camelCase subtokens if mixed case.
		parts := splitCamel(word)
		if len(parts) > 1 {
			for _, p := range parts {
				if len(p) >= 2 {
					out = append(out, strings.ToLower(p))
				}
			}
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func splitCamel(s string) []string {
	var parts []string
	start := 0
	rs := []rune(s)
	for i := 1; i < len(rs); i++ {
		if unicode.IsUpper(rs[i]) && (unicode.IsLower(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]))) {
			parts = append(parts, string(rs[start:i]))
			start = i
		}
	}
	parts = append(parts, string(rs[start:]))
	return parts
}
