package main

import (
	"context"
	"os"

)

func main() {
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if err := servePlugin(context.Background(), os.Stdin, os.Stdout, handle); err != nil {
		os.Exit(1)
	}
}
