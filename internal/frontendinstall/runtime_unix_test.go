//go:build unix

package frontendinstall

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
)

// Exercise I06's redaction, bin-link resolution and ownership IDs together.
// Versions come from directory names and metadata, no runnable script is used.
func TestRuntimeFromDiscovery(t *testing.T) {
	i := runtimeInput()
	home := testHome(t)
	write := func(name, contents string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	nvm := filepath.Join(home, ".nvm")
	write(filepath.Join(nvm, "alias", "default"), "v20.19.0\n")
	var active string
	for _, v := range []string{"v20.19.0", "v26.15.1"} {
		root := filepath.Join(nvm, "versions", "node", v)
		bin := filepath.Join(root, "bin")
		if active == "" {
			active = bin
		}
		write(filepath.Join(bin, "node"), "fixture")
		npm := filepath.Join(root, "lib", "node_modules", "npm")
		write(filepath.Join(npm, "package.json"), `{"name":"npm","version":"11.21.3"}`)
		cli := filepath.Join(npm, "bin", "npm-cli.js")
		write(cli, "fixture")
		if err := os.Symlink(cli, filepath.Join(bin, "npm")); err != nil {
			t.Fatal(err)
		}
	}
	result, err := nodejs.Discover(context.Background(), nodejs.Request{
		Home: home, WorkingDirectory: home, PathDirectories: []string{active}, NVMBin: active,
		CollectedAt: i.ObservedAt, ProcessArchitecture: i.Target.Architecture,
	})
	if err != nil {
		t.Fatal(err)
	}
	i.Discovery = result
	review := mustRuntime(t, i)
	if len(review.Retain) != 2 || !review.Retain[0].Default || !review.Retain[0].Active || review.Lock.Summary.Satisfied != 2 {
		t.Fatal("wrong target after discovery")
	}
}
