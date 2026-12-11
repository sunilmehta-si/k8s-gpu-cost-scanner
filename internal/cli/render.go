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
	// The report may come before the flags, as in "gpucost render report.json -o html": the flag package stops at
	// the first argument that is not a flag, so carry on past each one.
	var reports []string
	for fs.NArg() > 0 {
		reports = append(reports, fs.Arg(0))
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return err
			}
			return usageError{err}
		}
	}
	if len(reports) != 1 {
		return usagef("want one report, REPORT.json, got %d", len(reports))
	}
	render, err := renderer(*output, *verbose)
	if err != nil {
		return err
	}
	rep, err := readReport(reports[0])
	if err != nil {
		return err
	}
	return writeTo(*outFile, stdout, func(w io.Writer) error { return render(w, rep) })
}
