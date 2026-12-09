// Command gen writes reference.json (embedded, for the UI) and
// docs/arbiter.schema.json (JSON Schema, for editors) from the config
// package's structs and comments. Run through `go generate
// ./internal/configref`.
package main

import (
	"fmt"
	"os"

	"github.com/cnf/arbiter/internal/configref"
)

func main() {
	ref, err := configref.Build("../config")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	b, err := configref.Marshal(ref)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile("reference.json", b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	schema, err := configref.JSONSchema(ref)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(configref.SchemaPath, schema, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
