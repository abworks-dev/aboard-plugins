package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"

	"github.com/abworks-dev/aboard-host/pluginsdk/studio"
	eino "github.com/abworks-dev/aboard-plugins/plugins/workflow/studio/engine"
)

//go:embed manifest.json
var packageManifest []byte

type studioIdentity struct {
	ID      string
	Version string
}

func readStudioIdentity() (studioIdentity, error) {
	var raw struct {
		ID      string
		Version string
		Domains []struct{ ID, Contract string }
	}
	if err := json.Unmarshal(packageManifest, &raw); err != nil {
		return studioIdentity{}, err
	}
	if raw.ID == "" || raw.Version == "" || len(raw.Domains) != 1 ||
		raw.Domains[0].ID != studio.Provider || raw.Domains[0].Contract != studio.Contract {
		return studioIdentity{}, errors.New("invalid Studio domain declaration")
	}
	return studioIdentity{ID: raw.ID, Version: raw.Version}, nil
}

func run(args []string) error {
	if len(args) != 0 {
		return studio.ErrProtocol
	}
	identity, err := readStudioIdentity()
	if err != nil {
		return err
	}
	return studio.Serve(context.Background(), os.Stdin, os.Stdout, identity.ID, identity.Version, eino.Run)
}

func main() {
	if run(os.Args[1:]) != nil {
		os.Exit(1)
	}
}
