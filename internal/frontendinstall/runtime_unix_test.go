//go:build unix

package frontendinstall

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
)

func writeFixture(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), 0700); err != nil {
		t.Fatal(err)
	}
}

// Exercise I06's redaction, bin-link resolution and ownership IDs together.
// Versions come from directory names and metadata, no runnable script is used.
func TestRuntimeFromDiscovery(t *testing.T) {
	i := runtimeInput()
	home := testHome(t)
	nvm := filepath.Join(home, ".nvm")
	writeFixture(t, filepath.Join(nvm, "alias", "default"), "v20.19.0\n")
	var active string
	for _, v := range []string{"v20.19.0", "v26.15.1"} {
		root := filepath.Join(nvm, "versions", "node", v)
		bin := filepath.Join(root, "bin")
		if active == "" {
			active = bin
		}
		writeFixture(t, filepath.Join(bin, "node"), "fixture")
		npm := filepath.Join(root, "lib", "node_modules", "npm")
		writeFixture(t, filepath.Join(npm, "package.json"), `{"name":"npm","version":"11.21.3"}`)
		cli := filepath.Join(npm, "bin", "npm-cli.js")
		writeFixture(t, cli, "fixture")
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

// PATH is varied per request. The test never loads a profile or launches
// a shell, and all executable fixtures are inert text.
func TestReconcileIndependentDiscoveries(t *testing.T) {
	i, tools := selectedTools(true, true)
	home := testHome(t)
	at := i.ObservedAt
	discover := func(path, nvmBin string) nodejs.Result {
		result, err := nodejs.Discover(context.Background(), nodejs.Request{
			Home: home, WorkingDirectory: home, PathDirectories: []string{path}, NVMBin: nvmBin,
			CollectedAt: at, ProcessArchitecture: i.Target.Architecture,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	i.Discovery = discover(home, "")
	before := mustTools(t, i, tools)
	nvm := filepath.Join(home, ".nvm")
	writeFixture(t, filepath.Join(nvm, "alias", "default"), "v26.15.1\n")
	bin := writeNodeFixture(t, nvm, "v26.15.1", true)
	at = at.Add(time.Minute)
	original := discover(home, "")
	fresh := discover(bin, bin)
	if len(fresh.Nodes) != 1 || !fresh.NVM.Loaded || len(fresh.PackageManagers) != 3 {
		t.Fatal("unexpected simulated PATH observation")
	}
	post := PostFacts{ObservedAt: at, Discovery: original, NewShellNode: fresh.Nodes[0]}
	got, err := Reconcile(i, tools, before, post, at)
	if err != nil || got.Lock.Summary.Satisfied != 4 || got.SecondPlan != "zero_actions" || len(got.Changes) != 4 {
		t.Fatalf("incomplete discovery: %v", err)
	}
}

func writeNodeFixture(t *testing.T, nvm, version string, tools bool) string {
	t.Helper()
	root := filepath.Join(nvm, "versions", "node", version)
	bin := filepath.Join(root, "bin")
	writeFixture(t, filepath.Join(bin, "node"), "fixture")
	for _, pkg := range []struct{ command, name, version, entry string }{
		{"npm", "npm", "11.21.3", "bin/npm-cli.js"},
		{"corepack", "corepack", "0.37.0", "dist/corepack.js"},
		{"pnpm", "@pnpm/exe.darwin-arm64", "12.31.0", "pnpm"},
	} {
		if pkg.command != "npm" && !tools {
			continue
		}
		dir := filepath.Join(root, "lib", "node_modules", pkg.name)
		writeFixture(t, filepath.Join(dir, "package.json"), `{"name":"`+pkg.name+`","version":"`+pkg.version+`"}`)
		entry := filepath.Join(dir, pkg.entry)
		writeFixture(t, entry, "fixture")
		if err := os.Symlink(entry, filepath.Join(bin, pkg.command)); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}
