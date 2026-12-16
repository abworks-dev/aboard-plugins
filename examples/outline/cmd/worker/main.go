package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/examples/outline"
)

func main() {
	if len(os.Args) != 1 || process.Serve(context.Background(), os.Stdin, os.Stdout, outline.Plugin()) != nil {
		os.Exit(1)
	}
}
