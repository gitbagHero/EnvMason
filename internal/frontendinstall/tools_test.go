package frontendinstall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

func registryFixture(name, version string, at time.Time) versiondata.CacheEntry {
	base := strings.TrimPrefix(name, "@pnpm/")
	metadata := map[string]any{
		"name": name, "version": version,
		"dist": map[string]string{"tarball": "https://registry.npmjs.org/" + name + "/-/" + base + "-" + version + ".tgz", "integrity": "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64))},
	}
	switch name {
	case "corepack":
		metadata["engines"] = map[string]string{"node": "^22.22.2 || ^24.15.0 || >=26.0.0"}
	case "pnpm":
		metadata["engines"] = map[string]string{"node": ">=18"}
		metadata["optionalDependencies"] = map[string]string{"@pnpm/exe.darwin-arm64": version}
	case "@pnpm/exe.darwin-arm64":
		metadata["os"] = []string{"darwin"}
		metadata["cpu"] = []string{"arm64"}
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		panic(err)
	}
	return versiondata.CacheEntry{Body: data, FetchedAt: at}
}

func selectedTools(corepack, pnpm bool) (RuntimeInput, versiondata.ToolSnapshot) {
	i := runtimeInput()
	i.Profile.Modules[0].Options = &profile.Options{Corepack: &corepack, PNPM: &pnpm}
	var tools versiondata.ToolSnapshot
	if corepack {
		tools.Corepack = registryFixture("corepack", "0.37.0", i.ObservedAt)
	}
	if pnpm {
		tools.PNPM = registryFixture("pnpm", "12.31.0", i.ObservedAt)
		tools.Native = registryFixture("@pnpm/exe.darwin-arm64", "12.31.0", i.ObservedAt)
	}
	return i, tools
}

func TestSelectedToolCatalog(t *testing.T) {
	for _, tc := range []struct {
		corepack, pnpm  bool
		releases, items int
	}{{false, false, 0, 2}, {true, false, 1, 3}, {false, true, 2, 3}, {true, true, 3, 4}} {
		i, tools := selectedTools(tc.corepack, tc.pnpm)
		runtime := mustRuntime(t, i)
		review, err := ReviewTools(i, runtime, tools, i.ObservedAt)
		if err != nil || len(review.Releases) != tc.releases || len(review.Lock.Sources) != tc.releases+2 ||
			len(review.Lock.Items) != tc.items || review.Lock.Summary.InstallRequired != tc.items || review.RuntimeReviewID != runtime.ID {
			t.Fatalf("selection %+v: %v", tc, err)
		}
		again, err := ReviewTools(i, runtime, tools, i.ObservedAt)
		if err != nil || !reflect.DeepEqual(review, again) {
			t.Fatal("tool review changed")
		}
		if !tc.corepack && !tc.pnpm {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			got, err := FetchSelectedTools(ctx, i.Profile)
			if err != nil || !reflect.DeepEqual(got, versiondata.ToolSnapshot{}) || review.Lock.ID != runtime.Lock.ID {
				t.Fatal("unneeded registry request")
			}
		}
	}
	i, tools := selectedTools(false, true)
	tools.PNPM = registryFixture("pnpm", "11.0.0", i.ObservedAt)
	tools.Native = versiondata.CacheEntry{}
	r, err := ReviewTools(i, mustRuntime(t, i), tools, i.ObservedAt)
	if err != nil || len(r.Releases) != 1 {
		t.Fatal("older pnpm unexpectedly required native dependency")
	}
}

func TestToolCatalogDrift(t *testing.T) {
	i, s := selectedTools(true, true)
	runtime := mustRuntime(t, i)
	review, err := ReviewTools(i, runtime, s, i.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	s.Native.Body = append(s.Native.Body, ' ')
	changed, err := ReviewTools(i, runtime, s, i.ObservedAt)
	if err != nil || changed.ID == review.ID || changed.Lock.ID == review.Lock.ID {
		t.Fatal("native metadata drift ignored")
	}
	for name, mutate := range map[string]func(*versiondata.ToolSnapshot){
		"incompatible engine": func(s *versiondata.ToolSnapshot) {
			s.Corepack.Body = []byte(strings.Replace(string(s.Corepack.Body), "26.0.0", "27.0.0", 1))
		},
		"missing engine": func(s *versiondata.ToolSnapshot) {
			s.PNPM.Body = []byte(strings.Replace(string(s.PNPM.Body), "engines", "other", 1))
		},
		"wrong package": func(s *versiondata.ToolSnapshot) { s.PNPM = s.Corepack },
		"wrong version": func(s *versiondata.ToolSnapshot) {
			s.Native = registryFixture("@pnpm/exe.darwin-arm64", "12.31.1", i.ObservedAt)
		},
		"missing native": func(s *versiondata.ToolSnapshot) { s.Native = versiondata.CacheEntry{} },
		"wrong platform": func(s *versiondata.ToolSnapshot) {
			s.Native.Body = []byte(strings.Replace(string(s.Native.Body), `"arm64"`, `"x64"`, 1))
		},
		"duplicate": func(s *versiondata.ToolSnapshot) {
			s.PNPM.Body = append([]byte(`{"NAME":"private",`), s.PNPM.Body[1:]...)
		},
		"bad URL": func(s *versiondata.ToolSnapshot) {
			s.Corepack.Body = []byte(strings.ReplaceAll(string(s.Corepack.Body), "registry.npmjs.org", "private.example"))
		},
		"integrity": func(s *versiondata.ToolSnapshot) {
			s.Corepack.Body = []byte(strings.ReplaceAll(string(s.Corepack.Body), "sha512-", "sha1-"))
		},
		"prerelease": func(s *versiondata.ToolSnapshot) {
			s.Corepack = registryFixture("corepack", "0.37.0-beta", i.ObservedAt)
		},
		"stale": func(s *versiondata.ToolSnapshot) { s.Corepack.FetchedAt = i.ObservedAt.Add(-6 * time.Hour) },
		"newer": func(s *versiondata.ToolSnapshot) { s.Corepack.FetchedAt = i.ObservedAt.Add(time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			sample := s
			mutate(&sample)
			if got, err := ReviewTools(i, runtime, sample, i.ObservedAt.Add(time.Minute)); err == nil || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(got, ToolReview{}) {
				t.Fatal("unsafe review")
			}
		})
	}
	minimal := runtimeInput()
	if _, err := ReviewTools(minimal, mustRuntime(t, minimal), s, minimal.ObservedAt); err == nil {
		t.Fatal("unselected metadata")
	}
}
