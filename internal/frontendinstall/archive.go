package frontendinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"debug/macho"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

const (
	maxArchive  = 64 << 20
	maxExpanded = 128 << 20
	maxManifest = 256 << 10
	maxMembers  = 4096
)

type VerifiedArchive struct {
	Package     string `json:"package"`
	Bytes       int    `json:"bytes"`
	Entry       string `json:"entry"`
	EntryDigest string `json:"entry_digest"`
}

type ArchiveReview struct {
	ToolReviewID string            `json:"tool_review_id"`
	Archives     []VerifiedArchive `json:"archives"`
}

// CheckToolArchives returns evidence only. No member is extracted or executed.
func CheckToolArchives(ctx context.Context, input RuntimeInput, runtime RuntimeReview, tools versiondata.ToolSnapshot, review ToolReview) (ArchiveReview, error) {
	client := bootstrapClient()
	defer client.CloseIdleConnections()
	return checkToolArchives(ctx, input, runtime, tools, review, client, time.Now)
}

func checkToolArchives(ctx context.Context, input RuntimeInput, runtime RuntimeReview, tools versiondata.ToolSnapshot, review ToolReview, client *http.Client, now func() time.Time) (ArchiveReview, error) {
	current, err := ReviewTools(input, runtime, tools, now())
	if err != nil || !reflect.DeepEqual(current, review) {
		return ArchiveReview{}, errors.New("tool archives: review mismatch")
	}
	needed, err := missingTools(current.Lock)
	if err != nil {
		return ArchiveReview{}, err
	}
	result := ArchiveReview{ToolReviewID: current.ID, Archives: []VerifiedArchive{}}
	for _, release := range current.Releases {
		if !needed[release.Name] && !(release.Name == "@pnpm/exe.darwin-arm64" && needed["pnpm"]) {
			continue
		}
		if !now().Before(runtime.Bootstrap.ExpiresAt) {
			return ArchiveReview{}, errors.New("tool archives: expired plan")
		}
		file, err := downloadArchive(ctx, client, release)
		if err != nil {
			return ArchiveReview{}, err
		}
		result.Archives = append(result.Archives, file)
	}
	if err := ctx.Err(); err != nil {
		return ArchiveReview{}, err
	}
	final, err := ReviewTools(input, runtime, tools, now())
	if err != nil || !reflect.DeepEqual(final, current) {
		return ArchiveReview{}, errors.New("tool archives: review changed during download")
	}
	return result, nil
}

func downloadArchive(ctx context.Context, client *http.Client, release versiondata.ToolRelease) (VerifiedArchive, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, release.Tarball, nil)
	if err != nil {
		return VerifiedArchive{}, errors.New("tool archive: invalid source")
	}
	response, err := client.Do(req)
	if err != nil {
		return VerifiedArchive{}, errors.New("tool archive: download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxArchive || response.Header.Get("Content-Encoding") != "" {
		return VerifiedArchive{}, errors.New("tool archive: invalid response")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxArchive+1))
	if err != nil || len(data) > maxArchive || (response.ContentLength >= 0 && int64(len(data)) != response.ContentLength) {
		return VerifiedArchive{}, errors.New("tool archive: size mismatch")
	}
	return verifyArchive(ctx, release, data)
}

var errArchive = errors.New("tool archive: invalid or unsafe content")

func verifyArchive(ctx context.Context, release versiondata.ToolRelease, data []byte) (VerifiedArchive, error) {
	hash := sha512.Sum512(data)
	if "sha512-"+base64.StdEncoding.EncodeToString(hash[:]) != release.Integrity {
		return VerifiedArchive{}, errors.New("tool archive: SHA-512 mismatch")
	}
	source := bytes.NewReader(data)
	zipped, err := gzip.NewReader(source)
	if err != nil {
		return VerifiedArchive{}, errArchive
	}
	defer zipped.Close()
	zipped.Multistream(false)
	limited := &io.LimitedReader{R: zipped, N: maxExpanded + 1}
	reader := tar.NewReader(limited)
	var manifest []byte
	entries := map[string]string{}
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return VerifiedArchive{}, err
		}
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil || len(seen) >= maxMembers || header.Typeflag != tar.TypeReg || header.Size < 0 || header.Size > maxExpanded || header.Mode&07000 != 0 {
			return VerifiedArchive{}, errArchive
		}
		name, ok := strings.CutPrefix(header.Name, "package/")
		key := strings.ToLower(name)
		if !ok || name == "" || path.Clean(name) != name || path.IsAbs(name) || name == "." || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || seen[key] {
			return VerifiedArchive{}, errArchive
		}
		seen[key] = true
		switch name {
		case "package.json":
			if header.Size > maxManifest {
				return VerifiedArchive{}, errArchive
			}
			manifest, err = io.ReadAll(reader)
			if err != nil {
				return VerifiedArchive{}, errArchive
			}
		case "dist/corepack.js", "pnpm", "bin/pnpm.cjs":
			if header.Size <= 0 || header.Mode&0100 == 0 {
				return VerifiedArchive{}, errArchive
			}
			body, err := io.ReadAll(reader)
			if err != nil {
				return VerifiedArchive{}, errArchive
			}
			if release.Name == "@pnpm/exe.darwin-arm64" && name == "pnpm" && !arm64Executable(body) {
				return VerifiedArchive{}, errArchive
			}
			entries[name] = digest(body)
		}
	}
	// Consume gzip CRC and zero padding, rejecting a second stream or trailer.
	var padding [4096]byte
	for {
		n, err := limited.Read(padding[:])
		if !allZero(padding[:n]) {
			return VerifiedArchive{}, errArchive
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return VerifiedArchive{}, errArchive
		}
	}
	if limited.N <= 0 || source.Len() != 0 {
		return VerifiedArchive{}, errArchive
	}
	entry, err := versiondata.ToolEntrypoint(release, manifest)
	if err != nil || entries[entry] == "" {
		return VerifiedArchive{}, errArchive
	}
	return VerifiedArchive{Package: release.Name, Bytes: len(data), Entry: entry, EntryDigest: entries[entry]}, nil
}
func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// Check the thin Mach-O header only. Signature and launch checks are not
// implied by an architecture match.
func arm64Executable(b []byte) bool {
	return len(b) >= 32 && binary.LittleEndian.Uint32(b) == macho.Magic64 &&
		macho.Cpu(binary.LittleEndian.Uint32(b[4:])) == macho.CpuArm64 && macho.Type(binary.LittleEndian.Uint32(b[12:])) == macho.TypeExec
}
