package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/workflows/finite"
)

func main() {
	if process.ServeEngine(context.Background(), os.Stdin, os.Stdout, finite.Plugin()) != nil {
		os.Exit(1)
	}
}
