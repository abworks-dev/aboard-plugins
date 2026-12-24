// Command worker runs one Workflow RuntimeFrame invocation.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/workflow/worker"
	"github.com/abworks-dev/aboard-plugins/plugins/workflow/eino-engine/engine"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "Workflow worker does not accept arguments")
		os.Exit(2)
	}
	if err := worker.Serve(context.Background(), os.Stdin, os.Stdout, engine.Invoke); err != nil {
		fmt.Fprintln(os.Stderr, "Workflow worker ended without confirmed invocation")
		os.Exit(1)
	}
}
