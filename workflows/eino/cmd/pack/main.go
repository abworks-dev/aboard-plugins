package main

import (
	"bytes"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/workflows/eino"
	"os"
	"path/filepath"
	"reflect"
)

func must(e error) {
	if e != nil {
		panic(e)
	}
}
func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	image, e := os.ReadFile(os.Args[1])
	must(e)
	m := eino.Plugin().Manifest
	data, e := process.PackEngine(m, image)
	must(e)
	d, got, e := process.UnpackEngine(data)
	must(e)
	if !reflect.DeepEqual(d.Manifest, m) || !bytes.Equal(image, got) {
		panic("package drift")
	}
	must(os.Mkdir(os.Args[2], 0700))
	name := m.Package.ID + "-" + m.Package.Version + "-" + m.Platform + ".zip"
	path := filepath.Join(os.Args[2], name)
	must(os.WriteFile(path, data, 0600))
	must(os.WriteFile(path+".sha256", []byte(process.SHA(data)+"  "+name+"\n"), 0600))
}
