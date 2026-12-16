package main

import (
	"context"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/agents/support"
	"os"
)

func main() {
	if process.ServeAgent(context.Background(), os.Stdin, os.Stdout, support.Plugin()) != nil {
		os.Exit(1)
	}
}
