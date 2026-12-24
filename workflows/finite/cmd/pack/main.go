package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/workflows/finite"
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
	m := finite.Plugin().Manifest
	data, err := process.PackEngine(m, image)
	must(err)
	desc, got, err := process.UnpackEngine(data)
	must(err)
	if !reflect.DeepEqual(m, desc.Manifest) || !bytes.Equal(got, image) {
		panic("invalid package")
	}
	must(os.Mkdir(os.Args[2], 0700))
	name := m.Package.ID + "-" + m.Package.Version + "-" + m.Platform + ".zip"
	path := filepath.Join(os.Args[2], name)
	must(os.WriteFile(path, data, 0600))
	must(os.WriteFile(path+".sha256", []byte(process.SHA(data)+"  "+name+"\n"), 0600))
}
