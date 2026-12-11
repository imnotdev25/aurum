package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Job is a scheduled prompt. Jobs run while aurum is open, or under `aurum cron`.
type Job struct {
	ID       string    `json:"id"`
	Schedule string    `json:"schedule"`
	Prompt   string    `json:"prompt"`
	Cwd      string    `json:"cwd"`
	Created  time.Time `json:"created"`
	LastRun  time.Time `json:"last_run,omitempty"`
	NextRun  time.Time `json:"next_run"`
	Paused   bool      `json:"paused,omitempty"`
}

type Cron struct {
	Path string
	mu   sync.Mutex
}

func (c *Cron) Load() []Job {
	var jobs []Job
	if b, err := os.ReadFile(c.Path); err == nil {
		_ = json.Unmarshal(b, &jobs)
	}
	return jobs
}

func (c *Cron) save(jobs []Job) error {
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(jobs, "", "  ")
	return os.WriteFile(c.Path, b, 0o600)
}

func (c *Cron) Add(schedule, prompt, cwd string) (Job, error) {
	s, err := ParseSchedule(schedule)
	if err != nil {
		return Job{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	jobs := c.Load()
	now := time.Now()
	j := Job{ID: fmt.Sprintf("c%d", now.UnixNano()%1_000_000), Schedule: schedule, Prompt: prompt, Cwd: cwd, Created: now, NextRun: s.Next(now)}
	return j, c.save(append(jobs, j))
}

func (c *Cron) Remove(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	jobs := c.Load()
	for i, j := range jobs {
		if j.ID == id {
			return c.save(append(jobs[:i], jobs[i+1:]...))
		}
	}
	return fmt.Errorf("no job %s", id)
}

// Due returns jobs whose time has come and advances their next run.
func (c *Cron) Due(now time.Time) []Job {
	c.mu.Lock()
	defer c.mu.Unlock()
	jobs := c.Load()
	var due []Job
	for i, j := range jobs {
		if j.Paused || now.Before(j.NextRun) {
			continue
		}
		s, err := ParseSchedule(j.Schedule)
		if err != nil {
			continue
		}
		due = append(due, j)
		jobs[i].LastRun, jobs[i].NextRun = now, s.Next(now)
	}
	if len(due) > 0 {
		_ = c.save(jobs)
	}
	return due
}

type Schedule interface {
	Next(after time.Time) time.Time
}

type every time.Duration

func (e every) Next(t time.Time) time.Time { return t.Add(time.Duration(e)) }

type cronExpr struct {
	min, hour, dom, mon, dow [64]bool
	domStar, dowStar         bool
}

// Next walks forward minute by minute; schedules always match within a year.
func (c *cronExpr) Next(t time.Time) time.Time {
	t = t.Truncate(time.Minute).Add(time.Minute)
	for i := 0; i < 366*24*60; i++ {
		if c.match(t) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return t
}

func (c *cronExpr) match(t time.Time) bool {
	if !c.min[t.Minute()] || !c.hour[t.Hour()] || !c.mon[int(t.Month())] {
		return false
	}
	dom, dow := c.dom[t.Day()], c.dow[int(t.Weekday())]
	switch { // standard cron: if both day fields are restricted, either may match
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return dow
	case c.dowStar:
		return dom
	}
	return dom || dow
}

var macros = map[string]string{
	"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
	"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *",
}

// ParseSchedule accepts 5-field cron ("*/15 9-17 * * 1-5"), macros (@daily)
// and intervals ("every 2h", "30m").
func ParseSchedule(s string) (Schedule, error) {
	s = strings.TrimSpace(s)
	if m, ok := macros[s]; ok {
		s = m
	}
	if d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(s, "every "))); err == nil {
		if d < time.Minute {
			return nil, fmt.Errorf("interval must be at least 1m")
		}
		return every(d), nil
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return nil, fmt.Errorf("want 5 cron fields, \"every 30m\" or @daily; got %q", s)
	}
	c := &cronExpr{domStar: f[2] == "*", dowStar: f[4] == "*"}
	for i, spec := range []struct {
		dst      *[64]bool
		lo, hi   int
		fieldStr string
	}{{&c.min, 0, 59, f[0]}, {&c.hour, 0, 23, f[1]}, {&c.dom, 1, 31, f[2]}, {&c.mon, 1, 12, f[3]}, {&c.dow, 0, 7, f[4]}} {
		if err := parseField(spec.fieldStr, spec.lo, spec.hi, spec.dst); err != nil {
			return nil, fmt.Errorf("field %d: %w", i+1, err)
		}
	}
	if c.dow[7] {
		c.dow[0] = true // 7 is Sunday too
	}
	return c, nil
}

func parseField(s string, lo, hi int, dst *[64]bool) error {
	for _, part := range strings.Split(s, ",") {
		rng, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n < 1 {
				return fmt.Errorf("bad step %q", stepStr)
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" {
			x, y, isRange := strings.Cut(rng, "-")
			var err error
			if a, err = strconv.Atoi(x); err != nil {
				return fmt.Errorf("bad value %q", x)
			}
			b = a
			if isRange {
				if b, err = strconv.Atoi(y); err != nil {
					return fmt.Errorf("bad value %q", y)
				}
			} else if hasStep {
				b = hi
			}
		}
		if a < lo || b > hi || a > b {
			return fmt.Errorf("%d-%d out of range %d-%d", a, b, lo, hi)
		}
		for v := a; v <= b; v += step {
			dst[v] = true
		}
	}
	return nil
}
