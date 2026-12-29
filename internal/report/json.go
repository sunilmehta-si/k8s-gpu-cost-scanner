package report

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// Schema names the JSON report's format. It changes only when a field is removed or changes meaning; new fields
// can appear under the same schema.
const Schema = "gpucost.report/v1"

type jsonReport struct {
	Schema string `json:"schema"`
	*analyze.Report
}

// JSON writes the whole report as indented JSON, for scripts and dashboards.
func JSON(w io.Writer, r *analyze.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(jsonReport{Schema: Schema, Report: r})
}

// ReadJSON reads a report written by JSON, as a later run needs it to compare two reports. A file of another
// schema is refused: its fields may mean something else.
func ReadJSON(r io.Reader) (*analyze.Report, error) {
	var in struct {
		Schema string `json:"schema"`
		analyze.Report
	}
	dec := json.NewDecoder(io.LimitReader(r, 256<<20))
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("not a gpucost JSON report: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("there is more after the report: a file holds one, so write each scan to its own")
	}
	switch {
	case in.Schema == "":
		return nil, fmt.Errorf("not a gpucost JSON report: it has no schema field (write one with gpucost scan -o json)")
	case in.Schema != Schema:
		return nil, fmt.Errorf("report has schema %q, this gpucost reads %q", in.Schema, Schema)
	}
	return &in.Report, nil
}

// CSV writes one row per finding, for spreadsheets and tickets.
func CSV(w io.Writer, r *analyze.Report) error {
	cw := csv.NewWriter(w)
	header := []string{"rule", "slug", "severity", "title", "target", "namespace", "node", "pods",
		"waste_gpu_hours", "waste_cost", "currency", "priced", "idle_gpu_hours", "evidence", "recommendation"}
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, f := range r.Findings {
		row := []string{
			f.Rule, f.Slug, string(f.Severity), f.Title, f.Target, f.Namespace, f.Node, strings.Join(f.Pods, " "),
			num(f.WasteGPUHours), num(f.WasteCost), r.Currency, strconv.FormatBool(f.Priced), num(f.IdleGPUHours),
			strings.Join(f.Evidence, " | "), f.Recommendation,
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func num(v float64) string { return fmt.Sprintf("%.4f", v) }
