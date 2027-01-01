package frontendinstall

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/adapter/nodetools"
	"github.com/gitbagHero/EnvMason/internal/adapter/nvm"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

// MergeEvidence describes an existing installation. The script digest
// identifies the local script, it does not attest to its origin.
type MergeEvidence struct {
	ScriptDigest string `json:"script_digest"`
	AliasDigest  string `json:"default_alias_digest"`
	StateDigest  string `json:"state_digest"`
}

var (
	errMergeRoot     = errors.New("NVM merge: unsafe directory, script or default alias")
	errMergeVersions = errors.New("NVM merge: installed versions or default disagree with discovery")
	errMergeTools    = errors.New("NVM merge: inconsistent tool ownership or occupied destination")
	errMergeDrift    = errors.New("NVM merge: state changed, rediscover and review a new preview")
)

// Only the digest leaves the inspector. Include filesystem identities to
// catch replacement with identical bytes and normalized discovery facts to
// catch shell/ownership drift. Never include a private path in an error.
type mergeState struct {
	Files    []fileStamp
	Nodes    []nodejs.NodeInstallation
	Tools    []nodejs.PackageManager
	Controls []string
}

type fileStamp struct {
	Device, Inode  uint64
	Mode           os.FileMode
	Size, Modified int64
}

func (s *mergeState) record(name string, directory, executable bool) bool {
	info, err := os.Lstat(name)
	if err != nil || info.IsDir() != directory || (!directory && (!info.Mode().IsRegular() || info.Size() == 0)) ||
		(executable && info.Mode()&0100 == 0) {
		return false
	}
	stamp, ok := mergeStamp(info)
	if !ok {
		return false
	}
	s.Files = append(s.Files, stamp)
	return true
}

// Only locations that will receive a new child require owner write access.
func writableDirectory(name string) bool {
	info, err := os.Lstat(name)
	return err == nil && info.IsDir() && safeHome(info)
}

func (s *mergeState) directories(base, relative string) bool {
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		base = filepath.Join(base, part)
		if !s.record(base, true, true) {
			return false
		}
	}
	return true
}

// inspectMerge is called only after scopeNode has validated the versions,
// ownership IDs and paths. Keep all filesystem reads under the actual home.
func inspectMerge(ctx context.Context, location BootstrapLocation, discovery nodejs.Result, runtime RuntimeReview, selected ToolReview) (MergeEvidence, error) {
	var state mergeState
	if _, err := inspectHome(BootstrapLocation{Home: location.Home}); err != nil {
		return MergeEvidence{}, errMergeRoot
	}
	for _, configured := range []string{location.NVMDir, location.XDGConfigHome} {
		if configured != "" && (!filepath.IsAbs(configured) || filepath.Clean(configured) != configured) {
			return MergeEvidence{}, errMergeRoot
		}
	}
	dir := nvm.Locate(location.NVMDir, location.XDGConfigHome, location.Home)
	rel, err := filepath.Rel(location.Home, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) || discovery.NVM.Directory != "$HOME/"+filepath.ToSlash(rel) ||
		!state.directories(location.Home, rel) || !state.directories(dir, "alias") || !state.directories(dir, "versions/node") ||
		!state.record(filepath.Join(dir, "nvm.sh"), false, false) || !state.record(filepath.Join(dir, "alias", "default"), false, false) {
		return MergeEvidence{}, errMergeRoot
	}
	alias := discovery.NVM.DefaultAlias
	if !known(alias) || "v"+strings.TrimPrefix(alias, "v") != discovery.NVM.DefaultVersion {
		return MergeEvidence{}, errMergeVersions
	}
	nodes := slices.Clone(discovery.Nodes)
	slices.SortFunc(nodes, func(a, b nodejs.NodeInstallation) int { return strings.Compare(a.Version, b.Version) })
	versions := filepath.Join(dir, "versions", "node")
	// InspectDefault filters non-version entries. Require exact membership,
	// including the absence of broken links and partial target directories.
	entries, err := os.ReadDir(versions)
	if err != nil || len(entries) != len(nodes) || len(nodes) == 0 {
		return MergeEvidence{}, errMergeVersions
	}
	target := runtime.Bootstrap.Review.NodeVersion
	if !slices.ContainsFunc(nodes, func(n nodejs.NodeInstallation) bool { return n.NormalizedVersion == target }) && !writableDirectory(versions) {
		return MergeEvidence{}, errMergeVersions
	}
	var active string
	for i, node := range nodes {
		if entries[i].Name() != node.Version || !state.directories(versions, filepath.Join(node.Version, "bin")) ||
			!state.record(filepath.Join(versions, node.Version, "bin", "node"), false, true) || (node.Effective && !node.InPATH) {
			return MergeEvidence{}, errMergeVersions
		}
		if node.Effective {
			active = node.Version
		}
	}
	base, err := nvm.Inspect(dir, active)
	if err != nil || len(base.InstalledVersions) != len(nodes) || base.DefaultAliasDigest != digest([]byte(alias+"\n")) {
		return MergeEvidence{}, errMergeVersions
	}
	needed, err := missingTools(selected.Lock)
	if err != nil {
		return MergeEvidence{}, err
	}
	state.Nodes = nodes
	for _, node := range nodes {
		if err := ctx.Err(); err != nil {
			return MergeEvidence{}, err
		}
		current, err := nodetools.Inspect(dir, node.NormalizedVersion, active)
		if err != nil || current.NVM.ScriptDigest != base.ScriptDigest || current.NVM.DefaultAliasDigest != base.DefaultAliasDigest ||
			current.NVM.DefaultVersion != discovery.NVM.DefaultVersion || !slices.Equal(current.NVM.InstalledVersions, base.InstalledVersions) {
			return MergeEvidence{}, errMergeTools
		}
		if !state.checkTools(location.Home, discovery, node, current) {
			return MergeEvidence{}, errMergeTools
		}
		if node.NormalizedVersion == target && !state.checkDestinations(current, needed, selected) {
			return MergeEvidence{}, errMergeTools
		}
	}
	data, err := json.Marshal(state)
	if err != nil {
		return MergeEvidence{}, errMergeDrift
	}
	return MergeEvidence{ScriptDigest: base.ScriptDigest, AliasDigest: base.DefaultAliasDigest, StateDigest: digest(data)}, nil
}

func (s *mergeState) checkTools(home string, discovery nodejs.Result, node nodejs.NodeInstallation, current nodetools.Baseline) bool {
	for _, tool := range []nodetools.Tool{current.NPM, current.Corepack, current.PNPM} {
		command := filepath.Base(tool.Executable)
		idx := slices.IndexFunc(discovery.PackageManagers, func(p nodejs.PackageManager) bool { return p.NodeInstallationID == node.ID && p.Name == command })
		if tool.Present != (idx >= 0) {
			return false
		}
		if !tool.Present {
			continue
		}
		observed := discovery.PackageManagers[idx]
		native := command == "pnpm" && tool.Name == "@pnpm/exe.darwin-arm64"
		proxy := command == "pnpm" && tool.Name == "corepack"
		if (command != tool.Name && !native && !proxy) || observed.CorepackProxy != proxy || observed.Version != tool.Version ||
			observed.ResolvedPath != "$HOME"+filepath.ToSlash(strings.TrimPrefix(tool.ResolvedPath, home)) ||
			!s.record(tool.ResolvedPath, false, true) || !s.record(filepath.Join(tool.PackageRoot, "package.json"), false, false) {
			return false
		}
		s.Tools = append(s.Tools, observed)
		s.Controls = append(s.Controls, tool.ControlDigest)
	}
	return true
}

func (s *mergeState) checkDestinations(current nodetools.Baseline, needed map[string]bool, selected ToolReview) bool {
	root := current.NodeRoot
	modules := filepath.Join(root, "lib", "node_modules")
	if len(needed) > 0 && (!s.directories(root, "lib/node_modules") || !writableDirectory(modules) || !writableDirectory(filepath.Join(root, "bin"))) {
		return false
	}
	for _, release := range selected.Releases {
		native := release.Name == "@pnpm/exe.darwin-arm64"
		// pnpm 12's main package can contain a placeholder with the
		// expected version. Only the platform executable satisfies it.
		if native && !needed["pnpm"] && (current.PNPM.Name != release.Name || current.PNPM.ResolvedPath != filepath.Join(current.PNPM.PackageRoot, "pnpm")) {
			return false
		}
		if !needed[release.Name] && !(native && needed["pnpm"]) {
			continue
		}
		if native {
			scope := filepath.Join(modules, "@pnpm")
			if _, err := os.Lstat(scope); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if !s.record(scope, true, true) || !writableDirectory(scope) {
				return false
			}
		}
		if _, err := os.Lstat(filepath.Join(modules, release.Name)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

// RecheckMerge requires a new observation and the separately retained
// preview ID. It never renews the review window or grants permission to act.
func RecheckMerge(ctx context.Context, fresh RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation, reviewed Preview, reviewedID string) error {
	return recheckMerge(ctx, fresh, tools, location, reviewed, reviewedID, time.Now)
}

func recheckMerge(ctx context.Context, fresh RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation, reviewed Preview, reviewedID string, now func() time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	at := now()
	if reviewed.Node.Merge == nil || reviewed.ID != reviewedID || reviewed.Executable || reviewed.Confirmable ||
		!fresh.ObservedAt.After(reviewed.Node.CreatedAt) || fresh.ObservedAt.After(at) || !at.Before(reviewed.Node.ExpiresAt) {
		return errMergeDrift
	}
	sealed, err := sealPreview(reviewed)
	if err != nil || sealed.ID != reviewedID {
		return errMergeDrift
	}
	fresh.ObservedAt = reviewed.Node.CreatedAt
	runtime, err := PrepareRuntime(fresh, at)
	if err != nil || !reflect.DeepEqual(runtime, reviewed.Runtime) {
		return errMergeDrift
	}
	selected, err := ReviewTools(fresh, runtime, tools, at)
	if err != nil || !reflect.DeepEqual(selected, reviewed.Tools) {
		return errMergeDrift
	}
	current, err := inspectMerge(ctx, location, fresh.Discovery, runtime, selected)
	if err != nil {
		return err
	}
	if current != *reviewed.Node.Merge || !now().Before(runtime.Bootstrap.ExpiresAt) {
		return errMergeDrift
	}
	return ctx.Err()
}
