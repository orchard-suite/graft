// Command graft-runner speaks the host contract for one person on the
// computer it is started on (ORC-0077). It is the runner alone, small
// enough to install on a person's own machine.
package main

import (
	"fmt"
	"os"

	"github.com/orchard-suite/graft/internal/host"
)

// version is set by the linker (Makefile).
var version = "dev"

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println(version)
		return
	}
	if err := host.Run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
