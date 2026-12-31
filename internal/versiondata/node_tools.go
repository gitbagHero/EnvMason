package versiondata

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"

	versioncore "github.com/gitbagHero/EnvMason/internal/version"
)

const (
	registry   = "https://registry.npmjs.org/"
	nativePNPM = "@pnpm/exe.darwin-arm64"
)

type ToolSelection struct{ Corepack, PNPM bool }
type ToolSnapshot struct{ Corepack, PNPM, Native CacheEntry }

// ToolRelease contains integrity metadata only. It does not attest to a
// downloaded archive, installed binary, or successful lifecycle script.
type ToolRelease struct {
	NodeEngine  string    `json:"node_engine,omitempty"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	MetadataURL string    `json:"metadata_url"`
	Tarball     string    `json:"tarball"`
	Integrity   string    `json:"integrity"`
	FetchedAt   time.Time `json:"fetched_at"`
}

type registryPackage struct {
	Engines struct {
		Node string `json:"node"`
	} `json:"engines"`
	Name     string            `json:"name"`
	Version  string            `json:"version"`
	OS       []string          `json:"os"`
	CPU      []string          `json:"cpu"`
	Optional map[string]string `json:"optionalDependencies"`
	Dist     struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

func FetchToolSnapshot(ctx context.Context, choice ToolSelection) (ToolSnapshot, error) {
	client := installationClient()
	defer client.httpClient.CloseIdleConnections()
	return client.fetchToolSnapshot(ctx, choice)
}

// The same traversal defines both which endpoints may be contacted and
// which entries must be present when replaying a frozen snapshot.
func (c *Client) fetchToolSnapshot(ctx context.Context, choice ToolSelection) (ToolSnapshot, error) {
	var snapshot ToolSnapshot
	_, err := snapshot.releases(choice, c.now, func(uri string, entry *CacheEntry) error {
		body, at, err := c.fetch(ctx, sourceSpec{url: uri})
		if err != nil {
			return errors.New("Node tools: official metadata unavailable")
		}
		*entry = CacheEntry{Body: body, FetchedAt: at}
		return nil
	})
	if err != nil {
		return ToolSnapshot{}, err
	}
	return snapshot, nil
}

func (s ToolSnapshot) Releases(choice ToolSelection, now time.Time) ([]ToolRelease, error) {
	return s.releases(choice, func() time.Time { return now }, nil)
}

func (s *ToolSnapshot) releases(choice ToolSelection, now func() time.Time, fetch func(string, *CacheEntry) error) ([]ToolRelease, error) {
	result := []ToolRelease{}
	nativeVersion := ""
	for _, pkg := range []struct {
		name  string
		entry *CacheEntry
	}{{"corepack", &s.Corepack}, {"pnpm", &s.PNPM}, {nativePNPM, &s.Native}} {
		uri := registry + pkg.name + "/latest"
		selected := pkg.name == "corepack" && choice.Corepack || pkg.name == "pnpm" && choice.PNPM
		if pkg.name == nativePNPM {
			selected = nativeVersion != ""
			uri = registry + "@pnpm%2fexe.darwin-arm64/" + nativeVersion
		}
		if !selected {
			if pkg.entry.Body != nil || !pkg.entry.FetchedAt.IsZero() {
				return nil, errors.New("Node tools: unexpected metadata")
			}
			continue
		}
		if fetch != nil {
			if err := fetch(uri, pkg.entry); err != nil {
				return nil, err
			}
		}
		data, err := readToolPackage(*pkg.entry, pkg.name, now())
		if err != nil {
			return nil, err
		}
		if pkg.name == "pnpm" && versioncore.Compare(versioncore.ParseSemVer(data.Version), versioncore.ParseSemVer("12.0.0")) != versioncore.RelationLess {
			nativeVersion = data.Optional[nativePNPM]
			if nativeVersion != data.Version {
				return nil, errors.New("Node tools: exact darwin-arm64 dependency required")
			}
		}
		if pkg.name == nativePNPM && (data.Version != nativeVersion || !slices.Equal(data.OS, []string{"darwin"}) || !slices.Equal(data.CPU, []string{"arm64"})) {
			return nil, errors.New("Node tools: native pnpm platform or version mismatch")
		}
		result = append(result, ToolRelease{NodeEngine: data.Engines.Node, Name: data.Name, Version: data.Version, MetadataURL: uri, Tarball: data.Dist.Tarball, Integrity: data.Dist.Integrity, FetchedAt: pkg.entry.FetchedAt.UTC()})
	}
	return result, nil
}

func readToolPackage(entry CacheEntry, name string, now time.Time) (registryPackage, error) {
	if entry.FetchedAt.IsZero() || now.Before(entry.FetchedAt) || !now.Before(entry.FetchedAt.Add(nodeReleaseTTL)) {
		return registryPackage{}, errors.New("Node tools: stale or future metadata")
	}
	var pkg registryPackage
	if !boundedMetadata(entry.Body) || decodeJSON(entry.Body, &pkg) != nil || pkg.Name != name {
		return registryPackage{}, errors.New("Node tools: invalid package metadata")
	}
	v := versioncore.ParseSemVer(pkg.Version)
	if !v.Comparable || v.Normalized != pkg.Version || strings.ContainsAny(pkg.Version, "-+") {
		return registryPackage{}, errors.New("Node tools: exact release required")
	}
	_, basename, scoped := strings.Cut(name, "/")
	if !scoped {
		basename = name
	}
	if pkg.Dist.Tarball != registry+name+"/-/"+basename+"-"+pkg.Version+".tgz" {
		return registryPackage{}, errors.New("Node tools: unexpected archive source")
	}
	raw, ok := strings.CutPrefix(pkg.Dist.Integrity, "sha512-")
	hash, err := base64.StdEncoding.Strict().DecodeString(raw)
	if !ok || err != nil || len(hash) != 64 || base64.StdEncoding.EncodeToString(hash) != raw {
		return registryPackage{}, errors.New("Node tools: canonical SHA-512 integrity required")
	}
	return pkg, nil
}
