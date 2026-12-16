package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	wiki "github.com/abworks-dev/aboard-plugins/knowledge/sag-wiki"
)

func main() {
	if len(os.Args) != 1 || process.Serve(context.Background(), os.Stdin, os.Stdout, wiki.Plugin()) != nil {
		os.Exit(1)
	}
}
