package analyze

import "time"

// HourUse is the fleet during one hour of the day, UTC, averaged over every step of the window that fell in it:
// over each day's, when the window spans several.
type HourUse struct {
	// Hour is the hour of the day, 0 to 23, UTC.
	Hour int `json:"hour"`
	// OfferedGPUs, RequestedGPUs and ActiveGPUs are averages over the hour, in whole-GPU equivalents. Active is
	// the requested GPUs weighted by their activity: eight GPUs at 25% are two active. The activity of the GPUs
	// the DCGM exporter measured stands for the rest; Measured is false when it measured none in the hour, and
	// ActiveGPUs is then 0.
	OfferedGPUs   float64 `json:"offered_gpus"`
	RequestedGPUs float64 `json:"requested_gpus"`
	ActiveGPUs    float64 `json:"active_gpus"`
	Measured      bool    `json:"measured"`
}

// hours lays the fleet's GPUs out by hour of the day. Hours the window does not reach are left out.
func (a *analysis) hours() []HourUse {
	type sum struct {
		n                                    int
		offered, requested, measured, active float64
	}
	var by [24]sum
	// Every step of the window is a step of its hour, also one the timeline leaves out because no node offered
	// a GPU and no pod held one in it: a fleet scaled to zero had no GPUs then, and the average has to say so.
	w := a.f.Window
	if step := time.Duration(w.Step); step > 0 {
		for t := w.Start; !t.After(w.End); t = t.Add(step) {
			by[t.UTC().Hour()].n++
		}
	}
	seen := [24]int{}
	for _, m := range a.f.Timeline(a.pods()) {
		hour := time.UnixMilli(m.T).UTC().Hour()
		h := &by[hour]
		seen[hour]++
		h.offered += m.Offered
		h.requested += m.Requested
		h.measured += m.Measured
		h.active += m.Active
	}
	out := []HourUse{}
	for hour, h := range by {
		// A snapshot with points off the window's steps is averaged over the points it has.
		h.n = max(h.n, seen[hour])
		if h.n == 0 {
			continue
		}
		n := float64(h.n)
		u := HourUse{Hour: hour, OfferedGPUs: h.offered / n, RequestedGPUs: h.requested / n}
		if h.measured > 0 {
			u.Measured = true
			u.ActiveGPUs = h.active / h.measured * u.RequestedGPUs
		}
		out = append(out, u)
	}
	return out
}
