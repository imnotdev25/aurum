package router

import (
	"hash/fnv"
	"math"
	"math/rand/v2"
	"regexp"
	"strings"
)

// dim is the size of the hashed feature space. 16k buckets keeps every model
// under ~130KB of float64 weights while collisions stay rare for short prompts.
const dim = 1 << 14

var (
	tokenRe = regexp.MustCompile(`[a-z0-9_.\-/]+`)
	extRe   = regexp.MustCompile(`\.(go|rs|ts|tsx|js|py|java|rb|c|cpp|h|md|json|ya?ml|toml|sql|sh)\b`)

	cues = map[string]*regexp.Regexp{
		"destructive": regexp.MustCompile(`\b(delete|remove|rm|drop|wipe|purge|destroy|truncate|overwrite|erase|nuke|force|hard)\b`),
		"broad":       regexp.MustCompile(`\b(all|every|entire|recursive(ly)?|everything)\b`),
		"prod":        regexp.MustCompile(`\b(prod|production|deploy|live|release|publish|secrets?|credentials?)\b`),
		"vcs":         regexp.MustCompile(`\b(git|commit|commits|diff|branch|merge|rebase|blame|history|stash|pr)\b`),
		"run":         regexp.MustCompile(`\b(run|test|tests|build|install|compile|execute|benchmark|npm|bun|cargo|go|pytest|make|server)\b`),
		"locate":      regexp.MustCompile(`\b(where|find|which file|usages?|references?|defined|search for|locate)\b`),
		"edit":        regexp.MustCompile(`\b(fix|edit|change|update|add|rename|refactor|implement|create|write|convert|debug)\b`),
		"web":         regexp.MustCompile(`\b(latest|current|news|sources?|papers?|docs|compare|vs|versus|pricing|reviews?|20\d\d)\b`),
		"choose":      regexp.MustCompile(`\b(pick|choose|let me|options|which one|ask me)\b`),
		"repo":        regexp.MustCompile(`\b(repo|codebase|project|this code|function|module|package)\b`),
	}
)

// Features turns text into an L2-normalised sparse vector of hashed unigrams,
// bigrams and a few structural signals.
func Features(text string) map[int]float64 {
	lower := strings.ToLower(text)
	var toks []string
	for _, t := range tokenRe.FindAllString(lower, -1) {
		if t = strings.Trim(t, ".-/"); t != "" {
			toks = append(toks, t)
		}
	}
	f := map[int]float64{}
	add := func(s string) {
		h := fnv.New32a()
		h.Write([]byte(s))
		f[int(h.Sum32()%dim)]++
	}
	for i, t := range toks {
		add("u:" + t)
		if i > 0 {
			add("b:" + toks[i-1] + " " + t)
		}
	}
	if strings.Contains(text, "`") {
		add("sig:backtick")
	}
	if extRe.MatchString(lower) {
		add("sig:fileext")
	}
	if strings.Contains(lower, "http://") || strings.Contains(lower, "https://") {
		add("sig:url")
	}
	if len(toks) <= 4 {
		add("sig:short")
	}
	// Concept cues let a small seed set generalise beyond its exact vocabulary.
	for name, re := range cues {
		if re.MatchString(lower) {
			add("cue:" + name)
			add("cue:" + name) // weight cues above single n-grams
		}
	}
	add("bias")

	var n float64
	for _, v := range f {
		n += v * v
	}
	n = math.Sqrt(n)
	for k, v := range f {
		f[k] = v / n
	}
	return f
}

// Softmax is a multinomial logistic regression over hashed features.
type Softmax struct {
	Classes []string
	W       [][]float64
	// T is the softmax temperature; >1 softens overconfident predictions.
	T float64
}

func (m *Softmax) Probs(x map[int]float64) []float64 {
	logits := make([]float64, len(m.Classes))
	for c := range m.Classes {
		for k, v := range x {
			logits[c] += m.W[c][k] * v
		}
		logits[c] /= m.T
	}
	return softmax(logits)
}

func softmax(l []float64) []float64 {
	maxv := l[0]
	for _, v := range l {
		maxv = math.Max(maxv, v)
	}
	out := make([]float64, len(l))
	var sum float64
	for i, v := range l {
		out[i] = math.Exp(v - maxv)
		sum += out[i]
	}
	for i := range out {
		out[i] /= sum
	}
	return out
}

func sigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

const (
	epochs = 60
	lr     = 0.5
	l2     = 1e-4
)

func trainSoftmax(classes []string, X []map[int]float64, y []int) *Softmax {
	m := &Softmax{Classes: classes, W: make([][]float64, len(classes)), T: 1}
	for c := range m.W {
		m.W[c] = make([]float64, dim)
	}
	rng := rand.New(rand.NewPCG(1, 2)) // deterministic training
	idx := rng.Perm(len(X))
	for e := 0; e < epochs; e++ {
		rng.Shuffle(len(idx), func(i, j int) { idx[i], idx[j] = idx[j], idx[i] })
		for _, i := range idx {
			p := m.Probs(X[i])
			for c := range classes {
				g := p[c]
				if y[i] == c {
					g--
				}
				for k, v := range X[i] {
					m.W[c][k] -= lr * (g*v + l2*m.W[c][k])
				}
			}
		}
	}
	return m
}

// Logistic is a binary logistic regression over hashed features.
type Logistic struct{ W []float64 }

func (m *Logistic) P(x map[int]float64) float64 {
	var z float64
	for k, v := range x {
		z += m.W[k] * v
	}
	return sigmoid(z)
}

func trainLogistic(X []map[int]float64, y []bool) *Logistic {
	m := &Logistic{W: make([]float64, dim)}
	rng := rand.New(rand.NewPCG(3, 4))
	idx := rng.Perm(len(X))
	for e := 0; e < epochs; e++ {
		rng.Shuffle(len(idx), func(i, j int) { idx[i], idx[j] = idx[j], idx[i] })
		for _, i := range idx {
			g := m.P(X[i])
			if y[i] {
				g--
			}
			for k, v := range X[i] {
				m.W[k] -= lr * (g*v + l2*m.W[k])
			}
		}
	}
	return m
}
