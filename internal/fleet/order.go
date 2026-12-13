package fleet

import (
	"cmp"
	"slices"
)

// sortedKeys returns a map's keys in order. Go walks a map in a different order each run, and a sum of floats
// depends on the order in its last digits: whatever is added up over a map is added up over its sorted keys, so
// that the same snapshot gives the same report every time.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
