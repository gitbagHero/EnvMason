//go:build unix

package frontendinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPreviewStages(t *testing.T) {
	for _, mode := range []string{"ok", "destination drift", "expired", "conflict", "existing", "metadata changed", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			i, tools, files := toolFixture(t)
			home := testHome(t)
			at := i.ObservedAt
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch mode {
			case "existing":
				loc := BootstrapLocation{Home: home}
				createMergeFixture(t, loc, true, true)
				i.Discovery = discoverMerge(t, i, loc, "v20.19.0")
			case "conflict":
				i = withTargetTools(i)
				i.Discovery.PackageManagers[1].Version = "99.0.0"
			case "metadata changed":
				tools.PNPM.Body = nil
			case "cancelled":
				cancel()
			}
			packages, bootstrap := 0, 0
			client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
				if bootstrap != 3 {
					t.Fatal("download started before NVM preflight")
				}
				if req.URL.Host == "nodejs.org" {
					return nodeFileResponse(req), nil
				}
				body := files[packages]
				packages++
				if packages == 3 {
					if mode == "destination drift" {
						if err := os.Mkdir(filepath.Join(home, ".nvm"), 0700); err != nil {
							t.Fatal(err)
						}
					}
					if mode == "expired" {
						at = at.Add(30 * time.Minute)
					}
				}
				return &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}
			result, err := preparePreview(ctx, i, tools, BootstrapLocation{Home: home}, client, func() time.Time { return at }, bootstrapFiles(), func(context.Context, BootstrapFile) error { bootstrap++; return nil })
			if mode == "ok" {
				if err != nil || result.Confirmable || result.Executable || result.ActionCount != 4 || result.UnknownDownloads != 0 ||
					result.KnownBytes != 154222+int64(len(testDistribution))+int64(len(files[0])+len(files[1])+len(files[2])) || result.Tools.RuntimeReviewID != result.Runtime.ID ||
					result.Packages.RuntimePlanID != result.Node.ID || result.BootstrapCheck.PlanID != result.Runtime.Bootstrap.ID ||
					result.Node.DefaultImpact != DefaultCreated {
					t.Fatalf("invalid combined review: %v", err)
				}
				data, err := json.Marshal(result)
				if err != nil || strings.Contains(string(data), home) {
					t.Fatal("unsafe output")
				}
			} else if mode == "existing" {
				if err != nil || packages+bootstrap != 0 || result.ActionCount != 0 || result.KnownBytes != 0 || result.UnknownDownloads != 0 {
					t.Fatalf("repeated actions: %v", err)
				}
			} else {
				if err == nil || !reflect.DeepEqual(result, Preview{}) || strings.Contains(err.Error(), home) {
					t.Fatal("unsafe partial output")
				}
				if mode != "destination drift" && mode != "expired" && packages+bootstrap != 0 {
					t.Fatal("network on invalid input")
				}
			}
		})
	}
}
