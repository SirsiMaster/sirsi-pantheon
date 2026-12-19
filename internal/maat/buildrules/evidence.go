package buildrules

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// MaxEvidenceBytes bounds the evidence file. Past it, the oldest half of the lines go.
const MaxEvidenceBytes = 1 << 20

// DefaultEvidencePath is the local-only evidence file. Nothing here is ever sent anywhere.
func DefaultEvidencePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".sirsi", "evidence", "build-rules", "build-rules.jsonl")
}

// Append writes each finding as one JSON line, then trims the file to max bytes.
func Append(path string, fs []Finding, max int64) error {
	if len(fs) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, x := range fs {
		b, _ := json.Marshal(x)
		_, _ = w.Write(append(b, '\n'))
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return trim(path, max)
}

func trim(path string, max int64) error {
	st, err := os.Stat(path)
	if err != nil || st.Size() <= max {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	b = b[len(b)/2:]
	if i := strings.IndexByte(string(b), '\n'); i >= 0 { // start on a whole line
		b = b[i+1:]
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Summary prints counts per rule and per repo for lines at or after since.
func Summary(w io.Writer, path string, since time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("no build-rules evidence yet (%s): %w", path, err)
	}
	defer f.Close()
	type k struct{ rule, repo string }
	type n struct{ checks, warns, block int }
	agg := map[k]*n{}
	total := n{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var x Finding
		if json.Unmarshal(sc.Bytes(), &x) != nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, x.TS); err != nil || t.Before(since) {
			continue
		}
		a := agg[k{x.Rule, x.Repo}]
		if a == nil {
			a = &n{}
			agg[k{x.Rule, x.Repo}] = a
		}
		for _, p := range []*n{a, &total} {
			p.checks++
			if x.Result == ResultWarn {
				p.warns++
			}
			if x.WouldBlock {
				p.block++
			}
		}
	}
	keys := make([]k, 0, len(agg))
	for key := range agg {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].rule != keys[j].rule {
			return keys[i].rule < keys[j].rule
		}
		return keys[i].repo < keys[j].repo
	})
	fmt.Fprintf(w, "𓆄 build-rules since %s: %d results, %d would have been blocked (warn-only, nothing was blocked)\n",
		since.Format("2006-01-02"), total.checks, total.block)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RULE\tREPO\tCHECKS\tWARNINGS\tWOULD-BLOCK")
	for _, key := range keys {
		a := agg[key]
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\n", key.rule, key.repo, a.checks, a.warns, a.block)
	}
	return tw.Flush()
}
