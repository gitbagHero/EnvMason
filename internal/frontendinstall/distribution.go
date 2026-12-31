package frontendinstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gitbagHero/EnvMason/internal/plan"
	versioncore "github.com/gitbagHero/EnvMason/internal/version"
)

const (
	maxChecksums   = 256 << 10
	maxNodeArchive = 128 << 20
)

// withDistribution adds evidence to a freshly built preview and derives a
// new ID. No file is cached, unpacked or passed to an installer.
func withDistribution(ctx context.Context, client *http.Client, value RuntimePlan, now func() time.Time) (RuntimePlan, error) {
	if len(value.Actions) == 0 {
		return value, nil
	}
	if len(value.Actions) != 1 || !now().Before(value.ExpiresAt) {
		return RuntimePlan{}, errors.New("Node archive: invalid plan window or action count")
	}
	action := value.Actions[0]
	version := versioncore.ParseSemVer(action.TargetVersion)
	if !version.Comparable || version.Normalized != action.TargetVersion || strings.ContainsAny(action.TargetVersion, "-+") ||
		action.ToolID != "runtime.node" || action.Download.State != "unknown" {
		return RuntimePlan{}, errors.New("Node archive: invalid target")
	}
	base := "https://nodejs.org/dist/v" + action.TargetVersion + "/"
	name := "node-v" + action.TargetVersion + "-darwin-arm64.tar.xz"
	manifestURL := base + "SHASUMS256.txt"
	var manifest bytes.Buffer
	if _, err := readNodeFile(ctx, client, manifestURL, maxChecksums, &manifest); err != nil {
		return RuntimePlan{}, err
	}
	expected, err := distributionDigest(manifest.Bytes(), name)
	if err != nil {
		return RuntimePlan{}, err
	}
	if !now().Before(value.ExpiresAt) {
		return RuntimePlan{}, errors.New("Node archive: plan expired")
	}
	hasher := sha256.New()
	size, err := readNodeFile(ctx, client, base+name, maxNodeArchive, hasher)
	if err != nil {
		return RuntimePlan{}, err
	}
	if expected != "sha256:"+hex.EncodeToString(hasher.Sum(nil)) {
		return RuntimePlan{}, errors.New("Node archive: SHA-256 mismatch")
	}
	if !now().Before(value.ExpiresAt) || ctx.Err() != nil {
		return RuntimePlan{}, errors.New("Node archive: plan expired or cancelled")
	}
	action.Preconditions = append(slices.Clone(action.Preconditions),
		plan.Check{Kind: "checksum_manifest_sha256", Subject: manifestURL, Expected: digest(manifest.Bytes())},
		plan.Check{Kind: "download_sha256", Subject: base + name, Expected: expected})
	action.Download = plan.Download{State: "known", Bytes: &size}
	value.Actions = []plan.Action{action}
	return sealRuntimePlan(value)
}

func distributionDigest(data []byte, filename string) (string, error) {
	var match string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return "", errors.New("Node archive: invalid checksum line")
		}
		if fields[1] != filename {
			continue
		}
		raw, err := hex.DecodeString(fields[0])
		if err != nil || len(raw) != sha256.Size || fields[0] != hex.EncodeToString(raw) || match != "" {
			return "", errors.New("Node archive: invalid or duplicate SHA-256")
		}
		match = "sha256:" + fields[0]
	}
	if match == "" {
		return "", errors.New("Node archive: missing darwin-arm64 SHA-256")
	}
	return match, nil
}

func readNodeFile(ctx context.Context, client *http.Client, uri string, limit int64, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return 0, errors.New("Node archive: invalid request")
	}
	response, err := client.Do(req)
	if err != nil {
		return 0, errors.New("Node archive: download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > limit || response.Header.Get("Content-Encoding") != "" {
		return 0, errors.New("Node archive: invalid response")
	}
	size, err := io.Copy(w, io.LimitReader(response.Body, limit+1))
	if err != nil || size == 0 || size > limit || (response.ContentLength >= 0 && size != response.ContentLength) {
		return 0, errors.New("Node archive: invalid response size")
	}
	return size, nil
}
