package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"os"
	"path/filepath"
	"reflect"

	"github.com/abworks-dev/aboard-host/pluginsdk/process"
	wiki "github.com/abworks-dev/aboard-plugins/knowledge/sag-wiki"
)

//go:embed frontend.json
var resource []byte

func main() {
	if len(os.Args) != 3 {
		panic("pack <worker.exe> <new-directory>")
	}
	image, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	m := wiki.Plugin().Manifest
	var f sdk.Frontend
	if json.Unmarshal(resource, &f) != nil {
		panic("invalid frontend")
	}
	canonical, err := json.Marshal(f)
	if err != nil || !bytes.Equal(bytes.TrimSpace(resource), canonical) {
		panic("noncanonical frontend")
	}
	m.Contributions, err = f.Contributions()
	if err != nil {
		panic(err)
	}
	data, err := process.Pack(m, image)
	if err != nil {
		panic(err)
	}
	d, got, err := process.Unpack(data)
	if err != nil || !bytes.Equal(got, image) || !reflect.DeepEqual(m, d.Manifest) || d.SDK != process.FrontendVersion {
		panic("invalid knowledge package")
	}
	if err := os.Mkdir(os.Args[2], 0700); err != nil {
		panic(err)
	}
	name := fmt.Sprintf("%s-%s-%s.zip", m.Package.ID, m.Package.Version, m.Platform)
	path := filepath.Join(os.Args[2], name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path+".sha256", []byte(process.SHA(data)+"  "+name+"\n"), 0600); err != nil {
		panic(err)
	}
	fmt.Println("archive", name, process.SHA(data), "image", d.ImageDigest, "source", m.Package.Digest)
}
