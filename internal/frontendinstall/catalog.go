package frontendinstall

import (
	"time"

	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

// NodeCatalog represents bundled npm, not a request to install it globally.
// Corepack and pnpm remain unresolved until separately evidenced.
func NodeCatalog(snapshot versiondata.NodeSnapshot, now time.Time) (profileresolver.Catalog, error) {
	selected, err := snapshot.MacARM64LTS(now)
	if err != nil {
		return profileresolver.Catalog{}, err
	}
	endpoints := versiondata.OfficialEndpoints()
	entry := func(capability, channel, tool, pkg, version string) profileresolver.CatalogEntry {
		return profileresolver.CatalogEntry{
			Capability: capability, Channel: channel,
			Implementation: lockfile.Implementation{
				ToolID: tool, Manager: "nvm", PackageKind: "runtime", PackageID: pkg, Version: version, SourceID: "node-releases",
				Conditions: lockfile.Conditions{OS: inventory.OSMacOS, Architectures: []inventory.Architecture{inventory.ArchitectureARM64}},
			},
		}
	}
	return profileresolver.Catalog{
		Sources: []lockfile.Source{
			{ID: "node-releases", Kind: lockfile.SourceRuntimeCatalog, URI: endpoints.NodeReleases, SnapshotAt: snapshot.Releases.FetchedAt.UTC(), Digest: digest(snapshot.Releases.Body)},
			{ID: "node-schedule", Kind: lockfile.SourceRuntimeCatalog, URI: endpoints.NodeSchedule, SnapshotAt: snapshot.Schedule.FetchedAt.UTC(), Digest: digest(snapshot.Schedule.Body)},
		},
		Entries: []profileresolver.CatalogEntry{
			entry(profileresolver.CapabilityFrontendNode, profileresolver.ChannelLTS, "runtime.node", "node", selected.Version),
			entry(profileresolver.CapabilityFrontendNPM, profileresolver.ChannelStable, "ecosystem.npm", "npm", selected.NPM),
		},
	}, nil
}
