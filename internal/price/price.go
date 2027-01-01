// Package price decides what one GPU-hour costs on each node.
//
// gpucost ships no prices of its own: list prices differ by cloud, region, commitment and contract, and a
// made-up number would make every dollar in the report wrong. Prices come from you (a CSV file or flags) or
// from OpenCost; a node with no price is reported in GPU-hours only and named as a blind spot.
package price

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/fleet"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/gpu"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/snapshot"
)

// Price is the cost of one GPU-hour on a node, and where that number came from.
type Price struct {
	PerGPUHour float64 `json:"per_gpu_hour"`
	Source     string  `json:"source"`
}

// Table holds the prices you set, by node pool, GPU product, product family or instance type, and a default.
type Table struct {
	products  map[gpu.Product]float64
	instances map[string]float64
	pools     map[string]float64
	fallback  *float64
	origin    map[string]string
}

// NewTable returns an empty table.
func NewTable() *Table {
	return &Table{products: map[gpu.Product]float64{}, instances: map[string]float64{}, pools: map[string]float64{}, origin: map[string]string{}}
}

// Len is the number of prices set.
func (t *Table) Len() int {
	n := len(t.products) + len(t.instances) + len(t.pools)
	if t.fallback != nil {
		n++
	}
	return n
}

// Set adds one price. The key is a GPU product in any spelling ("H100 80GB", "h100-80gb", "nvidia-l4"), a product
// family without memory size ("a100"), "instance:" and a cloud instance type ("instance:a2-highgpu-1g"), "pool:"
// and a node pool's name ("pool:inference-spot"), or "*" for every GPU nothing else prices. origin says where the price came from, for the report.
func (t *Table) Set(key string, perGPUHour float64, origin string) error {
	key = strings.TrimSpace(key)
	// strconv reads "inf" and "Infinity" as a number: a price of infinity would make every cost in the report
	// infinite, and the formats print it as n/a or +Inf.
	if perGPUHour < 0 || math.IsNaN(perGPUHour) || math.IsInf(perGPUHour, 0) {
		return fmt.Errorf("price for %q must be a finite number zero or above", key)
	}
	pool, isPool := named(key, "pool:")
	it, isInstance := named(key, "instance:")
	switch {
	case key == "":
		return errors.New("price with an empty key")
	case key == "*":
		v := perGPUHour
		t.fallback = &v
		t.origin["*"] = origin
	case isPool:
		if pool == "" {
			return errors.New(`"pool:" needs a node pool's name`)
		}
		t.pools[pool] = perGPUHour
		t.origin["pool:"+pool] = origin
	case isInstance:
		if it == "" {
			return errors.New(`"instance:" needs an instance type`)
		}
		t.instances[it] = perGPUHour
		t.origin["instance:"+it] = origin
	default:
		p := gpu.Normalize(key)
		if p == gpu.Unknown {
			return fmt.Errorf("%q does not name a GPU", key)
		}
		t.products[p] = perGPUHour
		t.origin[string(p)] = origin
	}
	return nil
}

// named reads a key that starts with the prefix "pool:" or "instance:", written in any case as a GPU's name may
// be, and returns the name after it. The name itself is kept as written: Kubernetes names are case-sensitive.
func named(key, prefix string) (string, bool) {
	if len(key) < len(prefix) || !strings.EqualFold(key[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(key[len(prefix):]), true
}

// ParseFlag reads a --price value: key=price, for example h100-80gb=4.10.
func (t *Table) ParseFlag(v string) error {
	key, val, ok := strings.Cut(v, "=")
	if !ok {
		return fmt.Errorf("--price %q: want key=price, for example h100-80gb=4.10", v)
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
	if err != nil {
		return fmt.Errorf("--price %q: %w", v, err)
	}
	return t.Set(key, f, "--price "+strings.TrimSpace(key))
}

// LoadCSV reads prices from a CSV file with a header row naming a "gpu" column (the key, as for Set) and a
// "price_per_gpu_hour" column. Other columns, such as a note on where the price came from, are ignored. Lines
// starting with # are comments. One GPU given two different prices in the file is an error.
func (t *Table) LoadCSV(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return t.readCSV(f, path)
}

const byteOrderMark = "\ufeff"

func (t *Table) readCSV(r io.Reader, name string) error {
	// Spreadsheets saving "CSV UTF-8" (Excel, Numbers) and PowerShell's Export-Csv start the file with a byte
	// order mark. It goes before the CSV is read: left in, it makes a quoted first header a quote in the middle of
	// a field, which the reader refuses.
	br := bufio.NewReader(r)
	if lead, err := br.Peek(len(byteOrderMark)); err == nil && string(lead) == byteOrderMark {
		_, _ = br.Discard(len(byteOrderMark))
	}
	cr := csv.NewReader(br)
	cr.Comment = '#'
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true
	header, err := cr.Read()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	keyCol, priceCol := -1, -1
	for i, h := range header {
		var col *int
		h = strings.ToLower(strings.TrimSpace(h))
		switch h {
		case "gpu":
			col = &keyCol
		case "price_per_gpu_hour":
			col = &priceCol
		default:
			continue
		}
		// Which of the two is meant is not gpucost's to guess: every cost in the report hangs on it.
		if *col >= 0 {
			return fmt.Errorf("%s: columns %d and %d are both %q: keep one", name, *col+1, i+1, h)
		}
		*col = i
	}
	if keyCol < 0 || priceCol < 0 {
		return fmt.Errorf(`%s: the header must name a "gpu" and a "price_per_gpu_hour" column`, name)
	}
	// The line that set each key, and its price: the same GPU twice in one file at two prices is a mistake to
	// point at, not one to settle by taking the later line.
	type row struct {
		line  int
		price float64
	}
	set := map[string]row{}
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		// The line in the file, not the count of rows: the reader skips comments and blank lines.
		line, _ := cr.FieldPos(0)
		if len(rec) <= keyCol || len(rec) <= priceCol {
			return fmt.Errorf("%s line %d: too few columns", name, line)
		}
		// 0,70 without quotes is two cells, a price of 0 and a 70 no column of the header has room for.
		if len(rec) > len(header) && len(rec) > priceCol+1 && digits(rec[priceCol+1]) {
			return fmt.Errorf("%s line %d: price %s,%s is split by its comma: write it with a decimal point and no separator",
				name, line, rec[priceCol], rec[priceCol+1])
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(rec[priceCol]), 64)
		if err != nil {
			return fmt.Errorf("%s line %d: price %q: %w", name, line, rec[priceCol], err)
		}
		if err := t.Set(rec[keyCol], v, name); err != nil {
			return fmt.Errorf("%s line %d: %w", name, line, err)
		}
		k := canonical(rec[keyCol])
		if prev, ok := set[k]; ok && prev.price != v {
			return fmt.Errorf("%s line %d: %s is priced %g here and %g on line %d", name, line, k, v, prev.price, prev.line)
		}
		set[k] = row{line, v}
	}
}

// digits reports whether a cell is digits alone, as what follows a decimal comma or a thousands separator is.
func digits(cell string) bool {
	cell = strings.TrimSpace(cell)
	return cell != "" && strings.Trim(cell, "0123456789") == ""
}

// canonical is the key a price is stored under: "h100 80GB" and "nvidia-h100-80gb" are both h100-80gb. The key
// must be one Set accepted.
func canonical(key string) string {
	key = strings.TrimSpace(key)
	if key == "*" {
		return key
	}
	if pool, ok := named(key, "pool:"); ok {
		return "pool:" + pool
	}
	if it, ok := named(key, "instance:"); ok {
		return "instance:" + it
	}
	return string(gpu.Normalize(key))
}

// Book prices every node of a fleet.
type Book struct {
	nodes map[string]Price
}

// For returns the price of a GPU-hour on the node, or false when nothing priced it.
func (b *Book) For(node string) (Price, bool) {
	p, ok := b.nodes[node]
	return p, ok
}

// Resolve prices each node, most specific first: your price for its node pool, for its instance type, for its
// exact GPU product, for the product's family, then OpenCost's price for the node, then your "*" default.
func Resolve(t *Table, f *fleet.Fleet, s *snapshot.Snapshot) *Book {
	opencost := map[string]float64{}
	for _, smp := range s.Instant["opencost_gpu_hourly"] {
		// NaN and +Inf are no price: one +Inf sample in the window makes the window's average +Inf, and an
		// infinite price would make every total of the report infinite.
		if n := smp.Labels["node"]; n != "" && smp.Value > 0 && !math.IsNaN(smp.Value) && !math.IsInf(smp.Value, 0) {
			opencost[n] = smp.Value
		}
	}
	b := &Book{nodes: map[string]Price{}}
	for name, n := range f.Nodes {
		// A pool is bought one way, on demand, spot or reserved: its price says more than the GPU's model does.
		if v, ok := t.pools[n.Pool]; ok && n.Pool != "" {
			b.nodes[name] = Price{v, t.origin["pool:"+n.Pool] + " (node pool " + n.Pool + ")"}
			continue
		}
		if v, ok := t.instances[n.InstanceType]; ok && n.InstanceType != "" {
			b.nodes[name] = Price{v, t.origin["instance:"+n.InstanceType] + " (instance " + n.InstanceType + ")"}
			continue
		}
		if v, ok := t.products[n.Product]; ok {
			b.nodes[name] = Price{v, t.origin[string(n.Product)] + " (" + string(n.Product) + ")"}
			continue
		}
		if v, ok := t.products[n.Product.Family()]; ok {
			b.nodes[name] = Price{v, t.origin[string(n.Product.Family())] + " (" + string(n.Product.Family()) + ")"}
			continue
		}
		if v, ok := opencost[name]; ok {
			b.nodes[name] = Price{v, "OpenCost node_gpu_hourly_cost"}
			continue
		}
		if t.fallback != nil {
			b.nodes[name] = Price{*t.fallback, t.origin["*"] + " (default *)"}
		}
	}
	return b
}
