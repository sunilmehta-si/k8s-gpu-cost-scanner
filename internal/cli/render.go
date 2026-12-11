package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
)

// runRender writes a saved JSON report in another format. One scan can then feed a job summary, a page and a
// metrics file without asking Prometheus three times, and a report can be read months after its metrics are gone.
func runRender(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: gpucost render [flags] REPORT.json\n\n"+
			"Writes a report saved by gpucost scan -o json in another format. Nothing is queried and nothing\n"+
			"is analysed again: the figures are the saved report's.\n\n")
		fs.PrintDefaults()
	}
	output := fs.String("o", "table", "output format: table, json, markdown, csv, html or prometheus")
	outFile := fs.String("out", "", "write the report to `FILE` instead of standard output")
	verbose := fs.Bool("verbose", false, "show advice findings and the PromQL used")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err}
	}
	if fs.NArg() != 1 {
		return usagef("want one report, REPORT.json, got %d arguments", fs.NArg())
	}
	render, err := renderer(*output, *verbose)
	if err != nil {
		return err
	}
	rep, err := readReport(fs.Arg(0))
	if err != nil {
		return err
	}
	return writeTo(*outFile, stdout, func(w io.Writer) error { return render(w, rep) })
}
