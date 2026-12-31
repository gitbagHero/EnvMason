package frontendinstall

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

type ToolReview struct {
	ID              string                    `json:"id"`
	RuntimeReviewID string                    `json:"runtime_review_id"`
	Lock            lockfile.Lock             `json:"lock"`
	Releases        []versiondata.ToolRelease `json:"releases"`
}

func toolSelection(value profile.Profile) (versiondata.ToolSelection, error) {
	normalized, err := profile.Normalize(value)
	if err == nil {
		for _, module := range normalized.Modules {
			if module.ID == profile.ModuleFrontendNode && module.VersionPolicy.Strategy == profile.StrategyLTS {
				return versiondata.ToolSelection{Corepack: *module.Options.Corepack, PNPM: *module.Options.PNPM}, nil
			}
		}
	}
	return versiondata.ToolSelection{}, errors.New("Node tools: Frontend Node LTS profile required")
}

func FetchSelectedTools(ctx context.Context, value profile.Profile) (versiondata.ToolSnapshot, error) {
	selection, err := toolSelection(value)
	if err != nil {
		return versiondata.ToolSnapshot{}, err
	}
	return versiondata.FetchToolSnapshot(ctx, selection)
}

// ReviewTools extends the runtime catalog only after independently checking
// that the same Profile, runtime, selections and sources are still current.
func ReviewTools(input RuntimeInput, review RuntimeReview, tools versiondata.ToolSnapshot, now time.Time) (ToolReview, error) {
	current, err := PrepareRuntime(input, now)
	if err != nil || !reflect.DeepEqual(current, review) {
		return ToolReview{}, errors.New("Node tools: stale or altered runtime review")
	}
	selection, err := toolSelection(input.Profile)
	if err != nil {
		return ToolReview{}, err
	}
	releases, err := tools.Releases(selection, now)
	if err != nil {
		return ToolReview{}, err
	}
	catalog, err := NodeCatalog(input.Snapshot, now)
	if err != nil {
		return ToolReview{}, err
	}
	for _, release := range releases {
		if !release.SupportsNode(current.Bootstrap.Review.NodeVersion) {
			return ToolReview{}, errors.New("Node tools: unsupported or incompatible Node engine for " + release.Name)
		}
		id, body := "pnpm-darwin-arm64", tools.Native.Body
		var capability, toolID string
		switch release.Name {
		case "corepack":
			id, body, capability, toolID = "corepack", tools.Corepack.Body, profileresolver.CapabilityFrontendCorepack, plan.NodeToolCorepack
		case "pnpm":
			id, body, capability, toolID = "pnpm", tools.PNPM.Body, profileresolver.CapabilityFrontendPNPM, plan.NodeToolPNPM
		}
		catalog.Sources = append(catalog.Sources, lockfile.Source{ID: id, Kind: lockfile.SourcePackageCatalog, URI: release.MetadataURL, SnapshotAt: release.FetchedAt, Digest: digest(body)})
		if capability == "" {
			continue
		}
		catalog.Entries = append(catalog.Entries, profileresolver.CatalogEntry{
			Capability: capability, Channel: profileresolver.ChannelStable,
			Implementation: lockfile.Implementation{ToolID: toolID, Manager: "nvm", PackageID: id, PackageKind: "runtime", Version: release.Version, SourceID: id,
				Conditions: lockfile.Conditions{OS: inventory.OSMacOS, Architectures: []inventory.Architecture{inventory.ArchitectureARM64}}},
		})
	}
	resolution, _, err := runtimeResolution(input, catalog)
	if err != nil {
		return ToolReview{}, err
	}
	lock, err := profileresolver.Resolve(resolution)
	if err != nil {
		return ToolReview{}, errors.New("Node tools: invalid or newer-than-inventory snapshot")
	}
	result := ToolReview{RuntimeReviewID: current.ID, Lock: lock, Releases: releases}
	data, err := json.Marshal(result)
	if err != nil {
		return ToolReview{}, errors.New("Node tools: invalid review")
	}
	result.ID = digest(data)
	return result, nil
}
