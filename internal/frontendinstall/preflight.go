package frontendinstall

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

// BootstrapLocation is private discovery input, never part of a review.
type BootstrapLocation struct {
	Home          string `json:"-"`
	NVMDir        string `json:"-"`
	XDGConfigHome string `json:"-"`
}

// BootstrapPreflight records only what was checked. No download, path or
// authorization survives this read-only check.
type BootstrapPreflight struct {
	PlanID        string `json:"plan_id"`
	VerifiedFiles int    `json:"verified_files"`
	VerifiedBytes int    `json:"verified_bytes"`
}

func PreflightBootstrap(ctx context.Context, input BootstrapInput, value BootstrapPlan, location BootstrapLocation) (BootstrapPreflight, error) {
	client := bootstrapClient()
	defer client.CloseIdleConnections()
	return preflightBootstrap(ctx, input, value, location, time.Now, func(ctx context.Context, file BootstrapFile) error {
		return checkDownload(ctx, client, file)
	})
}

func bootstrapClient() *http.Client {
	return versiondata.InstallationHTTPClient()
}

func preflightBootstrap(ctx context.Context, input BootstrapInput, value BootstrapPlan, location BootstrapLocation,
	now func() time.Time, check func(context.Context, BootstrapFile) error) (BootstrapPreflight, error) {
	if err := ctx.Err(); err != nil {
		return BootstrapPreflight{}, err
	}
	if _, err := RenderBootstrapPlan(input, value, now()); err != nil {
		return BootstrapPreflight{}, err
	}
	result := BootstrapPreflight{PlanID: value.ID}
	if value.Review.PreserveExisting {
		return result, nil
	}

	home, err := inspectDestination(location)
	if err != nil {
		return BootstrapPreflight{}, err
	}
	// Never take a URL from the caller, even after comparing the review.
	for _, file := range bootstrapFiles() {
		if err := ctx.Err(); err != nil {
			return BootstrapPreflight{}, err
		}
		if !now().Before(value.ExpiresAt) {
			return BootstrapPreflight{}, errors.New("NVM preflight: plan expired")
		}
		if err := check(ctx, file); err != nil {
			return BootstrapPreflight{}, err
		}
		result.VerifiedFiles++
		result.VerifiedBytes += file.Bytes
	}
	if err := ctx.Err(); err != nil {
		return BootstrapPreflight{}, err
	}
	current, err := inspectDestination(location)
	if err != nil || !os.SameFile(home, current) {
		return BootstrapPreflight{}, errors.New("NVM preflight: destination changed during download")
	}
	if _, err := RenderBootstrapPlan(input, value, now()); err != nil {
		return BootstrapPreflight{}, err
	}
	return result, nil
}

// This is a snapshot, not permission to write. A future writer must repeat
// the checks and create exclusively without following symlinks.
func inspectDestination(location BootstrapLocation) (os.FileInfo, error) {
	info, err := inspectHome(location)
	if err != nil {
		return nil, err
	}
	if _, err = os.Lstat(filepath.Join(location.Home, ".nvm")); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("NVM preflight: destination must be absent")
	}
	return info, nil
}

func inspectHome(location BootstrapLocation) (os.FileInfo, error) {
	home := location.Home
	if location.NVMDir != "" || location.XDGConfigHome != "" || !filepath.IsAbs(home) ||
		filepath.Clean(home) != home || filepath.Dir(home) == home {
		return nil, errors.New("NVM preflight: default home destination required")
	}
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil || canonical != home {
		return nil, errors.New("NVM preflight: unsafe home path")
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || !safeHome(info) {
		return nil, errors.New("NVM preflight: unsafe home directory")
	}
	return info, nil
}

func checkDownload(ctx context.Context, client *http.Client, file BootstrapFile) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.URI, nil)
	if err != nil {
		return errors.New("NVM preflight: invalid pinned request")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("NVM preflight: download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" ||
		(resp.ContentLength >= 0 && resp.ContentLength != int64(file.Bytes)) {
		return errors.New("NVM preflight: unexpected HTTP status, encoding or size")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(file.Bytes)+1))
	if err != nil {
		return errors.New("NVM preflight: incomplete download")
	}
	return verifyFiles([]BootstrapFile{file}, map[string][]byte{file.URI: body})
}
