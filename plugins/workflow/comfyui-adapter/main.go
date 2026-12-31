package main

import (
	"context"
	"fmt"
	"os"

	wp "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "comfyui-adapter does not accept CLI arguments")
		os.Exit(2)
	}
	if err := wp.ServeStdio(context.Background(), newProvider()); err != nil {
		fmt.Fprintln(os.Stderr, "comfyui-adapter worker failed")
		os.Exit(1)
	}
}
