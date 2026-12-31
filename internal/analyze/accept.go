package analyze

import (
	"bufio"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
)

// Acceptance is one line of an acceptances file: a finding its owners know of and have decided to live with,
// for a reason and, better, until a date.
type Acceptance struct {
	// Rule is the rule's ID, such as GPU004.
	Rule string `json:"rule"`
	// Target is the finding's target, or a pattern for it in which * stands for any run of characters other
	// than a slash: research/Pod/notebook-*.
	Target string `json:"target"`
	// Until is the last day the acceptance holds, UTC; zero for one with no end.
	Until time.Time `json:"until,omitempty"`
	// Reason is the rest of the line.
	Reason string `json:"reason,omitempty"`
	// Line is where it stands in the file.
	Line int `json:"line"`
}

// AcceptedFinding is a finding an acceptance covers. It is in no total and trips no gate.
type AcceptedFinding struct {
	Finding
	Reason string `json:"reason,omitempty"`
	// Until is the acceptance's last day, as YYYY-MM-DD; empty when it has none.
	Until string `json:"until,omitempty"`
}

// ParseAcceptances reads an acceptances file. Each line is a rule, a target and then, optionally, until=YYYY-MM-DD
// and a reason; blank lines and lines starting with # are skipped:
//
//	# the January launch needs the headroom
//	GPU004 node/gpu-h100-b until=2027-01-31 reserved for the January launch
//	GPU001 research/Pod/notebook-* shared notebooks, culled weekly
func ParseAcceptances(r io.Reader) ([]Acceptance, error) {
	var out []Acceptance
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if n == 1 {
			// An editor on Windows starts a UTF-8 file with a byte order mark.
			line = strings.TrimPrefix(line, "\ufeff")
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("line %d: want a rule and a target, such as GPU004 node/gpu-a", n)
		}
		doc, ok := FindRule(fields[0])
		if !ok {
			return nil, fmt.Errorf("line %d: no rule %q", n, fields[0])
		}
		a := Acceptance{Rule: doc.Rule, Target: fields[1], Line: n}
		if _, err := path.Match(a.Target, ""); err != nil {
			return nil, fmt.Errorf("line %d: target %q is not a valid pattern", n, a.Target)
		}
		rest := fields[2:]
		if len(rest) > 0 && strings.HasPrefix(rest[0], "until=") {
			day, err := time.Parse("2006-01-02", strings.TrimPrefix(rest[0], "until="))
			if err != nil {
				return nil, fmt.Errorf("line %d: %s is not a date as until=YYYY-MM-DD", n, rest[0])
			}
			a.Until = day
			rest = rest[1:]
		}
		a.Reason = strings.TrimSpace(strings.TrimPrefix(strings.Join(rest, " "), "#"))
		out = append(out, a)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// covers reports whether the acceptance names the finding.
func (a Acceptance) covers(f Finding) bool {
	if a.Rule != f.Rule {
		return false
	}
	ok, _ := path.Match(a.Target, f.Target)
	return ok
}

// expired reports whether the acceptance's last day is before now's day, UTC.
func (a Acceptance) expired(now time.Time) bool {
	return !a.Until.IsZero() && now.UTC().After(a.Until.Add(24*time.Hour))
}

// accept takes the findings an acceptance in force covers out of the list. It returns the findings left, those
// taken, and notes on acceptances that have run out or cover nothing: a file of them should not outlive what it
// was written for. An acceptance judged says no of covers nothing because the scan did not look, and has no note.
func accept(findings []Finding, list []Acceptance, now time.Time, judged func(Acceptance) bool) (kept []Finding, taken []AcceptedFinding, notes []string) {
	// used marks the lines that cover a finding, and back those that cover one no line in force does: a line that
	// ran out and was renewed by another covers findings, and none of them is back.
	used, back := make([]bool, len(list)), make([]bool, len(list))
	for _, f := range findings {
		var by *Acceptance
		for i := range list {
			if !list[i].covers(f) {
				continue
			}
			used[i] = true
			if !list[i].expired(now) && by == nil {
				by = &list[i]
			}
		}
		if by == nil {
			for i := range list {
				back[i] = back[i] || list[i].covers(f)
			}
			kept = append(kept, f)
			continue
		}
		af := AcceptedFinding{Finding: f, Reason: by.Reason}
		if !by.Until.IsZero() {
			af.Until = by.Until.Format("2006-01-02")
		}
		taken = append(taken, af)
	}
	for i, a := range list {
		switch {
		case used[i] && a.expired(now) && back[i]:
			notes = append(notes, fmt.Sprintf("line %d: the acceptance of %s on %s ran out on %s, and the finding is back",
				a.Line, a.Rule, a.Target, a.Until.Format("2006-01-02")))
		case used[i] && a.expired(now):
			notes = append(notes, fmt.Sprintf("line %d: the acceptance of %s on %s ran out on %s and can go: another line covers what it covered",
				a.Line, a.Rule, a.Target, a.Until.Format("2006-01-02")))
		case !used[i] && judged(a):
			notes = append(notes, fmt.Sprintf("line %d: the acceptance of %s on %s covers no finding of this report and can go",
				a.Line, a.Rule, a.Target))
		}
	}
	return kept, taken, notes
}

// judges reports whether the scan could have found what an acceptance names: its rule was on, and its target is a
// node, a pool or in a namespace the scan covers.
func (a *analysis) judges(ac Acceptance) bool {
	if a.opts.SkipRules[ac.Rule] || ac.Rule == "GPU011" && a.t.RestartLoop <= 0 || ac.Rule == "GPU008" && a.t.IdleStretch <= 0 {
		return false
	}
	switch ac.Rule {
	case "GPU004", "GPU012", "GPU014":
		// Nodes and pools are judged whatever the scope.
		return true
	}
	namespace, _, _ := strings.Cut(ac.Target, "/")
	if !strings.ContainsAny(namespace, `*?[\`) {
		return a.inScope(namespace)
	}
	// A pattern may name a namespace the scan was told to leave out.
	for ns := range a.opts.ExcludeNamespaces {
		if ok, _ := path.Match(namespace, ns); ok {
			return false
		}
	}
	return a.opts.Namespaces == nil
}
