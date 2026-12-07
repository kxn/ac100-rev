// acconvert converts an original AC export offline. It never applies it.
package main

import (
	"flag"
	"fmt"
	"os"
	"uacgo/admin"
)

func main() {
	input := flag.String("input", "", "original config.bin")
	out := flag.String("output", "", "new, private output directory")
	iface := flag.String("interface", "", "target controller interface (empty: choose before running)")
	mode := flag.Int("target-mode", -1, "explicit target mode; -1 requires preserving the source mode")
	flag.Parse()
	if *input == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	data, err := os.ReadFile(*input)
	if err != nil {
		fatal(err)
	}
	converted, err := admin.ConvertVendorBackup(data, *iface, *mode)
	if err != nil {
		fatal(err)
	}
	if err := converted.WriteDirectory(*out); err != nil {
		fatal(err)
	}
	fmt.Printf("Converted %d AP records, %d radios, %d services, %d client names; %d review warnings. Files: %s\n", len(converted.Config.APProfiles), len(converted.Config.Radios), len(converted.Config.Services), len(converted.Config.ClientLabels), len(converted.Report.Warnings), *out)
}
func fatal(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
