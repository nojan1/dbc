// Command dbc queries databases through named connections kept open by a
// background daemon.
package main

import (
	"os"

	"dbc/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(cli.Execute(version))
}
