// Command emma is the emma CLI v3, for the new-architecture customer API.
package main

import (
	"os"

	"github.com/emma-community/emma-cli-v3/internal/cli"
)

func main() { os.Exit(cli.Main()) }
