package price

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

func TestLoadCSV(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.csv")
	os.WriteFile(path, []byte(`# Our committed-use rates, Nov 2026
gpu,price_per_gpu_hour,note
NVIDIA H100 80GB HBM3,4.10,3-year commitment
a100,2.20,
instance:g2-standard-8,0.71,L4 VM
*,1.00,anything else
`), 0o600)
	tb := NewTable()
	if err := tb.LoadCSV(path); err != nil {
		t.Fatal(err)
	}
	if tb.Len() != 4 || tb.products["h100-80gb"] != 4.10 || tb.instances["g2-standard-8"] != 0.71 || *tb.fallback != 1 {
		t.Errorf("table = %+v", tb)
	}
}

func TestLoadCSVFromASpreadsheet(t *testing.T) {
	// Excel's "CSV UTF-8" starts the file with a byte order mark, and ends lines with CRLF.
	tb := NewTable()
	if err := tb.readCSV(strings.NewReader("\ufeffgpu,price_per_gpu_hour\r\nl4,0.70\r\n"), "prices.csv"); err != nil {
		t.Fatal(err)
	}
	if tb.products["l4"] != 0.70 {
		t.Errorf("table = %+v", tb.products)
	}
}

// PowerShell's Export-Csv -Encoding UTF8 starts the file with a byte order mark and quotes every field. A quote
// after the mark is a quote at the start of the field, not one in the middle of an unquoted one.
func TestLoadCSVWithAQuotedHeaderAfterAByteOrderMark(t *testing.T) {
	tb := NewTable()
	in := "\ufeff\"gpu\",\"price_per_gpu_hour\"\r\n\"l4\",\"0.70\"\r\n\"pool:inference-spot\",\"0.28\"\r\n"
	if err := tb.readCSV(strings.NewReader(in), "prices.csv"); err != nil {
		t.Fatal(err)
	}
	if tb.products["l4"] != 0.70 || tb.pools["inference-spot"] != 0.28 {
		t.Errorf("table = %+v, %+v", tb.products, tb.pools)
	}
}

func TestLoadCSVSameRowTwice(t *testing.T) {
	// The same price twice is no contradiction; the error names both lines when there is one.
	if err := NewTable().readCSV(strings.NewReader("gpu,price_per_gpu_hour\nl4,0.7\nnvidia-l4,0.7\n"), "p.csv"); err != nil {
		t.Errorf("the same price twice: %v", err)
	}
	err := NewTable().readCSV(strings.NewReader("gpu,price_per_gpu_hour\nl4,0.7\na100,2\nNVIDIA L4,0.8\n"), "p.csv")
	if err == nil || !strings.Contains(err.Error(), "p.csv line 4: l4 is priced 0.8 here and 0.7 on line 2") {
		t.Errorf("err = %v", err)
	}
}

// A prices file opens with a comment, as the shipped example does, and has blank lines between its groups. An
// error names the line an editor shows, not the count of rows read.
func TestLoadCSVErrorsNameTheFileLine(t *testing.T) {
	body := "# Our rates.\n" + // line 1
		"gpu,price_per_gpu_hour\n" + // 2
		"\n" + // 3
		"# on demand\n" + // 4
		"l4,0.70\n" + // 5
		"\n" + // 6
		"# reserved\n" + // 7
		"h100-80gb,cheap\n" // 8
	err := NewTable().readCSV(strings.NewReader(body), "p.csv")
	if err == nil || !strings.Contains(err.Error(), "p.csv line 8: price") {
		t.Errorf("bad price on line 8: %v", err)
	}
	body = strings.Replace(body, "h100-80gb,cheap", "NVIDIA L4,0.80", 1)
	err = NewTable().readCSV(strings.NewReader(body), "p.csv")
	if err == nil || !strings.Contains(err.Error(), "p.csv line 8: l4 is priced 0.8 here and 0.7 on line 5") {
		t.Errorf("one GPU priced on lines 5 and 8: %v", err)
	}
	err = NewTable().readCSV(strings.NewReader("# c\ngpu,price_per_gpu_hour\n\nl4\n"), "p.csv")
	if err == nil || !strings.Contains(err.Error(), "p.csv line 4: too few columns") {
		t.Errorf("short row on line 4: %v", err)
	}
}

func TestLoadCSVErrors(t *testing.T) {
	for name, body := range map[string]string{
		"no header columns": "product,cost\nl4,1\n",
		"bad number":        "gpu,price_per_gpu_hour\nl4,cheap\n",
		"negative":          "gpu,price_per_gpu_hour\nl4,-1\n",
		"empty key":         "gpu,price_per_gpu_hour\n,1\n",
		"empty instance":    "gpu,price_per_gpu_hour\ninstance:,1\n",
		"infinite":          "gpu,price_per_gpu_hour\nl4,inf\n",
		"infinity":          "gpu,price_per_gpu_hour\nl4,+Infinity\n",
		"not a number":      "gpu,price_per_gpu_hour\nl4,NaN\n",
		"same GPU twice":    "gpu,price_per_gpu_hour\nh100-80gb,4.10\nNVIDIA H100 80GB HBM3,3.90\n",
		"same pool twice":   "gpu,price_per_gpu_hour\npool:spot,1\npool: spot ,2\n",
	} {
		err := NewTable().readCSV(strings.NewReader(body), name)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseFlag(t *testing.T) {
	tb := NewTable()
	if err := tb.ParseFlag("h100-80gb=4.5"); err != nil || tb.products["h100-80gb"] != 4.5 {
		t.Errorf("err %v, table %+v", err, tb.products)
	}
	for _, bad := range []string{"h100", "h100=x", "=3", "h100=inf", "h100=-Inf", "h100=NaN"} {
		if err := NewTable().ParseFlag(bad); err == nil {
			t.Errorf("--price %q accepted", bad)
		}
	}
}

// A GPU's name is read in any case, and so is a header. "Pool:" and "INSTANCE:" are the same prefixes: read as a
// GPU model named "pool:inference-spot" they priced no node, and said nothing.
func TestPoolAndInstancePrefixesInAnyCase(t *testing.T) {
	tb := NewTable()
	if err := tb.ParseFlag("Pool:inference-spot=0.28"); err != nil {
		t.Fatal(err)
	}
	if err := tb.readCSV(strings.NewReader("gpu,price_per_gpu_hour\nINSTANCE: a2-highgpu-1g,3.67\n"), "prices.csv"); err != nil {
		t.Fatal(err)
	}
	if tb.pools["inference-spot"] != 0.28 || tb.instances["a2-highgpu-1g"] != 3.67 || len(tb.products) != 0 {
		t.Errorf("pools %v, instances %v, products %v", tb.pools, tb.instances, tb.products)
	}
	// The same pool under both spellings at two prices is still one pool priced twice.
	err := NewTable().readCSV(strings.NewReader("gpu,price_per_gpu_hour\npool:spot,1\nPOOL:spot,2\n"), "prices.csv")
	if err == nil || !strings.Contains(err.Error(), "line 3: pool:spot is priced 2 here and 1 on line 2") {
		t.Errorf("err = %v", err)
	}
}

func TestResolveOrder(t *testing.T) {
	f := &fleet.Fleet{Nodes: map[string]*fleet.Node{
		"by-instance": {Name: "by-instance", Product: "l4", InstanceType: "g2-standard-8"},
		"by-product":  {Name: "by-product", Product: "h100-80gb"},
		"by-family":   {Name: "by-family", Product: "a100-80gb"},
		"by-opencost": {Name: "by-opencost", Product: "t4"},
		"by-default":  {Name: "by-default", Product: gpu.Unknown},
	}}
	s := snapshot.New("t", "synthetic", snapshot.Window{})
	s.Instant["opencost_gpu_hourly"] = []prom.Sample{
		{Labels: prom.Labels{"node": "by-opencost"}, Value: 0.35},
		{Labels: prom.Labels{"node": "by-product"}, Value: 9.99},
	}
	tb := NewTable()
	tb.Set("instance:g2-standard-8", 0.71, "prices.csv")
	tb.Set("l4", 0.5, "prices.csv")
	tb.Set("h100-80gb", 4.10, "prices.csv")
	tb.Set("a100", 2.2, "prices.csv")
	tb.Set("*", 1, "prices.csv")
	b := Resolve(tb, f, s)
	want := map[string]float64{"by-instance": 0.71, "by-product": 4.10, "by-family": 2.2, "by-opencost": 0.35, "by-default": 1}
	for node, v := range want {
		p, ok := b.For(node)
		if !ok || p.PerGPUHour != v {
			t.Errorf("%s = %+v, want %v", node, p, v)
		}
	}
	if p, _ := b.For("by-opencost"); !strings.Contains(p.Source, "OpenCost") {
		t.Errorf("source = %q", p.Source)
	}

	// With no table and no OpenCost price, a node stays unpriced rather than getting a made-up number.
	if _, ok := Resolve(NewTable(), f, snapshot.New("t", "synthetic", snapshot.Window{})).For("by-product"); ok {
		t.Error("a node was priced from nothing")
	}
}

// A price for a node pool is the most specific there is: a pool is bought one way, and a spot pool of L4s does not
// cost what an on-demand one does.
func TestPriceByNodePool(t *testing.T) {
	f := &fleet.Fleet{Nodes: map[string]*fleet.Node{
		"spot-1":   {Name: "spot-1", Product: "l4", InstanceType: "g6.xlarge", Pool: "inference-spot", Capacity: "spot"},
		"spot-2":   {Name: "spot-2", Product: "l4", InstanceType: "g6.xlarge", Pool: "inference-spot", Capacity: "spot"},
		"demand-1": {Name: "demand-1", Product: "l4", InstanceType: "g6.xlarge", Pool: "research", Capacity: "on-demand"},
		"no-pool":  {Name: "no-pool", Product: "l4"},
	}}
	s := snapshot.New("t", "synthetic", snapshot.Window{})
	tb := NewTable()
	if err := tb.readCSV(strings.NewReader("gpu,price_per_gpu_hour,note\nl4,0.70,on demand\ninstance:g6.xlarge,0.80,on demand\npool: inference-spot ,0.28,last month's spot average\n"), "prices.csv"); err != nil {
		t.Fatal(err)
	}
	if tb.Len() != 3 {
		t.Errorf("%d prices", tb.Len())
	}
	b := Resolve(tb, f, s)
	for node, want := range map[string]float64{"spot-1": 0.28, "spot-2": 0.28, "demand-1": 0.80, "no-pool": 0.70} {
		if p, ok := b.For(node); !ok || p.PerGPUHour != want {
			t.Errorf("%s = %+v, want %v", node, p, want)
		}
	}
	if p, _ := b.For("spot-1"); !strings.Contains(p.Source, "(node pool inference-spot)") {
		t.Errorf("source = %q", p.Source)
	}
	// On the command line too, over the file.
	if err := tb.ParseFlag("pool:inference-spot=0.31"); err != nil {
		t.Fatal(err)
	}
	if p, _ := Resolve(tb, f, s).For("spot-2"); p.PerGPUHour != 0.31 || !strings.Contains(p.Source, "--price pool:inference-spot") {
		t.Errorf("spot-2 = %+v", p)
	}
	// A pool's price is no price for a node with no pool, and "pool:" alone names none.
	if err := NewTable().Set("pool:", 1, "t"); err == nil {
		t.Error(`"pool:" accepted`)
	}
	only := NewTable()
	only.Set("pool:research", 1, "t")
	if _, ok := Resolve(only, f, s).For("no-pool"); ok {
		t.Error("a node of no pool priced by a pool")
	}
}

// TestExamplePricesLoad keeps examples/prices.csv valid.
func TestExamplePricesLoad(t *testing.T) {
	tb := NewTable()
	if err := tb.LoadCSV(filepath.Join("..", "..", "examples", "prices.csv")); err != nil {
		t.Fatal(err)
	}
	if tb.Len() < 5 {
		t.Errorf("only %d prices", tb.Len())
	}
	// Its comment lists the keys a price can have, and left out a node pool's.
	text, err := os.ReadFile(filepath.Join("..", "..", "examples", "prices.csv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"instance:"`, `"pool:"`, `"*"`} {
		if !strings.Contains(string(text), key) {
			t.Errorf("examples/prices.csv does not say that %s can have a price", key)
		}
	}
}

// One +Inf sample of node_gpu_hourly_cost in the window makes its average over the window +Inf. That is no price:
// an infinite one would make every cost of the node, and the fleet's totals, infinite. The node falls through to
// the "*" default.
func TestOpenCostInfinityIsNoPrice(t *testing.T) {
	f := &fleet.Fleet{Nodes: map[string]*fleet.Node{
		"inf": {Name: "inf", Product: "t4"},
		"ok":  {Name: "ok", Product: "t4"},
	}}
	s := snapshot.New("t", "synthetic", snapshot.Window{})
	s.Instant["opencost_gpu_hourly"] = []prom.Sample{
		{Labels: prom.Labels{"node": "inf"}, Value: math.Inf(1)},
		{Labels: prom.Labels{"node": "ok"}, Value: 0.35},
	}
	tb := NewTable()
	tb.Set("*", 1, "prices.csv")
	b := Resolve(tb, f, s)
	if p, ok := b.For("inf"); !ok || p.PerGPUHour != 1 || !strings.Contains(p.Source, "default") {
		t.Errorf("inf = %+v, %v; want the default price", p, ok)
	}
	if p, _ := b.For("ok"); p.PerGPUHour != 0.35 {
		t.Errorf("ok = %+v", p)
	}
}

// A header that names a column twice, two clouds' price lists side by side, has no one column to read: the last was
// taken without a word, and every GPU had the other cloud's price.
func TestCSVWithAColumnTwiceIsRefused(t *testing.T) {
	for in, want := range map[string]string{
		"gpu,price_per_gpu_hour,price_per_gpu_hour\nl4,0.70,1.10\n":           `columns 2 and 3 are both "price_per_gpu_hour"`,
		"gpu,price_per_gpu_hour,GPU \nl4,0.70,a100\n":                         `columns 1 and 3 are both "gpu"`,
		"gpu,note,price_per_gpu_hour,note\nl4,ours,0.70,until the contract\n": "",
	} {
		tb := NewTable()
		err := tb.readCSV(strings.NewReader(in), "p.csv")
		if want == "" && (err != nil || tb.Len() != 1) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}

// docs/pricing.md says which GPUs divide into 4 compute slices, "the other MIG-capable GPUs into 7": a GPU the code
// divides by 4 and the page does not name is priced at nearly twice what the page says.
func TestPricingDocNamesTheGPUsOfFourSlices(t *testing.T) {
	b, err := os.ReadFile("../../docs/pricing.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, product := range map[string]gpu.Product{"A30": "a30", "RTX PRO 6000": "rtx-pro-6000"} {
		if share, known := (gpu.MIG{Compute: 1}).Share(product); share != 0.25 || !known {
			t.Errorf("a slice of a %s is %v of it", name, share)
		}
		line := ""
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "4 compute slices") {
				line = l
			}
		}
		if !strings.Contains(line, name) {
			t.Errorf("docs/pricing.md does not say a %s divides into 4 slices: %q", name, line)
		}
	}
}

// A price written with a decimal comma and no quotes is two cells of a CSV: "0,70" was read as a price of 0, and every
// L4 of the report was free. A thousands separator, "1,250", does the same.
func TestLoadCSVRefusesAPriceSplitByAComma(t *testing.T) {
	for in, want := range map[string]string{
		"gpu,price_per_gpu_hour\na100,2.20\nl4,0,70\n":             "p.csv line 3: price 0,70",
		"gpu,price_per_gpu_hour,note\nh100,4,10,on demand\n":       "p.csv line 2: price 4,10",
		"gpu,price_per_gpu_hour\nl4,\"0,70\"\n":                    "p.csv line 2: price \"0,70\"",
		"gpu,price_per_gpu_hour\nl4,0.70,\na100,2.20,,\n":          "",
		"gpu,price_per_gpu_hour\nl4,0.70,our rate\n":               "",
		"gpu,price_per_gpu_hour,node_count\nl4,1,70\n":             "",
		"gpu,price_per_gpu_hour,note\nl4,0.70,ours, not a quote\n": "",
	} {
		tb := NewTable()
		err := tb.readCSV(strings.NewReader(in), "p.csv")
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}
