//go:build unix

package frontendinstall

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

func initialFixture(t *testing.T) (BootstrapLocation, []BootstrapFile) {
	t.Helper()
	loc := BootstrapLocation{Home: testHome(t)}
	dir := filepath.Join(loc.Home, ".nvm")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pins := bootstrapFiles()
	for i, pin := range pins {
		data := []byte("fixture-" + pin.Name)
		pins[i].Digest = digest(data)
		pins[i].Bytes = len(data)
		if err := os.WriteFile(filepath.Join(dir, pin.Name), data, bootstrapMode(pin.Name)); err != nil {
			t.Fatal(err)
		}
	}
	return loc, pins
}

func TestInitializedDirectory(t *testing.T) {
	for _, mode := range []string{"changed", "link", "hard link", "permission", "dir mode", "directory link", "case", "extra", "missing", "custom"} {
		t.Run(mode, func(t *testing.T) {
			loc, pins := initialFixture(t)
			dir := filepath.Join(loc.Home, ".nvm")
			file := filepath.Join(dir, "nvm.sh")
			if _, err := inspectInitialization(loc, pins); err != nil {
				t.Fatal(err)
			}
			if _, err := inspectInitialization(loc, bootstrapFiles()); err == nil {
				t.Fatal("accepted non-pinned fixture")
			}
			var err error
			switch mode {
			case "changed":
				err = os.WriteFile(file, []byte("fixture-nvm.xx"), 0600)
			case "link", "directory link":
				if mode == "directory link" {
					file = dir
				}
				saved := filepath.Join(loc.Home, "saved")
				if err = os.Rename(file, saved); err == nil {
					err = os.Symlink(saved, file)
				}
			case "hard link":
				err = os.Link(file, filepath.Join(loc.Home, "other"))
			case "permission":
				err = os.Chmod(file, 0644)
			case "dir mode":
				err = os.Chmod(dir, 0755)
			case "case":
				err = os.Rename(file, filepath.Join(dir, "NVM.sh"))
			case "extra":
				err = os.Mkdir(filepath.Join(dir, "alias"), 0700)
			case "missing":
				err = os.Remove(file)
			case "custom":
				loc.NVMDir = dir
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := inspectInitialization(loc, pins); err == nil || got != nil || strings.Contains(err.Error(), loc.Home) {
				t.Fatal("accepted unexpected directory")
			}
		})
	}
}

func TestInitializedPreviewFromDiscovery(t *testing.T) {
	for _, mode := range []string{"ok", "drift", "unknown", "loaded", "alias", "unverified"} {
		t.Run(mode, func(t *testing.T) {
			loc, pins := initialFixture(t)
			i := runtimeInput()
			ctx := context.Background()
			actual, err := nodejs.Discover(ctx, nodejs.Request{Home: loc.Home, WorkingDirectory: loc.Home, PathDirectories: []string{loc.Home}, CollectedAt: i.ObservedAt, ProcessArchitecture: i.Target.Architecture})
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "unknown":
				actual.Findings = append(actual.Findings, inventory.Finding{Code: "NVM_NODE_DISCOVERY_FAILED"})
			case "loaded":
				actual.NVM.Loaded = true
			case "alias":
				actual.NVM.DefaultAlias = "node"
			case "unverified":
				pins = bootstrapFiles()
			}
			i.Discovery = actual
			if _, err := PrepareRuntime(i, i.ObservedAt); err == nil {
				t.Fatal("missing directory proof accepted")
			}
			before, _ := json.Marshal(actual)
			requests := 0
			client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
				requests++
				if mode == "drift" && requests == 1 {
					name := filepath.Join(loc.Home, ".nvm", "nvm.sh")
					if err := os.Rename(name, filepath.Join(loc.Home, "saved")); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(name, []byte("fixture-nvm.sh"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return nodeFileResponse(req), nil
			})}
			run := func() (Preview, error) {
				return preparePreview(ctx, i, versiondata.ToolSnapshot{}, loc, client, func() time.Time { return i.ObservedAt }, pins, func(context.Context, BootstrapFile) error { t.Fatal("unexpected bootstrap"); return nil })
			}
			got, err := run()
			after, _ := json.Marshal(i.Discovery)
			if string(before) != string(after) {
				t.Fatal("altered I06 findings")
			}
			if mode != "ok" {
				if err == nil || !reflect.DeepEqual(got, Preview{}) || (mode != "drift" && requests != 0) || (mode == "drift" && requests != 2) {
					t.Fatalf("unexpected result: %v requests=%d", err, requests)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.ActionCount != 1 || len(got.Runtime.Bootstrap.Actions) != 0 || !got.Runtime.Bootstrap.Review.PreserveExisting || got.Runtime.InitializedManifest == "" ||
				got.Node.BootstrapRequired || len(got.Node.Actions) != 1 || got.Node.Actions[0].Risk != plan.RiskR3 || got.Node.DefaultImpact != DefaultCreated ||
				got.KnownBytes != int64(len(testDistribution)) || got.Executable || got.Confirmable {
				t.Fatal("wrong initial state")
			}
			again, err := run()
			if err != nil || !reflect.DeepEqual(got, again) {
				t.Fatal("unstable preview")
			}
		})
	}
}
