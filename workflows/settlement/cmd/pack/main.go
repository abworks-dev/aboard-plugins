package main

import (
	"bytes"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/workflows/settlement"
	"os"
	"path/filepath"
	"reflect"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	image, err := os.ReadFile(os.Args[1])
	must(err)
	m := settlement.Plugin().Manifest
	archive, err := process.PackCompute(m, image)
	must(err)
	d, recovered, err := process.UnpackCompute(archive)
	must(err)
	if !reflect.DeepEqual(m, d.Manifest) || !bytes.Equal(image, recovered) || d.SDK != process.WorkflowVersion {
		panic("workflow identity changed")
	}
	must(os.Mkdir(os.Args[2], 0700))
	name := m.Package.ID + "-" + m.Package.Version + "-" + m.Platform + ".zip"
	path := filepath.Join(os.Args[2], name)
	must(os.WriteFile(path, archive, 0600))
	must(os.WriteFile(path+".sha256", []byte(process.SHA(archive)+"  "+name+"\n"), 0600))
}
