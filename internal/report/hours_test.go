package report

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// day is a fleet of 8 GPUs, all requested, at work from 08:00 to 18:00.
func day() []analyze.HourUse {
	var out []analyze.HourUse
	for h := 0; h < 24; h++ {
		u := analyze.HourUse{Hour: h, OfferedGPUs: 8, RequestedGPUs: 6, ActiveGPUs: 0.5, Measured: true}
		if h >= 8 && h < 18 {
			u.ActiveGPUs = 4
		}
		if h == 12 {
			u.ActiveGPUs = 5.5
		}
		out = append(out, u)
	}
	return out
}

func TestHourLines(t *testing.T) {
	r := sampleReport()
	r.Hours = day()
	got := strings.Join(hourLines(r), "\n")
	want := strings.Join([]string{
		"hour       00    06    12    18",
		"offered    ████████████████████████  8.0 GPUs on average",
		"requested  ▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆▆  6.0 GPUs on average",
		"active     ▁▁▁▁▁▁▁▁▄▄▄▄▆▄▄▄▄▄▁▁▁▁▁▁  2.0 GPUs on average",
		"Fewest at work at 00:00: 0.5 active of 6.0 requested. Most at 12:00: 5.5 of 6.0.",
	}, "\n")
	if got != want {
		t.Errorf("hour lines:\n%s\nwant:\n%s", got, want)
	}
}

func TestHourLinesWithGaps(t *testing.T) {
	r := sampleReport()
	// A 12-hour window from 06:00, and nothing measured before 10:00.
	for _, h := range day()[6:18] {
		if h.Hour < 10 {
			h.Measured, h.ActiveGPUs = false, 0
		}
		r.Hours = append(r.Hours, h)
	}
	lines := hourLines(r)
	if len(lines) != 5 || !strings.HasPrefix(lines[3], "active           ····▄▄▆▄▄▄▄▄        ") {
		t.Errorf("lines = %q", lines)
	}
	// Nothing measured at all: the row says so, and no hour is named.
	for i := range r.Hours {
		r.Hours[i].Measured, r.Hours[i].ActiveGPUs = false, 0
	}
	lines = hourLines(r)
	if len(lines) != 4 || !strings.HasSuffix(lines[3], "not measured") {
		t.Errorf("unmeasured lines = %q", lines)
	}
}

func TestHourLinesLeftOut(t *testing.T) {
	r := sampleReport()
	if lines := hourLines(r); lines != nil {
		t.Errorf("a report without hours has %q", lines)
	}
	r.Hours = day()[:5]
	if lines := hourLines(r); lines != nil {
		t.Errorf("a five-hour window has %q", lines)
	}
	r.Hours = day()
	for i := range r.Hours {
		r.Hours[i].RequestedGPUs, r.Hours[i].ActiveGPUs = 0, 0
	}
	if lines := hourLines(r); lines != nil {
		t.Errorf("a fleet that requested nothing has %q", lines)
	}
}

func TestTextAndMarkdownShowHours(t *testing.T) {
	r := sampleReport()
	r.Hours = day()
	var text, md strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "\nGPUs by hour of day (UTC)\n  hour       00    06    12    18\n  offered    ████") {
		t.Errorf("text:\n%s", text.String())
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.String(), "### GPUs by hour of day (UTC)\n\n```text\nhour       00    06    12    18\noffered    ████") {
		t.Errorf("markdown:\n%s", md.String())
	}
}
