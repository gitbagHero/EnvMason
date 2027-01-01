//go:build unix

package frontendinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/adapter/nvm"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

func createMergeFixture(t *testing.T, loc BootstrapLocation, target, tools bool) string {
	t.Helper()
	dir := nvm.Locate(loc.NVMDir, loc.XDGConfigHome, loc.Home)
	writeFixture(t, filepath.Join(dir, "nvm.sh"), "private inert script")
	writeFixture(t, filepath.Join(dir, "alias", "default"), "v20.19.0\n")
	writeNodeFixture(t, dir, "v20.19.0", false)
	if target {
		writeNodeFixture(t, dir, "v26.15.1", tools)
	}
	return dir
}

func discoverMerge(t *testing.T, input RuntimeInput, loc BootstrapLocation, active string) nodejs.Result {
	t.Helper()
	bin := filepath.Join(nvm.Locate(loc.NVMDir, loc.XDGConfigHome, loc.Home), "versions", "node", active, "bin")
	got, err := nodejs.Discover(context.Background(), nodejs.Request{Home: loc.Home, NVMDirectory: loc.NVMDir, XDGConfigHome: loc.XDGConfigHome,
		WorkingDirectory: loc.Home, PathDirectories: []string{bin}, NVMBin: bin, CollectedAt: input.ObservedAt, ProcessArchitecture: input.Target.Architecture})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func previewMergeFixture(t *testing.T, i RuntimeInput, loc BootstrapLocation, tools versiondata.ToolSnapshot, files [][]byte, first func()) (Preview, int, error) {
	t.Helper()
	return previewFixture(t, i, loc, tools, files, first, bootstrapFiles(), func(context.Context, BootstrapFile) error { t.Fatal("unexpected NVM request"); return nil })
}

func previewFixture(t *testing.T, i RuntimeInput, loc BootstrapLocation, tools versiondata.ToolSnapshot, files [][]byte, first func(), pins []BootstrapFile, check func(context.Context, BootstrapFile) error) (Preview, int, error) {
	t.Helper()
	requests, archives := 0, 0
	client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 && first != nil {
			first()
		}
		if req.URL.Host == "nodejs.org" {
			return nodeFileResponse(req), nil
		}
		if archives >= len(files) {
			t.Fatal("unexpected package request")
		}
		data := files[archives]
		archives++
		return &http.Response{StatusCode: 200, ContentLength: int64(len(data)), Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	value, err := preparePreview(context.Background(), i, tools, loc, client, func() time.Time { return i.ObservedAt }, pins, check)
	return value, requests, err
}

func TestExistingNVMMerge(t *testing.T) {
	for _, tc := range []struct {
		name              string
		target, tools     bool
		actions, requests int
	}{
		{"add Node", false, false, 3, 5}, {"only tools", true, false, 2, 3}, {"satisfied", true, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i, tools, files := toolFixture(t)
			loc := BootstrapLocation{Home: testHome(t)}
			if tc.name == "only tools" {
				loc.NVMDir = filepath.Join(loc.Home, "private", "nvm")
			}
			if tc.name == "satisfied" {
				loc.XDGConfigHome = filepath.Join(loc.Home, ".config")
			}
			createMergeFixture(t, loc, tc.target, tc.tools)
			i.Discovery = discoverMerge(t, i, loc, "v20.19.0")
			before, _ := json.Marshal(i.Discovery)
			value, calls, err := previewMergeFixture(t, i, loc, tools, files, nil)
			if err != nil {
				t.Fatal(err)
			}
			proof := value.Node.Merge
			if proof == nil || proof.ScriptDigest != digest([]byte("private inert script")) || proof.AliasDigest != digest([]byte("v20.19.0\n")) || proof.StateDigest == "" ||
				calls != tc.requests || value.ActionCount != tc.actions || value.Confirmable || value.Executable || value.Node.BootstrapRequired || len(value.Runtime.Bootstrap.Actions) != 0 || value.Node.DefaultImpact != DefaultUnchanged || value.Packages.RuntimePlanID != value.Node.ID ||
				len(value.Runtime.Retain) == 0 || !value.Runtime.Retain[0].Active || !value.Runtime.Retain[0].Default || value.Runtime.Retain[0].Version != "20.19.0" {
				t.Fatal("wrong merge evidence or action count")
			}
			if !tc.target && (len(value.Node.Actions) != 1 || value.Node.Actions[0].Risk != plan.RiskR2) || tc.target && len(value.Node.Actions) != 0 {
				t.Fatal("unexpected runtime action")
			}
			after, _ := json.Marshal(i.Discovery)
			data, _ := json.Marshal(value)
			if !bytes.Equal(before, after) || bytes.Contains(data, []byte(loc.Home)) || bytes.Contains(data, []byte("private")) {
				t.Fatal("changed input or leaked private data")
			}
			fresh := i
			fresh.ObservedAt = i.ObservedAt.Add(time.Minute)
			fresh.Discovery = discoverMerge(t, fresh, loc, "v20.19.0")
			slices.Reverse(fresh.Discovery.Nodes)
			slices.Reverse(fresh.Discovery.PackageManagers)
			now := func() time.Time { return fresh.ObservedAt }
			if err := recheckMerge(context.Background(), fresh, tools, loc, value, value.ID, now); err != nil {
				t.Fatal(err)
			}
			again, _, err := previewMergeFixture(t, i, loc, tools, files, nil)
			if err != nil || !reflect.DeepEqual(value, again) {
				t.Fatalf("unstable merge: %v", err)
			}
		})
	}
}

func TestMergeRejectsOccupiedOrUntrustedPaths(t *testing.T) {
	for _, mode := range []string{"missing", "foreign home", "alias", "script link", "unsafe mode", "versions link", "extra", "missing node", "bin link", "package", "platform package", "native scope link", "missing tool", "wrong version", "wrong owner", "floating", "readonly bin", "native placeholder", "noncanonical root"} {
		t.Run(mode, func(t *testing.T) {
			i, tools, files := toolFixture(t)
			loc := BootstrapLocation{Home: testHome(t)}
			dir := createMergeFixture(t, loc, true, false)
			i.Discovery = discoverMerge(t, i, loc, "v20.19.0")
			versions := filepath.Join(dir, "versions", "node")
			root := filepath.Join(versions, "v26.15.1")
			modules := filepath.Join(root, "lib", "node_modules")
			var err error
			switch mode {
			case "missing":
				loc.Home = testHome(t)
			case "foreign home":
				loc.NVMDir = dir
				loc.Home = testHome(t)
			case "alias":
				writeFixture(t, filepath.Join(dir, "alias", "default"), "v26.15.1\n")
			case "script link", "versions link":
				name := filepath.Join(dir, "nvm.sh")
				if mode == "versions link" {
					name = versions
				}
				saved := filepath.Join(loc.Home, "private")
				if err = os.Rename(name, saved); err == nil {
					err = os.Symlink(saved, name)
				}
			case "unsafe mode":
				err = os.Chmod(dir, 0777)
			case "extra":
				err = os.Mkdir(filepath.Join(versions, "v27.0.0"), 0700)
			case "missing node":
				err = os.Remove(filepath.Join(root, "bin", "node"))
			case "bin link":
				err = os.Symlink("missing", filepath.Join(root, "bin", "pnpm"))
			case "package":
				err = os.Mkdir(filepath.Join(modules, "corepack"), 0700)
			case "platform package":
				err = os.MkdirAll(filepath.Join(modules, "@pnpm", "exe.darwin-arm64"), 0700)
			case "native scope link":
				err = os.Symlink(loc.Home, filepath.Join(modules, "@pnpm"))
			case "missing tool":
				err = os.Remove(filepath.Join(root, "bin", "npm"))
			case "wrong version":
				writeFixture(t, filepath.Join(modules, "npm", "package.json"), `{"name":"npm","version":"11.0.0"}`)
			case "wrong owner":
				i.Discovery.PackageManagers[0].NodeInstallationID = "private"
			case "readonly bin":
				bin := filepath.Join(root, "bin")
				err = os.Chmod(bin, 0500)
				t.Cleanup(func() { os.Chmod(bin, 0700) })
			case "native placeholder":
				pkg := filepath.Join(modules, "pnpm")
				writeFixture(t, filepath.Join(pkg, "package.json"), `{"name":"pnpm","version":"12.31.0"}`)
				writeFixture(t, filepath.Join(pkg, "pnpm"), "placeholder")
				err = os.Symlink(filepath.Join(pkg, "pnpm"), filepath.Join(root, "bin", "pnpm"))
				i.Discovery = discoverMerge(t, i, loc, "v20.19.0")
			case "noncanonical root":
				loc.NVMDir = loc.Home + "/private/../.nvm"
			case "floating":
				i.Discovery.NVM.DefaultAlias = "20"
				writeFixture(t, filepath.Join(dir, "alias", "default"), "20\n")
			}
			if err != nil {
				t.Fatal(err)
			}
			got, calls, err := previewMergeFixture(t, i, loc, tools, files, nil)
			if err == nil || strings.Contains(err.Error(), loc.Home) || strings.Contains(err.Error(), "private") || calls != 0 || !reflect.DeepEqual(got, Preview{}) {
				t.Fatalf("unsafe merge: %v calls=%d", err, calls)
			}
		})
	}
}

func TestMergeDriftDuringDownloads(t *testing.T) {
	for _, mode := range []string{"script", "alias", "replace node", "retained package", "target appeared", "alias link", "missing tool"} {
		t.Run(mode, func(t *testing.T) {
			i, tools, files := toolFixture(t)
			loc := BootstrapLocation{Home: testHome(t)}
			dir := createMergeFixture(t, loc, false, false)
			i.Discovery = discoverMerge(t, i, loc, "v20.19.0")
			got, calls, err := previewMergeFixture(t, i, loc, tools, files, func() {
				var err error
				root := filepath.Join(dir, "versions", "node", "v20.19.0")
				switch mode {
				case "script":
					writeFixture(t, filepath.Join(dir, "nvm.sh"), "changed")
				case "alias":
					writeFixture(t, filepath.Join(dir, "alias", "default"), "20.19.0\n")
				case "replace node":
					name := filepath.Join(root, "bin", "node")
					if err = os.Rename(name, filepath.Join(loc.Home, "saved")); err == nil {
						writeFixture(t, name, "fixture")
					}
				case "retained package":
					writeFixture(t, filepath.Join(root, "lib", "node_modules", "npm", "package.json"), `{"name":"npm","version":"11.21.3","extra":true}`)
				case "target appeared":
					err = os.Mkdir(filepath.Join(dir, "versions", "node", "v26.15.1"), 0700)
				case "alias link":
					file := filepath.Join(dir, "alias", "default")
					saved := filepath.Join(loc.Home, "saved")
					if err = os.Rename(file, saved); err == nil {
						err = os.Symlink(saved, file)
					}
				case "missing tool":
					err = os.Remove(filepath.Join(root, "bin", "npm"))
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			if err == nil || calls == 0 || !reflect.DeepEqual(got, Preview{}) {
				t.Fatalf("unnoticed change: %v calls=%d", err, calls)
			}
		})
	}
}

func TestMergeRecheck(t *testing.T) {
	i, tools, files := toolFixture(t)
	loc := BootstrapLocation{Home: testHome(t)}
	dir := createMergeFixture(t, loc, true, false)
	i.Discovery = discoverMerge(t, i, loc, "v20.19.0")
	value, _, err := previewMergeFixture(t, i, loc, tools, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"old", "future", "expired", "expires during check", "cancel", "tamper", "other ID", "changed profile", "changed sources", "active", "stale disk"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fresh := i
			fresh.ObservedAt = i.ObservedAt.Add(time.Minute)
			fresh.Discovery = discoverMerge(t, fresh, loc, "v20.19.0")
			at := fresh.ObservedAt
			id := value.ID
			checked := value
			snap := tools
			switch mode {
			case "old":
				fresh.ObservedAt = i.ObservedAt
			case "future":
				fresh.ObservedAt = at.Add(time.Second)
			case "expired":
				at = value.Node.ExpiresAt
			case "cancel":
				cancel()
			case "tamper":
				checked.Packages.Confirmable = true
			case "other ID":
				id = value.Node.ID
			case "changed profile":
				fresh.Profile = runtimeInput().Profile
			case "changed sources":
				snap.PNPM.Body = append(bytes.Clone(snap.PNPM.Body), ' ')
			case "active":
				fresh.Discovery = discoverMerge(t, fresh, loc, "v26.15.1")
			case "stale disk":
				writeFixture(t, filepath.Join(dir, "nvm.sh"), "private replacement")
			}
			now := func() time.Time {
				result := at
				if mode == "expires during check" {
					at = value.Node.ExpiresAt
				}
				return result
			}
			err := recheckMerge(ctx, fresh, snap, loc, checked, id, now)
			if err == nil || strings.Contains(err.Error(), loc.Home) || mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected recheck: %v", err)
			}
		})
	}
}
