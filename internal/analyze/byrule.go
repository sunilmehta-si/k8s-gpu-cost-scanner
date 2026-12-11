package analyze

import "sort"

// RuleWaste is what one rule's findings add up to: with hundreds of findings, where the waste is.
type RuleWaste struct {
	Rule  string `json:"rule"`
	Slug  string `json:"slug"`
	Title string `json:"title"`
	// Findings is how many of the rule's findings counted waste.
	Findings      int     `json:"findings"`
	WasteGPUHours float64 `json:"waste_gpu_hours"`
	WasteCost     float64 `json:"waste_cost"`
	// Priced is false when any of the findings is on a node without a price: WasteCost is then a floor.
	Priced bool `json:"priced"`
}

// wasteByRule adds the findings' waste up by rule, the rule with the most GPU-hours first. Advice, which counts no
// waste, is left out.
func wasteByRule(findings []Finding) []RuleWaste {
	by := map[string]*RuleWaste{}
	for _, f := range findings {
		if f.WasteGPUHours <= 0 {
			continue
		}
		r := by[f.Rule]
		if r == nil {
			r = &RuleWaste{Rule: f.Rule, Slug: f.Slug, Title: f.Title, Priced: true}
			by[f.Rule] = r
		}
		r.Findings++
		r.WasteGPUHours += f.WasteGPUHours
		r.WasteCost += f.WasteCost
		r.Priced = r.Priced && f.Priced
	}
	out := make([]RuleWaste, 0, len(by))
	for _, r := range by {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].WasteGPUHours != out[j].WasteGPUHours {
			return out[i].WasteGPUHours > out[j].WasteGPUHours
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}
