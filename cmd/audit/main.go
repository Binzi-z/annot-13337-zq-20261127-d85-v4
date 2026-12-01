// Command audit is the offline emergency-credit ledger checker. It reads a
// synthetic JSON ledger from a file (or stdin with "-"), audits it with the
// standard-library-only ledger package, and prints a JSON report.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"example.invalid/local-fixture/internal/ledger"
)

func main() {
	path := flag.String("file", "-", "path to the synthetic ledger JSON (use - for stdin)")
	engine := flag.String("engine", "", "force an engine: enumerator | maxflow (default: automatic)")
	maxSolutions := flag.Int("max-solutions", 64, "distinct decompositions materialized by the enumerator")
	stateCap := flag.Int("state-cap", 200000, "enumerator state budget before flow fallback")
	pretty := flag.Bool("pretty", true, "indent the JSON report")
	flag.Parse()

	var raw []byte
	var err error
	if *path == "-" {
		raw, err = readAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(*path)
	}
	if err != nil {
		fatal(err)
	}
	var l ledger.Ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		fatal(err)
	}
	opts := ledger.DefaultSolveOptions()
	opts.ForceEngine = *engine
	opts.MaxSolutions = *maxSolutions
	opts.EnumStateCap = *stateCap
	rep, err := ledger.Solve(&l, opts)
	if err != nil {
		fatal(err)
	}
	var out []byte
	if *pretty {
		out, err = json.MarshalIndent(rep, "", "  ")
	} else {
		out, err = json.Marshal(rep)
	}
	if err != nil {
		fatal(err)
	}
	fmt.Println(string(out))
	if !rep.Feasible {
		os.Exit(2)
	}
}

func readAll(f *os.File) ([]byte, error) {
	return io.ReadAll(f)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "audit:", err)
	os.Exit(1)
}
