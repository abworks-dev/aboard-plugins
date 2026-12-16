package main

import (
	"context"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	glossary "github.com/abworks-dev/aboard-plugins/versions/glossary-model"
)

func main() {
	if len(os.Args) != 1 || process.Serve(context.Background(), os.Stdin, os.Stdout, glossary.Plugin()) != nil {
		os.Exit(1)
	}
}
