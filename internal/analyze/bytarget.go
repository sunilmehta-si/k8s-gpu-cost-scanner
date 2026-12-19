package analyze

// ByTarget merges the findings that share a rule and a target into one, in the order of the first of each: the
// rules that judge pods one by one make a finding for each pod, and two idle pods of one Deployment are two
// findings that name the same workload. Comparing reports, or lining them up, goes by rule and target, and wants
// their sum. The merged finding has every pod, the highest severity, the summed hours and costs, and is priced
// when all of its parts were; its node is the one they share, or none.
func ByTarget(fs []Finding) []Finding {
	out := make([]Finding, 0, len(fs))
	at := map[string]int{}
	for _, f := range fs {
		k := f.Rule + "\x00" + f.Target
		i, ok := at[k]
		if !ok {
			at[k] = len(out)
			f.Pods = append([]string(nil), f.Pods...)
			f.Evidence = append([]string(nil), f.Evidence...)
			f.Claims = append([]string(nil), f.Claims...)
			out = append(out, f)
			continue
		}
		m := &out[i]
		m.Pods = append(m.Pods, f.Pods...)
		m.Evidence = appendNew(m.Evidence, f.Evidence...)
		m.Claims = appendNew(m.Claims, f.Claims...)
		if f.Severity.rank() < m.Severity.rank() {
			m.Severity = f.Severity
		}
		if m.Node != f.Node {
			m.Node = ""
		}
		m.WasteGPUHours += f.WasteGPUHours
		m.WasteCost += f.WasteCost
		m.IdleGPUHours += f.IdleGPUHours
		m.BusyGPUHours += f.BusyGPUHours
		m.BusyCost += f.BusyCost
		m.Priced = m.Priced && f.Priced
	}
	return out
}

func appendNew(list []string, more ...string) []string {
	for _, s := range more {
		found := false
		for _, have := range list {
			if have == s {
				found = true
				break
			}
		}
		if !found {
			list = append(list, s)
		}
	}
	return list
}
