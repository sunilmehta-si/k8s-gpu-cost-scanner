package report

import (
	"fmt"
	"math"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// bars are the heights a value is drawn at, from nothing to the tallest.
var bars = []rune(" ▁▂▃▄▅▆▇█")

// hourLines draws the fleet by hour of the day: a column for each hour, a row each for the GPUs offered, requested
// and active, all on one scale, and a sentence naming the hours with the fewest and the most GPUs at work. It
// returns nothing for a window too short to have a shape, or a fleet that requested no GPU.
func hourLines(r *analyze.Report) []string {
	if len(r.Hours) < 6 {
		return nil
	}
	var by [24]*analyze.HourUse
	top, requested := 0.0, 0.0
	for i := range r.Hours {
		h := &r.Hours[i]
		if h.Hour < 0 || h.Hour > 23 {
			continue
		}
		by[h.Hour] = h
		top = math.Max(top, math.Max(h.OfferedGPUs, h.RequestedGPUs))
		requested += h.RequestedGPUs
	}
	if top <= 0 || requested <= 0 {
		return nil
	}
	row := func(name string, value func(*analyze.HourUse) (float64, bool)) string {
		var b strings.Builder
		sum, n := 0.0, 0
		for _, h := range by {
			if h == nil {
				b.WriteRune(' ')
				continue
			}
			v, ok := value(h)
			if !ok {
				b.WriteRune('·')
				continue
			}
			sum += v
			n++
			level := int(math.Ceil(v / top * 8))
			if level > 8 {
				level = 8
			}
			b.WriteRune(bars[level])
		}
		if n == 0 {
			return fmt.Sprintf("%-10s %s  not measured", name, b.String())
		}
		return fmt.Sprintf("%-10s %s  %s GPUs on average", name, b.String(), hours(sum/float64(n)))
	}
	lines := []string{
		"hour       00    06    12    18",
		row("offered", func(h *analyze.HourUse) (float64, bool) { return h.OfferedGPUs, true }),
		row("requested", func(h *analyze.HourUse) (float64, bool) { return h.RequestedGPUs, true }),
		row("active", func(h *analyze.HourUse) (float64, bool) { return h.ActiveGPUs, h.Measured }),
	}
	var low, high *analyze.HourUse
	for _, h := range by {
		if h == nil || !h.Measured || h.RequestedGPUs <= 0 {
			continue
		}
		if low == nil || h.ActiveGPUs < low.ActiveGPUs {
			low = h
		}
		if high == nil || h.ActiveGPUs > high.ActiveGPUs {
			high = h
		}
	}
	if low != nil && low != high {
		lines = append(lines, fmt.Sprintf("Fewest at work at %02d:00: %s active of %s requested. Most at %02d:00: %s of %s.",
			low.Hour, hours(low.ActiveGPUs), hours(low.RequestedGPUs), high.Hour, hours(high.ActiveGPUs), hours(high.RequestedGPUs)))
	}
	return lines
}
