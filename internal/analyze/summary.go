package analyze

// summary adds the fleet up.
func (a *analysis) summary() Summary {
	s := Summary{Findings: map[Severity]int{}}
	pricedOffered := 0.0
	for _, n := range a.f.SortedNodes() {
		h := a.f.OfferedGPUHours(n)
		s.OfferedGPUHours += h
		if c, ok := a.cost(n.Name, h); ok {
			s.OfferedCost += c
			pricedOffered += h
		}
	}
	s.Nodes = len(a.f.Nodes)
	for _, n := range a.f.Nodes {
		if n.DRA {
			s.DRANodes++
		}
	}
	priced, active, powered := 0.0, 0.0, 0.0
	for _, p := range a.pods() {
		s.Pods++
		eq, _ := a.f.GPUEquivalents(p)
		s.RequestedGPUHours += eq
		if len(p.Claims) > 0 {
			s.ClaimPods++
			s.ClaimGPUHours += eq
		}
		if c, ok := a.cost(p.Node, eq); ok {
			s.Cost += c
			priced += eq
		}
		if kwh, ok := energy(p); ok {
			s.EnergyKWh += kwh
			powered += eq
		}
		if p.Usage.Activity.Measured() {
			measured := eq * p.Usage.Coverage
			s.MeasuredGPUHours += measured
			active += measured * p.Usage.Activity.Avg
		}
	}
	if s.RequestedGPUHours > 0 {
		s.PricedShare = priced / s.RequestedGPUHours
		s.PoweredShare = powered / s.RequestedGPUHours
	} else if s.OfferedGPUHours > 0 {
		// No pod in scope requested a GPU. The nodes' own GPU-hours still have prices, and so does their waste.
		s.PricedShare = pricedOffered / s.OfferedGPUHours
	}
	if s.MeasuredGPUHours > 0 {
		s.Activity = active / s.MeasuredGPUHours
	}
	for _, fd := range a.findings {
		s.WasteGPUHours += fd.WasteGPUHours
		s.WasteCost += fd.WasteCost
		s.IdleGPUHours += fd.IdleGPUHours
		s.Findings[fd.Severity]++
	}
	return s
}
