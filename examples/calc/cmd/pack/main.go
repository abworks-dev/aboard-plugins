package main

import (
	"fmt"
	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	"github.com/abworks-dev/aboard-plugins/examples/calc"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	image, e := os.ReadFile(os.Args[1])
	if e != nil {
		panic(e)
	}
	m := calc.Plugin().Manifest
	data, e := process.PackCompute(m, image)
	if e != nil {
		panic(e)
	}
	if _, _, e = process.UnpackCompute(data); e != nil {
		panic(e)
	}
	if e = os.Mkdir(os.Args[2], 0700); e != nil {
		panic(e)
	}
	name := fmt.Sprintf("%s-%s-%s.zip", m.Package.ID, m.Package.Version, m.Platform)
	path := filepath.Join(os.Args[2], name)
	if e = os.WriteFile(path, data, 0600); e != nil {
		panic(e)
	}
	if e = os.WriteFile(path+".sha256", []byte(process.SHA(data)+"  "+name+"\n"), 0600); e != nil {
		panic(e)
	}
}
