// Command synthfleet writes a synthetic scenario's metrics as OpenMetrics, for promtool to backfill into
// Prometheus. The scenario is "demo" unless another is named.
//
//	go run ./hack/synthfleet > demo.om
//	go run ./hack/synthfleet servers > servers.om
//	promtool tsdb create-blocks-from openmetrics demo.om data/
package main

import (
	"fmt"
	"os"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/synth"
)

func main() {
	name := "demo"
	if len(os.Args) > 1 {
		name = os.Args[1]
	}
	sc, ok := synth.Scenarios()[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "synthfleet: no scenario %q\n", name)
		os.Exit(2)
	}
	if err := sc.Generate().WriteOpenMetrics(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "synthfleet:", err)
		os.Exit(1)
	}
}
