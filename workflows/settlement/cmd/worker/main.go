package main

import (
	"context"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/workflows/settlement"
	"os"
)

func main() {
	if process.ServeCompute(context.Background(), os.Stdin, os.Stdout, settlement.Plugin()) != nil {
		os.Exit(1)
	}
}
