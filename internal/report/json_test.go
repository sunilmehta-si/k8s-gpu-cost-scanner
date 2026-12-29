package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := JSON(&buf, sampleReport()); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["schema"] != Schema {
		t.Errorf("schema = %v", got["schema"])
	}
	summary := got["summary"].(map[string]any)
	if summary["waste_gpu_hours"].(float64) != 168 {
		t.Errorf("summary = %v", summary)
	}
	if w := got["window"].(map[string]any); w["step"] != "5m0s" {
		t.Errorf("window = %v", w)
	}
	if n := len(got["findings"].([]any)); n != 3 {
		t.Errorf("%d findings", n)
	}
}

func TestCSV(t *testing.T) {
	var buf bytes.Buffer
	if err := CSV(&buf, sampleReport()); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || rows[0][0] != "rule" {
		t.Fatalf("rows = %v", rows)
	}
	if rows[1][0] != "GPU004" || rows[1][8] != "144.0000" || rows[1][9] != "576.0000" || rows[1][10] != "USD" {
		t.Errorf("first finding = %v", rows[1])
	}
	if rows[1][13] != "offered 192.0 GPU-hours | 75.0% of the node's GPU time no pod requested" {
		t.Errorf("evidence = %q", rows[1][13])
	}
}

func TestReadJSONRoundTrips(t *testing.T) {
	want := sampleReport()
	var buf bytes.Buffer
	if err := JSON(&buf, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read back\n%+v\nwant\n%+v", got, want)
	}
}

// A second scan appended to the first's file, with >> for >, was not read: diff and trend compared the older report
// and said nothing.
func TestReadJSONRefusesTwoReportsInOneFile(t *testing.T) {
	var buf bytes.Buffer
	JSON(&buf, sampleReport())
	one := buf.String()
	if _, err := ReadJSON(strings.NewReader(one + one)); err == nil || !strings.Contains(err.Error(), "more after the report") {
		t.Errorf("two reports: err = %v", err)
	}
	if _, err := ReadJSON(strings.NewReader(one + "\r\n")); err != nil {
		t.Errorf("a line break at the end: %v", err)
	}
}

func TestReadJSONRefusesOtherFiles(t *testing.T) {
	for in, want := range map[string]string{
		`{"summary": {}}`:                      "no schema field",
		`{"schema": "gpucost.report/v9"}`:      `reads "gpucost.report/v1"`,
		`rule,slug,severity`:                   "not a gpucost JSON report",
		`{"schema": "gpucost.report/v1", "x":`: "not a gpucost JSON report",
	} {
		if _, err := ReadJSON(strings.NewReader(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ReadJSON(%s) = %v, want an error with %q", in, err, want)
		}
	}
}
