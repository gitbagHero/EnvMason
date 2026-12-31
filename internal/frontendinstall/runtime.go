package frontendinstall

import (
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	"github.com/gitbagHero/EnvMason/internal/report"
	versioncore "github.com/gitbagHero/EnvMason/internal/version"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

type RuntimeInput struct {
	initialized string // Set only after inspecting the pinned directory.
	ObservedAt  time.Time
	Target      lockfile.Target
	Profile     profile.Profile
	Discovery   nodejs.Result            `json:"-"`
	Snapshot    versiondata.NodeSnapshot `json:"-"`
}

type RetainedNode struct {
	Version string `json:"version"`
	Active  bool   `json:"active"`
	Default bool   `json:"default"`
}

// RuntimeReview retains all versions. Only the requested Node and its own
// packages contribute to the target Lock. No change to I20's global semantics.
type RuntimeReview struct {
	InitializedManifest string         `json:"initialized_manifest,omitempty"`
	SelectionDigest     string         `json:"selection_digest"`
	ID                  string         `json:"id"`
	Bootstrap           BootstrapPlan  `json:"bootstrap"`
	Lock                lockfile.Lock  `json:"lock"`
	Retain              []RetainedNode `json:"retain"`
}

func PrepareRuntime(input RuntimeInput, now time.Time) (RuntimeReview, error) {
	catalog, err := NodeCatalog(input.Snapshot, now)
	if err != nil {
		return RuntimeReview{}, err
	}
	resolution, retained, err := runtimeResolution(input, catalog)
	if err != nil {
		return RuntimeReview{}, err
	}
	bootstrap := BootstrapInput{Resolution: resolution, NVM: input.Discovery.NVM}
	review, err := PrepareBootstrapReview(bootstrap)
	if err != nil {
		return RuntimeReview{}, err
	}
	draft, err := BuildBootstrapPlan(bootstrap, review, now)
	if err != nil {
		return RuntimeReview{}, err
	}
	lock, err := profileresolver.Resolve(resolution)
	if err != nil || lock.ID != review.LockID {
		return RuntimeReview{}, errors.New("review Node: inconsistent target Lock")
	}
	selection, err := json.Marshal(input.Discovery.NVM)
	if err != nil {
		return RuntimeReview{}, errors.New("review Node: cannot bind NVM selection")
	}
	result := RuntimeReview{InitializedManifest: input.initialized, Bootstrap: draft, Lock: lock, Retain: retained, SelectionDigest: digest(selection)}
	data, err := json.Marshal(result)
	if err != nil {
		return RuntimeReview{}, errors.New("review Node: cannot encode result")
	}
	result.ID = digest(data)
	return result, nil
}

func scopeNode(input RuntimeInput, target string) (nodejs.Result, []RetainedNode, error) {
	result := input.Discovery
	var scoped nodejs.Result
	retained := []RetainedNode{}
	if result.NVM.State == nodejs.StateInstalled && len(result.Nodes) == 0 {
		if input.initialized == "" || !initialDiscovery(result) {
			return scoped, nil, errors.New("review Node: unverified NVM initialization")
		}
		return scoped, retained, nil
	}
	for _, finding := range result.Findings {
		switch finding.Code {
		case "NVM_VERSIONS_UNAVAILABLE", "NVM_NODE_DISCOVERY_FAILED", "NODE_VERSION_QUERY_FAILED", "NODE_VERSION_OUTPUT_INVALID", "PACKAGE_MANAGER_DISCOVERY_FAILED":
			return scoped, nil, errors.New("review Node: discovery incomplete")
		}
	}

	if result.State == nodejs.StateNotInstalled && len(result.Nodes) == 0 && len(result.PackageManagers) == 0 && result.CurrentNodeID == "" &&
		!known(result.NVM.DefaultAlias) && !known(result.NVM.DefaultVersion) {

		return scoped, retained, nil
	}
	if result.State != nodejs.StateInstalled || len(result.Nodes) == 0 || result.NVM.State != nodejs.StateInstalled || !known(result.NVM.Directory) {
		return scoped, nil, errors.New("review Node: inconsistent installation evidence")
	}
	directory := result.NVM.Directory
	if directory == "/" || path.Clean(directory) != directory || (!path.IsAbs(directory) && !strings.HasPrefix(directory, "$HOME/")) {
		return scoped, nil, errors.New("review Node: invalid NVM directory")
	}
	owners := map[string]string{}
	versions := map[string]bool{}
	active, defaults := 0, 0
	for _, node := range result.Nodes {
		version := versioncore.ParseSemVer(node.Version)
		root := path.Join(directory, "versions/node", node.Version)
		binary := path.Join(root, "bin/node")
		if node.Manager != nodejs.ManagerNVM || node.ID == "" || owners[node.ID] != "" ||
			!version.Comparable || node.Version != "v"+version.Normalized || node.NormalizedVersion != version.Normalized ||
			versions[node.Version] || node.Path != binary || node.ResolvedPath != binary {
			return scoped, nil, errors.New("review Node: ambiguous installation or unexpected path")
		}
		owners[node.ID] = root
		versions[node.Version] = true
		if node.Effective {
			active++
		}
		if node.Default {
			defaults++
		}
		if node.Effective != (node.ID == result.CurrentNodeID) || node.Default != (node.Version == result.NVM.DefaultVersion) {
			return scoped, nil, errors.New("review Node: active or default selection mismatch")
		}
		retained = append(retained, RetainedNode{Version: version.Normalized, Active: node.Effective, Default: node.Default})
		if version.Normalized == target {
			if node.Architecture != inventory.ArchitectureARM64 {
				return scoped, nil, errors.New("review Node: target architecture mismatch")
			}
			scoped.Nodes = append(scoped.Nodes, node)
		}
	}
	if (result.CurrentNodeID != "" && active != 1) || (known(result.NVM.DefaultVersion) && defaults != 1) || known(result.NVM.DefaultAlias) != known(result.NVM.DefaultVersion) {
		return scoped, nil, errors.New("review Node: unresolved default or active Node")
	}
	sort.Slice(retained, func(i, j int) bool { return retained[i].Version < retained[j].Version })
	seen := map[string]bool{}
	for _, tool := range result.PackageManagers {
		if tool.Name != "npm" && tool.Name != "corepack" && tool.Name != "pnpm" {
			continue
		}
		root, ok := owners[tool.NodeInstallationID]
		if !ok || tool.Manager != nodejs.ManagerNVM || tool.Path != path.Join(root, "bin", tool.Name) ||
			path.Clean(tool.ResolvedPath) != tool.ResolvedPath || !strings.HasPrefix(tool.ResolvedPath, root+"/") || seen[tool.Path] {
			return scoped, nil, errors.New("review Node: ambiguous package ownership or path outside Node")
		}
		seen[tool.Path] = true
		if len(scoped.Nodes) == 1 && tool.NodeInstallationID == scoped.Nodes[0].ID {
			if tool.CorepackProxy && (tool.Name != "pnpm" || tool.Version != "unknown") || !tool.CorepackProxy && tool.ProviderVersion != "" {
				return scoped, nil, errors.New("review Node: inconsistent package proxy evidence")
			}
			if !(tool.Name == "pnpm" && tool.CorepackProxy && tool.Version == "unknown") && (!versioncore.ParseSemVer(tool.Version).Comparable || strings.ContainsAny(tool.Version, "-+")) {
				return scoped, nil, errors.New("review Node: unknown target package version")
			}
			scoped.PackageManagers = append(scoped.PackageManagers, tool)
		}
	}
	return scoped, retained, nil
}

func runtimeResolution(input RuntimeInput, catalog profileresolver.Catalog) (profileresolver.Input, []RetainedNode, error) {
	var target string
	for _, entry := range catalog.Entries {
		if entry.Capability == profileresolver.CapabilityFrontendNode {
			target = entry.Implementation.Version
		}
	}
	if target == "" {
		return profileresolver.Input{}, nil, errors.New("review Node: no release target")
	}
	scoped, retained, err := scopeNode(input, target)
	if err != nil {
		return profileresolver.Input{}, nil, err
	}
	current := inventory.Inventory{
		SchemaVersion: inventory.SchemaVersion, GeneratedAt: input.ObservedAt,
		System: inventory.System{OS: input.Target.OS, OSVersion: input.Target.OSVersion, Architecture: input.Target.Architecture},
		Tools:  report.NodeTools(scoped, input.ObservedAt),
	}
	resolution := profileresolver.Input{GeneratedAt: input.ObservedAt, Profile: input.Profile, Inventory: current, Target: input.Target, Catalog: catalog}
	return resolution, retained, nil
}
