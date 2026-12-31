package frontendinstall

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
)

func bootstrapInput() BootstrapInput {
	now := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	target := lockfile.Target{OS: inventory.OSMacOS, OSVersion: "15.6.1", Architecture: inventory.ArchitectureARM64}
	return BootstrapInput{
		NVM: nodejs.NVM{State: nodejs.StateNotInstalled, Directory: "unknown", DefaultAlias: "unknown", DefaultVersion: "unknown"},
		Resolution: profileresolver.Input{
			GeneratedAt: now, Target: target,
			Profile: profile.Profile{SchemaVersion: profile.SchemaVersion, Name: "developer", Modules: []profile.Module{{ID: profile.ModuleFrontendNode}}},
			Inventory: inventory.Inventory{SchemaVersion: inventory.SchemaVersion, GeneratedAt: now, System: inventory.System{
				OS: target.OS, OSVersion: target.OSVersion, Architecture: target.Architecture,
			}},
			Catalog: profileresolver.Catalog{
				Sources: []lockfile.Source{{
					ID: "node", Kind: lockfile.SourceRuntimeCatalog, SnapshotAt: now, Digest: digest([]byte("catalog")),
					URI: "https://nodejs.org/download/release/index.json",
				}},
				Entries: []profileresolver.CatalogEntry{{
					Capability: profileresolver.CapabilityFrontendNode, Channel: profileresolver.ChannelLTS,
					Implementation: lockfile.Implementation{
						ToolID: "runtime.node", Manager: "nvm", PackageKind: "runtime", PackageID: "node", Version: "22.18.0", SourceID: "node",
						Conditions: lockfile.Conditions{OS: target.OS, Architectures: []inventory.Architecture{target.Architecture}},
					},
				}},
			},
		},
	}
}

func mustReview(t *testing.T, input BootstrapInput) BootstrapReview {
	t.Helper()
	got, err := PrepareBootstrapReview(input)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestBootstrapReviewBindsResolutionAndPins(t *testing.T) {
	input := bootstrapInput()
	got := mustReview(t, input)
	lock, err := profileresolver.Resolve(input.Resolution)
	if err != nil {
		t.Fatal(err)
	}
	if got.LockID != lock.ID || got.NodeVersion != "22.18.0" || got.NodeState != lockfile.StateInstallRequired ||
		got.PreserveExisting || got.Executable || got.Confirmable || got.BootstrapVersion != "0.40.4" || len(got.CreateFiles) != 3 {
		t.Fatalf("unexpected review: %+v", got)
	}
	if !reflect.DeepEqual(got, mustReview(t, input)) || !reflect.DeepEqual(input, bootstrapInput()) {
		t.Fatal("unstable result or input mutation")
	}
	// Golden manifest computed independently from the three upstream blobs.
	manifest, err := json.Marshal(got.CreateFiles)
	if err != nil || digest(manifest) != "sha256:6ae145d79f4e791e6008d56afbf270bdb8e63f3d40badefe1dcca0ea980b1fd5" {
		t.Fatal("NVM file manifest changed without a pin review")
	}
	const root = "https://raw.githubusercontent.com/nvm-sh/nvm/62387b8f92aa012d48202747fd75c40850e5e261/"
	for i, name := range []string{"LICENSE.md", "nvm-exec", "nvm.sh"} {
		file := got.CreateFiles[i]
		if file.Name != name || file.URI != root+name || file.Bytes <= 0 || len(file.Digest) != 71 || !strings.HasPrefix(file.Digest, "sha256:") {
			t.Fatalf("unexpected pin: %+v", file)
		}
	}
	id := got.ID
	got.ID = ""
	data, err := json.Marshal(got)
	if err != nil || id != digest(data) {
		t.Fatal("review ID does not bind content")
	}
	input.Resolution.Profile.Modules[0].Variant = profile.VariantMinimal
	if mustReview(t, input).ID == id {
		t.Fatal("Profile change did not change ID")
	}
}

func TestPreserveExistingNVM(t *testing.T) {
	for _, test := range []struct {
		version string
		state   lockfile.ResolutionState
	}{
		{"", lockfile.StateInstallRequired}, {"20.19.4", lockfile.StateConflict}, {"22.18.0", lockfile.StateSatisfied},
	} {
		t.Run(string(test.state), func(t *testing.T) {
			input := bootstrapInput()
			input.NVM = nodejs.NVM{State: nodejs.StateInstalled, Directory: "/Users/private/.nvm", DefaultAlias: "private"}
			if test.version != "" {
				input.Resolution.Inventory.Tools = []inventory.Tool{{ID: "runtime.node", Installations: []inventory.Installation{{Manager: "nvm", Version: test.version, Path: "/Users/private/node"}}}}
			}
			got := mustReview(t, input)
			if !got.PreserveExisting || got.NodeState != test.state || got.BootstrapVersion != "" || len(got.CreateFiles) != 0 {
				t.Fatalf("unexpected change: %+v", got)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), "private") {
				t.Fatal("review exposed private data")
			}
			if err := VerifyBootstrapFiles(input, got, nil); err != nil {
				t.Fatal(err)
			}
			if err := VerifyBootstrapFiles(input, got, map[string][]byte{"private": nil}); err == nil {
				t.Fatal("accepted extra download")
			}
		})
	}
}

func TestBootstrapRejectsAmbiguousAndUnsupportedEvidence(t *testing.T) {
	for name, change := range map[string]func(*BootstrapInput){
		"unknown":                     func(i *BootstrapInput) { i.NVM.State = nodejs.StateUnknown },
		"installed without directory": func(i *BootstrapInput) { i.NVM.State = nodejs.StateInstalled },
		"loaded":                      func(i *BootstrapInput) { i.NVM.Loaded = true },
		"directory":                   func(i *BootstrapInput) { i.NVM.Directory = "/Users/private" },
		"alias":                       func(i *BootstrapInput) { i.NVM.DefaultAlias = "private" },
		"NVM tool": func(i *BootstrapInput) {
			i.Resolution.Inventory.Tools = []inventory.Tool{{ID: "ecosystem.npm", Installations: []inventory.Installation{{Manager: "nvm"}}}}
		},
		"other Node": func(i *BootstrapInput) {
			i.Resolution.Inventory.Tools = []inventory.Tool{{ID: "runtime.node", Installations: []inventory.Installation{{Manager: "homebrew", Version: "20.19.4"}}}}
		},
		"OS":           func(i *BootstrapInput) { i.Resolution.Target.OS = inventory.OSLinux },
		"architecture": func(i *BootstrapInput) { i.Resolution.Target.Architecture = inventory.ArchitectureAMD64 },
		"future inventory": func(i *BootstrapInput) {
			i.Resolution.Inventory.GeneratedAt = i.Resolution.GeneratedAt.Add(time.Second)
		},
		"profile": func(i *BootstrapInput) { i.Resolution.Profile.Name = "/private" },
		"Base":    func(i *BootstrapInput) { i.Resolution.Profile.Modules[0].ID = profile.ModuleBase },
		"stable": func(i *BootstrapInput) {
			i.Resolution.Profile.Modules[0].VersionPolicy = &profile.VersionPolicy{Strategy: profile.StrategyStable}
		},
		"no LTS": func(i *BootstrapInput) { i.Resolution.Catalog.Entries[0].Channel = profileresolver.ChannelStable },
		"ambiguous": func(i *BootstrapInput) {
			i.Resolution.Catalog.Entries = append(i.Resolution.Catalog.Entries, i.Resolution.Catalog.Entries[0])
		},
		"source":     func(i *BootstrapInput) { i.Resolution.Catalog.Sources[0].URI = "https://private.example/index.json" },
		"kind":       func(i *BootstrapInput) { i.Resolution.Catalog.Sources[0].Kind = lockfile.SourcePackageCatalog },
		"manager":    func(i *BootstrapInput) { i.Resolution.Catalog.Entries[0].Implementation.Manager = "homebrew" },
		"package":    func(i *BootstrapInput) { i.Resolution.Catalog.Entries[0].Implementation.PackageID = "other" },
		"prerelease": func(i *BootstrapInput) { i.Resolution.Catalog.Entries[0].Implementation.Version = "22.18.0-rc.1" },
		"metadata":   func(i *BootstrapInput) { i.Resolution.Catalog.Entries[0].Implementation.Version = "22.18.0+private" },
	} {
		t.Run(name, func(t *testing.T) {
			input := bootstrapInput()
			change(&input)
			got, err := PrepareBootstrapReview(input)
			if err == nil || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(got, BootstrapReview{}) {
				t.Fatalf("unsafe result: %+v, %v", got, err)
			}
		})
	}
}

func TestBootstrapRechecksFactsAndPins(t *testing.T) {
	input := bootstrapInput()
	got := mustReview(t, input)
	got.CreateFiles[0].Digest = digest([]byte("tampered"))
	got.ID = ""
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	got.ID = digest(data)
	if err := VerifyBootstrapFiles(input, got, nil); err == nil || !strings.Contains(err.Error(), "review") {
		t.Fatal("accepted recomputed pin")
	}
	got = mustReview(t, input)
	if err := VerifyBootstrapFiles(input, got, nil); err == nil || !strings.Contains(err.Error(), "count") {
		t.Fatal("missing files were not detected")
	}
	input.Resolution.Catalog.Sources[0].Digest = digest([]byte("changed"))
	if err := VerifyBootstrapFiles(input, got, nil); err == nil || !strings.Contains(err.Error(), "review") {
		t.Fatal("accepted catalog drift")
	}
	input.NVM.State = nodejs.StateUnknown
	if err := VerifyBootstrapFiles(input, got, nil); err == nil {
		t.Fatal("accepted invalid current facts")
	}
}

func TestVerifyFileSet(t *testing.T) {
	const uri = nvmSource + "nvm.sh"
	pins := []BootstrapFile{{"nvm.sh", uri, 3, digest([]byte("abc"))}}
	if err := verifyFiles(pins, map[string][]byte{uri: []byte("abc")}); err != nil {
		t.Fatal(err)
	}
	for _, files := range []map[string][]byte{
		nil, {uri: []byte("ab")}, {uri: []byte("abd")}, {uri + "?private": []byte("abc")}, {uri: []byte("abc"), "private": nil},
	} {
		if err := verifyFiles(pins, files); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe verification result: %v", err)
		}
	}
}
