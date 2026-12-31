package frontendinstall

import (
	"bytes"
	"context"
	"debug/macho"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

func toolFixture(t *testing.T) (RuntimeInput, versiondata.ToolSnapshot, [][]byte) {
	t.Helper()
	input, tools := selectedTools(true, true)
	header := make([]byte, 32)
	binary.LittleEndian.PutUint32(header, macho.Magic64)
	binary.LittleEndian.PutUint32(header[4:], uint32(macho.CpuArm64))
	binary.LittleEndian.PutUint32(header[12:], uint32(macho.TypeExec))
	data := [][]byte{
		fixtureArchive(t, coreManifest, coreEntry),
		fixtureArchive(t, testMember{"package/package.json", `{"name":"pnpm","engines":{"node":">=18"},"version":"12.31.0","bin":{"pnpm":"pnpm"},"optionalDependencies":{"@pnpm/exe.darwin-arm64":"12.31.0"}}`, 0}, testMember{"package/pnpm", "placeholder", 0}),
		fixtureArchive(t, testMember{"package/package.json", `{"name":"@pnpm/exe.darwin-arm64","version":"12.31.0","os":["darwin"],"cpu":["arm64"]}`, 0}, testMember{"package/pnpm", string(header), 0}),
	}
	for i, s := range []*versiondata.CacheEntry{&tools.Corepack, &tools.PNPM, &tools.Native} {
		s.Body = bytes.ReplaceAll(s.Body, []byte(base64.StdEncoding.EncodeToString(make([]byte, 64))), []byte(strings.TrimPrefix(archiveSRI(data[i]), "sha512-")))
	}
	return input, tools, data
}

func withTargetTools(i RuntimeInput) RuntimeInput {
	i.Discovery = runtimeInput("26.15.1").Discovery
	node := i.Discovery.Nodes[0]
	for name, version := range map[string]string{"corepack": "0.37.0", "pnpm": "12.31.0"} {
		bin := path.Join(path.Dir(node.Path), name)
		i.Discovery.PackageManagers = append(i.Discovery.PackageManagers, nodejs.PackageManager{Name: name, Version: version, Path: bin, ResolvedPath: bin,
			NodeInstallationID: node.ID, Manager: nodejs.ManagerNVM})
	}
	return i
}

func TestToolPlanSelectedCommands(t *testing.T) {
	i, tools, data := toolFixture(t)
	runtime := mustRuntime(t, i)
	review, err := ReviewTools(i, runtime, tools, i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	client := &http.Client{Transport: bootstrapTransport(func(req *http.Request) (*http.Response, error) {
		body := data[calls]
		calls++
		return &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
	now := func() time.Time { return i.ObservedAt }
	result, err := prepareToolPlan(context.Background(), i, runtime, tools, review, client, now)
	if err != nil || result.Confirmable || result.Executable || !result.RuntimeRequired || len(result.Actions) != 2 || calls != 3 {
		t.Fatalf("plan: %v", err)
	}
	for _, a := range result.Actions {
		if a.Risk != plan.RiskR2 || a.ElevationRequired || !a.Confirmation.Required || a.Confirmation.Scope != "plan" {
			t.Fatal("invalid risk")
		}
		checks := map[string]string{}
		for _, c := range a.Preconditions {
			checks[c.Kind] = c.Expected
		}
		if checks["install_scripts"] != "disabled" || checks["automatic_bin_links"] != "disabled" || checks["target_nvm_version"] != "26.15.1" {
			t.Fatal("implicit install behavior")
		}
		entry := a.Verifications[len(a.Verifications)-1]
		switch a.ToolID {
		case plan.NodeToolCorepack:
			if *a.Download.Bytes != int64(len(data[0])) || entry.Subject != "corepack/dist/corepack.js" {
				t.Fatal("wrong Corepack entry")
			}
		case plan.NodeToolPNPM:
			if a.Operation != "install_native_package" || *a.Download.Bytes != int64(len(data[1])+len(data[2])) || entry.Expected != result.Evidence.Archives[2].EntryDigest || entry.Subject != "@pnpm/exe.darwin-arm64/pnpm" {
				t.Fatal("wrong pnpm command")
			}
		default:
			t.Fatal("unselected tool")
		}
	}
}

func TestToolPlanNoDownloads(t *testing.T) {
	i, tools, _ := toolFixture(t)
	i = withTargetTools(i)
	client := &http.Client{Transport: bootstrapTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil })}
	for _, test := range []string{"satisfied", "conflict", "expired", "forged"} {
		t.Run(test, func(t *testing.T) {
			input := i
			input.Discovery.PackageManagers = append([]nodejs.PackageManager{}, i.Discovery.PackageManagers...)
			now := input.ObservedAt
			if test == "conflict" {
				input.Discovery.PackageManagers[1].Version = "99.0.0"
			}
			runtime := mustRuntime(t, input)
			review, err := ReviewTools(input, runtime, tools, now)
			if err != nil {
				t.Fatal(err)
			}
			if test == "expired" {
				now = runtime.Bootstrap.ExpiresAt
			}
			if test == "forged" {
				review.Lock.ID = ""
			}
			value, err := prepareToolPlan(context.Background(), input, runtime, tools, review, client, func() time.Time { return now })
			if (err == nil) != (test == "satisfied") || len(value.Actions) != 0 || len(value.Evidence.Archives) != 0 {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}
