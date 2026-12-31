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
	if manifest.Engines.Node != release.NodeEngine {
		return "", errors.New("tool archive: Node engine differs from registry")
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

// SupportsNode only accepts the stable release predicates used by these
// tools. An unsupported branch invalidates the entire expression.
func (r ToolRelease) SupportsNode(target string) bool {
	node := versioncore.ParseSemVer(target)
	if !node.Comparable || target != node.Normalized || strings.ContainsAny(target, "-+") || len(r.NodeEngine) > 256 {
		return false
	}
	if r.NodeEngine == "" {
		return r.Name == nativePNPM
	}
	match := false
	for _, predicate := range strings.Split(r.NodeEngine, "||") {
		predicate = strings.Trim(predicate, " ")
		floor, caret := strings.CutPrefix(predicate, "^")
		if !caret {
			var ok bool
			floor, ok = strings.CutPrefix(predicate, ">=")
			if !ok {
				return false
			}
			if !strings.Contains(floor, ".") {
				floor += ".0.0"
			}
		}
		bound := versioncore.ParseSemVer(floor)
		if !bound.Comparable || floor != bound.Normalized || strings.ContainsAny(floor, "-+") {
			return false
		}
		major, _, _ := strings.Cut(floor, ".")
		if caret && major == "0" {
			return false
		}
		if caret && !strings.HasPrefix(target, major+".") {
			continue
		}
		switch versioncore.Compare(node, bound) {
		case versioncore.RelationEqual, versioncore.RelationGreater:
			match = true
		}
	}
	return match
}
