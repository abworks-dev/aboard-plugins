package main

import (
	"context"
	"os"

)

func main() {
	if err := servePlugin(context.Background(), os.Stdin, os.Stdout, handle); err != nil {
		os.Exit(1)
	}
}
