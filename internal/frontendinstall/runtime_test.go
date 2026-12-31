package frontendinstall

import (
	"encoding/json"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profile"
)

func runtimeInput(versions ...string) RuntimeInput {
	base := bootstrapInput().Resolution
	r := nodejs.Result{State: nodejs.StateNotInstalled, NVM: nodejs.NVM{State: nodejs.StateNotInstalled}}
	if len(versions) > 0 {
		r.State = nodejs.StateInstalled
		r.NVM = nodejs.NVM{State: nodejs.StateInstalled, Directory: "/Users/private/.nvm", DefaultAlias: "private", DefaultVersion: "v" + versions[0]}
	}
	for i, v := range versions {
		id := "private-" + v
		root := path.Join(r.NVM.Directory, "versions/node", "v"+v)
		bin := path.Join(root, "bin/node")
		if i == 0 {
			r.CurrentNodeID = id
		}
		r.Nodes = append(r.Nodes, nodejs.NodeInstallation{ID: id, Version: "v" + v, NormalizedVersion: v, Manager: nodejs.ManagerNVM,
			Architecture: inventory.ArchitectureARM64, Path: bin, ResolvedPath: bin, Effective: i == 0, InPATH: i == 0, Default: i == 0})
		r.PackageManagers = append(r.PackageManagers, nodejs.PackageManager{Name: "npm", Version: "11.21.3", Manager: nodejs.ManagerNVM,
			NodeInstallationID: id, Path: root + "/bin/npm", ResolvedPath: root + "/lib/node_modules/npm/bin/npm-cli.js"})
	}
	base.Profile.Modules[0].Variant = profile.VariantMinimal
	return RuntimeInput{Target: base.Target, ObservedAt: base.GeneratedAt, Profile: base.Profile, Snapshot: nodeSnapshot(base.GeneratedAt), Discovery: r}
}

func mustRuntime(t *testing.T, i RuntimeInput) RuntimeReview {
	t.Helper()
	review, err := PrepareRuntime(i, i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockfile.Validate(review.Lock); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(review)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatal("private data in review")
	}
	return review
}

func TestRuntimeScope(t *testing.T) {
	for _, tc := range []struct {
		name              string
		versions          []string
		actions, required int
	}{
		{"new", nil, 1, 2}, {"older", []string{"20.19.0"}, 0, 2}, {"target", []string{"26.15.1"}, 0, 0}, {"both", []string{"20.19.0", "26.15.1"}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := runtimeInput(tc.versions...)
			got := mustRuntime(t, i)
			if len(got.Bootstrap.Actions) != tc.actions || got.Lock.Summary.InstallRequired != tc.required ||
				got.Lock.Summary.Satisfied != 2-tc.required || len(got.Retain) != len(tc.versions) || got.Bootstrap.Review.LockID != got.Lock.ID {
				t.Fatal("incorrect merge")
			}
			if !reflect.DeepEqual(i, runtimeInput(tc.versions...)) {
				t.Fatal("input changed")
			}
			slices.Reverse(i.Discovery.Nodes)
			slices.Reverse(i.Discovery.PackageManagers)
			if !reflect.DeepEqual(got, mustRuntime(t, i)) {
				t.Fatal("unstable merge")
			}
		})
	}
}

func TestRuntimeRetainsOwnershipAndSelection(t *testing.T) {
	i := runtimeInput("20.19.0", "26.15.1")
	i.Discovery.PackageManagers = i.Discovery.PackageManagers[:1]
	got := mustRuntime(t, i)
	if got.Lock.Summary.InstallRequired != 1 || got.Lock.Summary.Satisfied != 1 || !got.Retain[0].Active || !got.Retain[0].Default {
		t.Fatal("borrowed npm or lost active/default")
	}
	i.Discovery.NVM.DefaultAlias = "20"
	changed := mustRuntime(t, i)
	if got.ID == changed.ID || got.Lock.ID != changed.Lock.ID {
		t.Fatal("alias binding incorrect")
	}
	i = runtimeInput("26.15.1")
	i.Discovery.PackageManagers[0].Version = "12.0.0"
	if mustRuntime(t, i).Lock.Summary.Conflict != 1 {
		t.Fatal("unexpected npm replacement")
	}
}

func TestRuntimeRejectsAmbiguity(t *testing.T) {
	for name, change := range map[string]func(*nodejs.Result){
		"foreign":        func(r *nodejs.Result) { r.Nodes[0].Manager = nodejs.ManagerHomebrew },
		"missing":        func(r *nodejs.Result) { r.State = nodejs.StateUnknown },
		"partial":        func(r *nodejs.Result) { r.Findings = []inventory.Finding{{Code: "NVM_VERSIONS_UNAVAILABLE"}} },
		"directory":      func(r *nodejs.Result) { r.NVM.Directory = "/private/../missing" },
		"arch":           func(r *nodejs.Result) { r.Nodes[1].Architecture = inventory.ArchitectureAMD64 },
		"version":        func(r *nodejs.Result) { r.Nodes[0].NormalizedVersion = "26.15.1" },
		"duplicate":      func(r *nodejs.Result) { r.Nodes = append(r.Nodes, r.Nodes[0]) },
		"default":        func(r *nodejs.Result) { r.NVM.DefaultVersion = "v99.0.0" },
		"active":         func(r *nodejs.Result) { r.CurrentNodeID = r.Nodes[1].ID },
		"node link":      func(r *nodejs.Result) { r.Nodes[1].ResolvedPath = r.Nodes[0].Path },
		"tool link":      func(r *nodejs.Result) { r.PackageManagers[1].ResolvedPath = r.PackageManagers[0].ResolvedPath },
		"owner":          func(r *nodejs.Result) { r.PackageManagers[1].NodeInstallationID = r.Nodes[0].ID },
		"unknown npm":    func(r *nodejs.Result) { r.PackageManagers[1].Version = "private" },
		"duplicate tool": func(r *nodejs.Result) { r.PackageManagers = append(r.PackageManagers, r.PackageManagers[1]) },
	} {
		t.Run(name, func(t *testing.T) {
			i := runtimeInput("20.19.0", "26.15.1")
			change(&i.Discovery)
			if result, err := PrepareRuntime(i, i.ObservedAt); err == nil || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(result, RuntimeReview{}) {
				t.Fatal("accepted ambiguous input")
			}
		})
	}
	input := runtimeInput()
	if _, err := PrepareRuntime(input, input.ObservedAt.Add(30*time.Minute)); err == nil {
		t.Fatal("expired preview")
	}
}
