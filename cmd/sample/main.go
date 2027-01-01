// Command sample writes made-up releases to try the server with. No code in them is real.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/openfmr/openfmr-terminology/internal/sample"
)

func main() {
	concepts := flag.Int("concepts", 50_000, "how many made-up concepts the two SNOMED CT releases have")
	flag.Parse()
	if flag.NArg() != 1 || *concepts < 100 {
		fmt.Fprintln(os.Stderr, "Usage: sample [-concepts N] FOLDER")
		os.Exit(2)
	}
	dir := flag.Arg(0)
	err := sample.Small(dir)
	if err == nil {
		err = sample.SNOMED{Concepts: *concepts, Date: "20260101", Circle: true, Maps: true, Rules: true}.Write(filepath.Join(dir, "snomed-20260101"))
	}
	if err == nil {
		err = sample.SNOMED{Concepts: *concepts, Extra: 10, Date: "20260701", Maps: true, Rules: true}.Write(filepath.Join(dir, "snomed-20260701"))
	}
	if err == nil {
		err = sample.Extension{Date: "20260301", Needs: "20260101"}.Write(filepath.Join(dir, "snomed-20260101"), filepath.Join(dir, "snomed-extension-20260301"))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
