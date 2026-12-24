// Trial runs one calculation from freshly built, trusted author source.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "expected a staged author manifest and worker")
		os.Exit(1)
	}
	if err := trial(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func trial(manifestPath, workerPath string) error {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	var manifest sdk.Manifest
	if sdk.DecodeStrict(data, &manifest) != nil || manifest.Validate() != nil || len(manifest.Actions) != 1 {
		return errors.New("invalid author manifest")
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, sdk.MaxWireFrameBytes+1))
	if err != nil {
		return err
	}
	action := manifest.Actions[0]
	if action.Scope != sdk.ScopeWorkspace || len(input) > sdk.MaxWireFrameBytes || action.Input.Check(input) != nil {
		return errors.New("invalid author trial input")
	}
	var operation [16]byte
	if _, err := rand.Read(operation[:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	worker := exec.CommandContext(ctx, workerPath)
	worker.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "GOMAXPROCS=1"}
	stdin, err := worker.StdinPipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	stdout, err := worker.StdoutPipe()
	if err != nil {
		return err
	}
	defer stdout.Close()
	if err := worker.Start(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() {
		_ = stdin.Close()
		_ = stdout.Close()
	})
	defer stop()
	output, exchangeErr := sdk.Exchange(ctx, stdout, stdin, action, hex.EncodeToString(operation[:]), input)
	_ = stdin.Close()
	if exchangeErr != nil {
		cancel()
		_ = worker.Wait()
		return exchangeErr
	}
	if extra, err := io.ReadAll(io.LimitReader(stdout, 1)); err != nil || len(extra) != 0 {
		cancel()
		_ = worker.Wait()
		return errors.New("worker did not end its output after the reply")
	}
	if err := worker.Wait(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(output))
	return err
}
