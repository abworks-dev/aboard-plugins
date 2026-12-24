package main

import (
	"fmt"
	"os"
	"syscall"
)

func init() {
	// The SDK closes stdin to stop and join its frame reader before sending end.
	// A blocking descriptor inherited from an exec pipe cannot guarantee that on Linux.
	fd, err := syscall.Dup(int(os.Stdin.Fd()))
	if err == nil {
		syscall.CloseOnExec(fd)
		err = syscall.SetNonblock(fd, true)
		if err == nil {
			original := os.Stdin
			os.Stdin = os.NewFile(uintptr(fd), original.Name())
			_ = original.Close()
			return
		}
		_ = syscall.Close(fd)
	}
	fmt.Fprintln(os.Stderr, "Workflow worker could not prepare its input stream")
	os.Exit(1)
}
