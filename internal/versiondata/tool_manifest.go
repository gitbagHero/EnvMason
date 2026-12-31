package versiondata

import (
	"errors"
	"slices"
	"strings"

	versioncore "github.com/gitbagHero/EnvMason/internal/version"
)

// ToolEntrypoint checks the archive's own manifest, independent of registry
// metadata. Only the selected command is in scope, never the other bin links.
func ToolEntrypoint(release ToolRelease, body []byte) (string, error) {
	var manifest struct {
		registryPackage
		Bin map[string]string `json:"bin"`
	}
	if !boundedMetadata(body) || decodeJSON(body, &manifest) != nil || manifest.Name != release.Name || manifest.Version != release.Version {
		return "", errors.New("tool archive: package identity mismatch")
	}
	var entry string
	switch release.Name {
	case "corepack":
		entry = "dist/corepack.js"
	case "pnpm":
		entry = "bin/pnpm.cjs"
		if versioncore.Compare(versioncore.ParseSemVer(release.Version), versioncore.ParseSemVer("12.0.0")) != versioncore.RelationLess {
			if manifest.Optional[nativePNPM] != release.Version {
				return "", errors.New("tool archive: invalid native dependency")
			}
			entry = "pnpm"
		}
	case nativePNPM:
		if !slices.Equal(manifest.OS, []string{"darwin"}) || !slices.Equal(manifest.CPU, []string{"arm64"}) {
			return "", errors.New("tool archive: invalid platform")
		}
		return "pnpm", nil
	default:
		return "", errors.New("tool archive: unsupported package")
	}
	if strings.TrimPrefix(manifest.Bin[release.Name], "./") != entry {
		return "", errors.New("tool archive: unexpected command entry")
	}
	return entry, nil
}
