package main

import (
	"context"
	"fmt"
	"os"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

var handlers = map[string]sdk.Handler{
	"workflow.n8n.check-publication": handleCheckPublication,
	"workflow.n8n.dispatch-order":    handleDispatchOrder,
	"workflow.n8n.lookup-order":      handleLookupOrder,
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	if err := sdk.Serve(context.Background(), os.Stdin, os.Stdout, handlers); err != nil {
		fmt.Fprintln(os.Stderr, "n8n workflow adapter worker failed")
		os.Exit(1)
	}
}
