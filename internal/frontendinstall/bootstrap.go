// Package frontendinstall reviews Frontend Node installation prerequisites.
// It can verify downloads in memory. It never runs scripts or produces executable Plans.
package frontendinstall

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	versioncore "github.com/gitbagHero/EnvMason/internal/version"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

const (
	nvmVersion = "0.40.4"
	nvmCommit  = "62387b8f92aa012d48202747fd75c40850e5e261"
	nvmSource  = "https://raw.githubusercontent.com/nvm-sh/nvm/" + nvmCommit + "/"
)

type BootstrapInput struct {
	Resolution profileresolver.Input
	NVM        nodejs.NVM
}

type BootstrapFile struct {
	Name   string `json:"name"`
	URI    string `json:"uri"`
	Bytes  int    `json:"bytes"`
	Digest string `json:"digest"`
}

// Return fresh values so a changed review can never change the pins.
func bootstrapFiles() []BootstrapFile {
	return []BootstrapFile{
		{"LICENSE.md", nvmSource + "LICENSE.md", 1113, "sha256:681a12d1a1367b5890be9bc71a70466633d28fd32397be9b72d69d9bfb243492"},
		{"nvm-exec", nvmSource + "nvm-exec", 465, "sha256:49568d6968c01982a69440ffdc73ccc8148952da33ce1d257412cc0ecdd278aa"},
		{"nvm.sh", nvmSource + "nvm.sh", 152644, "sha256:7bb0324a92b1b7a3d612a00fd361f0daa78960cb4d404e7e42acf76eb53f6850"},
	}
}

type BootstrapReview struct {
	ID               string                   `json:"id"`
	Executable       bool                     `json:"executable"`
	Confirmable      bool                     `json:"confirmable"`
	LockID           string                   `json:"lock_id"`
	NodeVersion      string                   `json:"node_version"`
	NodeState        lockfile.ResolutionState `json:"node_state"`
	PreserveExisting bool                     `json:"preserve_existing"`
	BootstrapVersion string                   `json:"bootstrap_version,omitempty"`
	CreateFiles      []BootstrapFile          `json:"create_files"`
}

// PrepareBootstrapReview uses the resolver's LTS selection. A directory
// discovered by I06 is sufficient to prevent bootstrap, never to establish
// that an existing nvm.sh is safe to source.
func PrepareBootstrapReview(input BootstrapInput) (BootstrapReview, error) {
	resolution := input.Resolution
	if resolution.Target.OS != inventory.OSMacOS || resolution.Target.Architecture != inventory.ArchitectureARM64 {
		return BootstrapReview{}, errors.New("review NVM bootstrap: macOS arm64 required")
	}
	normalized, err := profile.Normalize(resolution.Profile)
	if err != nil {
		return BootstrapReview{}, errors.New("review NVM bootstrap: invalid Profile")
	}
	lts := false
	for _, module := range normalized.Modules {
		if module.ID == profile.ModuleFrontendNode {
			lts = module.VersionPolicy.Strategy == profile.StrategyLTS
		}
	}
	if !lts {
		return BootstrapReview{}, errors.New("review NVM bootstrap: Frontend Node LTS Profile required")
	}
	lock, err := profileresolver.Resolve(resolution)
	if err != nil {
		return BootstrapReview{}, errors.New("review NVM bootstrap: invalid resolution snapshot")
	}
	node, err := resolvedNode(lock)
	if err != nil {
		return BootstrapReview{}, err
	}
	review := BootstrapReview{
		LockID: lock.ID, NodeVersion: node.Implementation.Version, NodeState: node.State,
		CreateFiles: []BootstrapFile{},
	}
	switch input.NVM.State {
	case nodejs.StateInstalled:
		if !known(input.NVM.Directory) {
			return BootstrapReview{}, errors.New("review NVM bootstrap: existing NVM directory is unknown")
		}
		review.PreserveExisting = true
	case nodejs.StateNotInstalled:
		if node.State != lockfile.StateInstallRequired || input.NVM.Loaded || known(input.NVM.Directory) ||
			known(input.NVM.DefaultAlias) || known(input.NVM.DefaultVersion) || hasNVMInstallation(resolution.Inventory) {
			return BootstrapReview{}, errors.New("review NVM bootstrap: missing NVM conflicts with observed installations or settings")
		}
		review.BootstrapVersion = nvmVersion
		review.CreateFiles = bootstrapFiles()
	default:
		return BootstrapReview{}, errors.New("review NVM bootstrap: NVM presence is unknown")
	}
	data, err := json.Marshal(review)
	if err != nil {
		return BootstrapReview{}, errors.New("review NVM bootstrap: encode review")
	}
	review.ID = digest(data)
	return review, nil
}

func known(value string) bool { return value != "" && value != "unknown" }

func hasNVMInstallation(current inventory.Inventory) bool {
	for _, tool := range current.Tools {
		for _, item := range tool.Installations {
			if item.Manager == string(nodejs.ManagerNVM) {
				return true
			}
		}
	}
	return false
}

func resolvedNode(lock lockfile.Lock) (lockfile.Item, error) {
	for _, item := range lock.Items {
		if item.Module != profile.ModuleFrontendNode || item.Capability != profileresolver.CapabilityFrontendNode {
			continue
		}
		impl := item.Implementation
		if impl == nil || impl.ToolID != "runtime.node" || impl.Manager != string(nodejs.ManagerNVM) ||
			impl.PackageKind != "runtime" || impl.PackageID != "node" ||
			!versioncore.ParseSemVer(impl.Version).Comparable || strings.ContainsAny(impl.Version, "-+") {
			return lockfile.Item{}, errors.New("review NVM bootstrap: resolved NVM Node release required")
		}
		for _, source := range lock.Sources {
			if source.ID == impl.SourceID && source.Kind == lockfile.SourceRuntimeCatalog &&
				source.URI == versiondata.OfficialEndpoints().NodeReleases {
				return item, nil
			}
		}
	}
	return lockfile.Item{}, errors.New("review NVM bootstrap: official Node release source required")
}

// VerifyBootstrapFiles checks an exact set of URI-to-body snapshots. Rebuild
// the review from current facts before using any expected hash or URI.
func VerifyBootstrapFiles(input BootstrapInput, review BootstrapReview, files map[string][]byte) error {
	expected, err := PrepareBootstrapReview(input)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(review, expected) {
		return errors.New("verify NVM bootstrap: review does not match current facts and pins")
	}
	return verifyFiles(expected.CreateFiles, files)
}

func verifyFiles(expected []BootstrapFile, files map[string][]byte) error {
	if len(files) != len(expected) {
		return errors.New("verify NVM bootstrap: unexpected file count")
	}
	for _, file := range expected {
		body, ok := files[file.URI]
		if !ok || len(body) != file.Bytes || digest(body) != file.Digest {
			return fmt.Errorf("verify NVM bootstrap: source, size or SHA-256 mismatch for %s", file.Name)
		}
	}
	return nil
}

func digest(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}
