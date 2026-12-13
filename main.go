// Command dbc queries databases through named connections kept open by a
// background daemon.
package main

import (
	"os"

	"github.com/nojan1/dbc/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(cli.Execute(version))
}
