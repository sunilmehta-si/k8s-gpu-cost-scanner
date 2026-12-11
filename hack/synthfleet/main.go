// Command synthfleet writes a synthetic scenario's metrics as OpenMetrics, for promtool to backfill into
// Prometheus. The scenario is "demo" unless another is named.
//
//	go run ./hack/synthfleet > demo.om
//	go run ./hack/synthfleet servers > servers.om   (or demo-later, faults)
//	go run ./hack/synthfleet --end servers     print the end of the scenario's window
//	promtool tsdb create-blocks-from openmetrics demo.om data/
package main

import (
	"fmt"
	"os"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/synth"
)

func main() {
	name, end := "demo", false
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "--end" {
		end, args = true, args[1:]
	}
	if len(args) > 0 {
		name = args[0]
	}
	sc, ok := synth.Scenarios()[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "synthfleet: no scenario %q\n", name)
		os.Exit(2)
	}
	if end {
		fmt.Println(sc.End.UTC().Format("2006-01-02T15:04:05Z"))
		return
	}
	if err := sc.Generate().WriteOpenMetrics(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "synthfleet:", err)
		os.Exit(1)
	}
}
