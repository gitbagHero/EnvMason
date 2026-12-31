package versiondata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	versioncore "github.com/gitbagHero/EnvMason/internal/version"
)

const (
	nodeReleaseTTL  = 6 * time.Hour
	nodeScheduleTTL = 24 * time.Hour
)

// NodeSnapshot holds the two unmodified official responses. Fetch times and
// raw bytes are needed to bind a later Lock to exactly the reviewed data.
type NodeSnapshot struct {
	Releases CacheEntry
	Schedule CacheEntry
}

type NodeDistribution struct {
	Version string
	NPM     string
}

// FetchNodeSnapshot fetches only Node metadata, without cache fallback,
// inherited proxy credentials or redirects.
func FetchNodeSnapshot(ctx context.Context) (NodeSnapshot, error) {
	client := installationClient()
	defer client.httpClient.CloseIdleConnections()
	return client.fetchNodeSnapshot(ctx)
}

func installationClient() *Client {
	return NewClient(Config{HTTPClient: InstallationHTTPClient(), Timeout: 30 * time.Second})
}

// InstallationHTTPClient keeps the same direct, bounded transport for both
// metadata and artifacts. Leave part of the request budget for the body.
func InstallationHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DisableCompression: true, MaxResponseHeaderBytes: 64 << 10,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *Client) fetchNodeSnapshot(ctx context.Context) (NodeSnapshot, error) {
	endpoints := OfficialEndpoints()
	var result NodeSnapshot
	for _, item := range []struct {
		label, uri string
		entry      *CacheEntry
	}{{"release index", endpoints.NodeReleases, &result.Releases}, {"schedule", endpoints.NodeSchedule, &result.Schedule}} {
		data, at, err := c.fetch(ctx, sourceSpec{url: item.uri})
		if err != nil {
			return NodeSnapshot{}, errors.New("fetch Node installation metadata: official " + item.label + " unavailable")
		}
		*item.entry = CacheEntry{Body: data, FetchedAt: at}
	}
	return result, nil
}

type distributionRecord struct {
	Version string          `json:"version"`
	NPM     string          `json:"npm"`
	LTS     json.RawMessage `json:"lts"`
	Files   []string        `json:"files"`
	Date    string          `json:"date"`
}

// MacARM64LTS selects the highest stable LTS release before checking its
// archive and lifecycle. Never silently downgrade when those checks fail.
func (s NodeSnapshot) MacARM64LTS(now time.Time) (NodeDistribution, error) {
	for _, source := range []struct {
		data CacheEntry
		ttl  time.Duration
	}{{s.Releases, nodeReleaseTTL}, {s.Schedule, nodeScheduleTTL}} {
		at := source.data.FetchedAt
		if at.IsZero() || now.Before(at) || !now.Before(at.Add(source.ttl)) {
			return NodeDistribution{}, errors.New("Node installation metadata: stale or future source")
		}
		if !boundedMetadata(source.data.Body) {
			return NodeDistribution{}, errors.New("Node installation metadata: oversized or ambiguous document")
		}
	}
	var releases []distributionRecord
	if decodeJSON(s.Releases.Body, &releases) != nil || len(releases) == 0 {
		return NodeDistribution{}, errors.New("Node installation metadata: invalid release index")
	}
	var selected distributionRecord
	var codename string
	var best versioncore.Value
	seen := make(map[string]bool)
	for _, row := range releases {
		if seen[row.Version] {
			return NodeDistribution{}, errors.New("Node installation metadata: duplicate release")
		}
		seen[row.Version] = true
		if string(row.LTS) == "false" {
			continue
		}
		var name string
		if json.Unmarshal(row.LTS, &name) != nil || name == "" {
			return NodeDistribution{}, errors.New("Node installation metadata: invalid LTS marker")
		}
		v := versioncore.ParseSemVer(row.Version)
		if !v.Comparable || row.Version != "v"+v.Normalized {
			return NodeDistribution{}, errors.New("Node installation metadata: invalid release version")
		}
		if strings.ContainsAny(v.Normalized, "-+") {
			continue
		}
		if !best.Comparable || versioncore.Compare(v, best) == versioncore.RelationGreater {
			best = v
			selected = row
			codename = name
		}
	}
	if !best.Comparable || !slices.Contains(selected.Files, "osx-arm64-tar") {
		return NodeDistribution{}, errors.New("Node installation metadata: latest LTS macOS arm64 archive required")
	}
	npm := versioncore.ParseSemVer(selected.NPM)
	if !npm.Comparable || npm.Normalized != selected.NPM || strings.ContainsAny(selected.NPM, "-+") {
		return NodeDistribution{}, errors.New("Node installation metadata: invalid bundled npm")
	}
	releaseDate, err := time.Parse(time.DateOnly, selected.Date)
	if err != nil || releaseDate.After(s.Releases.FetchedAt) {
		return NodeDistribution{}, errors.New("Node installation metadata: invalid release date")
	}
	major, _, _ := strings.Cut(best.Normalized, ".")
	line, err := strconv.Atoi(major)
	var lifecycle NodeData
	parseNodeSchedule(s.Schedule.Body, FreshnessFresh, now.UTC(), &lifecycle)
	var schedule map[string]nodeScheduleEntry
	if err != nil || decodeJSON(s.Schedule.Body, &schedule) != nil {
		return NodeDistribution{}, errors.New("Node installation metadata: invalid release identity")
	}
	ltsDate, err := time.Parse(time.DateOnly, schedule["v"+major].LTS)
	if err != nil || releaseDate.Before(ltsDate) {
		return NodeDistribution{}, errors.New("Node installation metadata: selected release predates LTS")
	}
	found := false
	for _, entry := range lifecycle.Lifecycle {
		if entry.Major != line {
			continue
		}
		if found || entry.State != LifecycleLTS || entry.Codename != codename {
			return NodeDistribution{}, errors.New("Node installation metadata: inconsistent LTS schedule")
		}
		found = true
	}
	if found {
		return NodeDistribution{Version: best.Normalized, NPM: selected.NPM}, nil
	}
	return NodeDistribution{}, errors.New("Node installation metadata: release has no matching supported LTS schedule")
}

// A second key (including case aliases accepted by encoding/json) must not
// silently replace a version, archive list or lifecycle date.
func uniqueJSONKeys(dec *json.Decoder, depth int) bool {
	if depth > 16 {
		return false
	}
	token, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	keys := map[string]bool{}
	for dec.More() {
		if delim == '{' {
			k, err := dec.Token()
			key, ok := k.(string)
			if err != nil || !ok {
				return false
			}
			key = strings.ToLower(key)
			if keys[key] {
				return false
			}
			keys[key] = true
		}
		if !uniqueJSONKeys(dec, depth+1) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

func boundedMetadata(body []byte) bool {
	return len(body) <= maxResponse && uniqueJSONKeys(json.NewDecoder(bytes.NewReader(body)), 0)
}
