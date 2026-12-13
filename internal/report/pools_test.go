package report

import (
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// The fleet by node pool is shown where node labels name the pools, in every format a person reads.
func TestFormatsShowNodePools(t *testing.T) {
	r := sampleReport()
	r.Pools = []analyze.PoolUse{
		{Pool: "train-spot", Capacity: "spot", GPU: "h100-80gb", Nodes: 2, GPUs: 16, OfferedGPUHours: 384, RequestedGPUHours: 288, Activity: 0.45, Measured: true, Cost: 1536, Priced: true, WasteGPUHours: 96},
		{Pool: "serve|a", Capacity: "mixed", GPU: "mixed", Nodes: 3, GPUs: 12, OfferedGPUHours: 288, RequestedGPUHours: 288, Cost: 201.6, Priced: true},
		{Pool: "", GPU: "unknown", Nodes: 1, GPUs: 4, OfferedGPUHours: 96, RequestedGPUHours: 96},
	}
	var text, md, page strings.Builder
	if err := Text(&text, r, TextOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nNode pools\n  POOL             CAPACITY  GPU        NODES  GPUS  OFFERED  REQUESTED       ACTIVITY  COST       WASTE GPU-HOURS\n",
		"  train-spot       spot      h100-80gb  2      16    384.0    288.0 (75.0%)   45.0%     $1,536.00  96.0\n",
		"  serve|a          mixed     mixed      3      12    288.0    288.0 (100.0%)  n/a       $201.60    0.0\n",
		"  (no pool label)  -         -          1      4     96.0     96.0 (100.0%)   n/a       unpriced   0.0\n",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
	if i, j := strings.Index(text.String(), "\nNode pools\n"), strings.Index(text.String(), "\nNodes\n"); j >= 0 && i > j {
		t.Error("the pools come after the nodes they add up")
	}
	if err := Markdown(&md, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"### Node pools\n\n| Pool | Capacity | GPU | Nodes | GPUs | Offered | Requested | Activity | Cost | Waste |\n",
		"| train-spot | spot | h100-80gb | 2 | 16 | 384.0 | 288.0 (75.0%) | 45.0% | $1,536.00 | 96.0 GPU-h |\n",
		// A pipe in a pool's name does not break the table.
		"| serve\\|a | mixed | mixed | 3 |",
		"| (no pool label) | - | - | 1 |",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown lacks %q:\n%s", want, md.String())
		}
	}
	if err := HTML(&page, r); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<h2>Node pools</h2>`,
		`<tr><td>train-spot</td><td>spot</td><td>h100-80gb</td><td class="n">2</td><td class="n">16</td>`,
		`<td>(no pool label)</td><td>-</td>`,
	} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("page lacks %q", want)
		}
	}

	// No pools, no table.
	r.Pools = nil
	text.Reset()
	md.Reset()
	page.Reset()
	Text(&text, r, TextOptions{})
	Markdown(&md, r)
	HTML(&page, r)
	for name, out := range map[string]string{"text": text.String(), "markdown": md.String(), "html": page.String()} {
		if strings.Contains(out, "Node pools") {
			t.Errorf("%s has a pools table for a fleet with none", name)
		}
	}
}

// The metrics gpucost writes carry the pools by name, for a dashboard of what each pool offers and wastes.
func TestPrometheusNodePools(t *testing.T) {
	r := sampleReport()
	r.Pools = []analyze.PoolUse{
		{Pool: "train-spot", Capacity: "spot", GPU: "h100-80gb", Nodes: 2, GPUs: 16, OfferedGPUHours: 384, RequestedGPUHours: 288, WasteGPUHours: 96},
		{Pool: "serve", GPU: "l4", Nodes: 3, GPUs: 12, OfferedGPUHours: 288, RequestedGPUHours: 288},
		{Pool: "", GPU: "unknown", Nodes: 1, GPUs: 4, OfferedGPUHours: 96, RequestedGPUHours: 96},
	}
	out := renderProm(t, r)
	for _, want := range []string{
		"# TYPE gpucost_pool_nodes gauge\ngpucost_pool_nodes{pool=\"serve\"} 3\ngpucost_pool_nodes{pool=\"train-spot\",capacity=\"spot\"} 2\n",
		`gpucost_pool_offered_gpu_seconds{pool="train-spot",capacity="spot"} 1382400` + "\n",
		`gpucost_pool_requested_gpu_seconds{pool="train-spot",capacity="spot"} 1036800` + "\n",
		`gpucost_pool_waste_gpu_seconds{pool="train-spot",capacity="spot"} 345600` + "\n",
		`gpucost_pool_waste_gpu_seconds{pool="serve"} 0` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `pool=""`) {
		t.Errorf("a pool with no name:\n%s", out)
	}
	r.Pools = nil
	if out := renderProm(t, r); strings.Contains(out, "gpucost_pool_") {
		t.Errorf("pool metrics for a fleet with no pools:\n%s", out)
	}
}
