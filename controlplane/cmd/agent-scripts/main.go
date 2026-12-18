// Command agent-scripts exports release assets alongside the packaged Panel.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
)

func main() {
	dir := flag.String("artifacts", "dist/agent-assets", "directory containing Agent packages and manifest")
	out := flag.String("output", "dist/agent-scripts", "output directory for GitHub Release assets")
	version := flag.String("version", "", "exact release tag")
	commit := flag.String("commit", "", "source revision")
	flag.Parse()
	scripts, err := agentinstall.ReleaseScripts(*dir, *version, *commit)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*out, 0755); err != nil {
		log.Fatal(err)
	}
	for name, data := range scripts {
		if err := os.WriteFile(filepath.Join(*out, name), data, 0644); err != nil {
			log.Fatal(err)
		}
	}
}
