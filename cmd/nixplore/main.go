// Command nixplore makes Nix configurations and packages: in the browser, on
// the command line and for AI agents.
package main

import (
	"os"

	"nixplore/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
