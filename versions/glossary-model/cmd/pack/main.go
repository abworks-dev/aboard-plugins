package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	glossary "github.com/abworks-dev/aboard-plugins/versions/glossary-model"
)

func main() {
	if len(os.Args) != 3 {
		panic("pack <worker.exe> <new-directory>")
	}
	image, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	r := glossary.Plugin()
	if err = r.Validate(); err != nil {
		panic(err)
	}
	data, err := process.Pack(r.Manifest, image)
	if err != nil {
		panic(err)
	}
	d, check, err := process.Unpack(data)
	if err != nil || !bytes.Equal(check, image) || d.Manifest.Package != r.Manifest.Package {
		panic("archive mismatch")
	}
	if err = os.Mkdir(os.Args[2], 0700); err != nil {
		panic(err)
	}
	name := fmt.Sprintf("%s-%s-%s.zip", r.Manifest.Package.ID, r.Manifest.Package.Version, r.Manifest.Platform)
	path := filepath.Join(os.Args[2], name)
	if err = os.WriteFile(path, data, 0600); err != nil {
		panic(err)
	}
	if err = os.WriteFile(path+".sha256", []byte(process.SHA(data)+"  "+name+"\n"), 0600); err != nil {
		panic(err)
	}
	fmt.Println("archive", name, process.SHA(data), "image", d.ImageDigest, "source", d.Manifest.Package.Digest)
}
