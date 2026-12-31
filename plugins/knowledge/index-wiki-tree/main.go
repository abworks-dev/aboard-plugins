package main

import (
	"context"
	"os"

	knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"
)

func main() {
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if err := knowledge.ServePlugin(context.Background(), os.Stdin, os.Stdout, handle); err != nil {
		os.Exit(1)
	}
}
