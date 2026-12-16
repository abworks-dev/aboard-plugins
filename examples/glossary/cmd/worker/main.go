package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/examples/glossary"
)

func main() {
	if len(os.Args) != 1 || process.Serve(context.Background(), os.Stdin, os.Stdout, glossary.Plugin()) != nil {
		os.Exit(1)
	}
}
