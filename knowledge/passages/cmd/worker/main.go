package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/knowledge/passages"
)

func main() {
	if len(os.Args) != 1 || process.Serve(context.Background(), os.Stdin, os.Stdout, passages.Plugin()) != nil {
		os.Exit(1)
	}
}
