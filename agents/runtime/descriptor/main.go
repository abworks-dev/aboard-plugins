// The Agent domain worker publishes the immutable runtime asset pin.
// Host owns admission, materialization and the Node process.
package main

import (
	_ "embed"
	"os"
)

//go:embed pin.json
var pin []byte

func main() {
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if _, err := os.Stdout.Write(pin); err != nil {
		os.Exit(1)
	}
}
