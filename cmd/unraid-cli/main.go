package main

import (
	"github.com/lrvy/unraid-cli/internal/cli"
	"os"
)

var version = "v0.1.0"

func main() { os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr, version)) }
