package main

import (
	"context"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/workflows/eino"
	"os"
)

func main() {
	if process.ServeEngine(context.Background(), os.Stdin, os.Stdout, eino.Plugin()) != nil {
		os.Exit(1)
	}
}
