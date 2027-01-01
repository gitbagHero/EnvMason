//go:build darwin && envmason_live_i22

package frontendinstall

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

// This opt-in test uses official metadata and real package bytes, but an
// empty fixture home and isolated search path. It has no apply mode.
func TestI22OnlinePreview(t *testing.T) {
	if os.Getenv("ENVMASON_I22_PREVIEW") != "1" {
		t.Skip("I22 online preview disabled")
	}
	value, err := profile.DecodeYAML([]byte("schema_version: 0.1.0\nname: frontend-node\nmodules:\n  - id: frontend_node\n    options:\n      browser_testing: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	home := testHome(t)
	node, err := versiondata.FetchNodeSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := FetchSelectedTools(ctx, value)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	request := nodejs.Request{
		Home: home, WorkingDirectory: home, PathDirectories: []string{home}, CollectedAt: at, ProcessArchitecture: inventory.ArchitectureARM64,
	}
	discovery, err := nodejs.Discover(ctx, request)
	if err != nil {
		t.Fatal("isolated Node discovery failed")
	}
	input := RuntimeInput{ObservedAt: at, Target: lockfile.Target{OS: inventory.OSMacOS, OSVersion: "15.6.1", Architecture: inventory.ArchitectureARM64},
		Profile: value, Discovery: discovery, Snapshot: node}
	preview, err := PreparePreview(ctx, input, tools, BootstrapLocation{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if preview.ActionCount != 4 || preview.UnknownDownloads != 0 || preview.Node.DefaultImpact != DefaultCreated ||
		preview.Confirmable || preview.Executable || preview.BootstrapCheck.VerifiedFiles != 3 ||
		preview.Tools.Lock.Summary.InstallRequired != 4 {
		t.Fatal("unexpected online preview")
	}
	request.CollectedAt = time.Now().UTC()
	input.ObservedAt = request.CollectedAt
	input.Discovery, err = nodejs.Discover(ctx, request)
	if err != nil {
		t.Fatal("isolated rediscovery failed")
	}
	stage, err := ReviewNextStage(ctx, input, tools, BootstrapLocation{Home: home}, preview, preview.ID)
	if err != nil || stage.Stage != StageBootstrap || len(stage.Actions) != 1 || stage.Executable || stage.Confirmable {
		t.Fatalf("unexpected first stage: %v", err)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal("unexpected fixture change")
	}
	data, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("I22_PREVIEW %s", data)
}
