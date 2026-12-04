// Command gen writes error_codes.go from spec/error-catalog.json.
//
// Run from the module root (go/):
//
//	go generate ./...                 (runs: go run ./internal/gen)
//	go run ./internal/gen -check      (exit 1 when error_codes.go is out of date)
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"

	"github.com/shop2topup/sdk-go/internal/errgen"
)

func main() {
	catalog := flag.String("catalog", "", "path of spec/error-catalog.json (default: spec/ next to the module, else ../spec/)")
	out := flag.String("out", "error_codes.go", "file to write")
	check := flag.Bool("check", false, "only check that the file is up to date")
	flag.Parse()
	if *catalog == "" {
		// spec/ sits next to the module in the public sdk-go repo, one level up in the source repo.
		*catalog = "../spec/error-catalog.json"
		if _, err := os.Stat("spec/error-catalog.json"); err == nil {
			*catalog = "spec/error-catalog.json"
		}
	}

	in, err := os.ReadFile(*catalog)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
	src, err := errgen.Generate(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
	if *check {
		cur, err := os.ReadFile(*out)
		if err != nil || !bytes.Equal(cur, src) {
			fmt.Fprintln(os.Stderr, *out+" is out of date: run go generate ./...")
			os.Exit(1)
		}
		fmt.Println(*out + " is up to date")
		return
	}
	if err := os.WriteFile(*out, src, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
	fmt.Println("wrote " + *out)
}
