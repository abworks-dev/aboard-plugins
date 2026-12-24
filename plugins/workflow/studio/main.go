package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/plugins/workflow/studio/engine"
)

//go:embed manifest.json
var packageManifest []byte

func studioEngine() (sdk.Engine, error) {
	var identity struct {
		ID      string
		Version string
		Domains []struct{ ID, Contract string }
	}
	if err := json.Unmarshal(packageManifest, &identity); err != nil {
		return sdk.Engine{}, err
	}
	if len(identity.Domains) != 1 || identity.Domains[0].ID != "workflow.studio" || identity.Domains[0].Contract != "aboard.workflow-studio/1" {
		return sdk.Engine{}, errors.New("invalid Studio domain declaration")
	}
	engine := eino.Plugin()
	engine.Manifest.Package.ID = identity.ID
	engine.Manifest.Package.Version = identity.Version
	engine.Manifest.Provider = identity.Domains[0].ID
	return engine, engine.Manifest.Validate()
}

func run(args []string) error {
	engine, err := studioEngine()
	if err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "--manifest" {
		return json.NewEncoder(os.Stdout).Encode(engine.Manifest)
	}
	if len(args) != 0 {
		return process.ErrProtocol
	}
	return process.ServeEngine(context.Background(), os.Stdin, os.Stdout, engine)
}

func main() {
	if run(os.Args[1:]) != nil {
		os.Exit(1)
	}
}
