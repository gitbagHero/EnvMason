package frontendinstall

import (
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
	"reflect"
	"testing"
	"time"
)

func nodeSnapshot(at time.Time) versiondata.NodeSnapshot {
	return versiondata.NodeSnapshot{
		Releases: versiondata.CacheEntry{Body: []byte(`[{"version":"v26.15.1","date":"2026-12-17","files":["osx-arm64-tar"],"npm":"11.21.3","lts":"Lithium"}]`), FetchedAt: at},
		Schedule: versiondata.CacheEntry{Body: []byte(`{"v26":{"start":"2026-05-05","lts":"2026-10-28","end":"2029-04-30","codename":"Lithium"}}`), FetchedAt: at},
	}
}
func TestNodeCatalogToBootstrap(t *testing.T) {
	input := bootstrapInput()
	now := input.Resolution.GeneratedAt
	snap := nodeSnapshot(now)
	catalog, err := NodeCatalog(snap, now)
	if err != nil || !reflect.DeepEqual(snap, nodeSnapshot(now)) {
		t.Fatalf("catalog: %v", err)
	}
	input.Resolution.Catalog = catalog
	lock, err := profileresolver.Resolve(input.Resolution)
	if err != nil {
		t.Fatal(err)
	}
	if len(lock.Sources) != 2 || lock.Sources[0].Digest != digest(snap.Releases.Body) || lock.Sources[1].Digest != digest(snap.Schedule.Body) {
		t.Fatal("sources not bound")
	}
	for _, item := range lock.Items {
		switch item.Capability {
		case "frontend.node", "frontend.npm":
			if item.State != lockfile.StateInstallRequired || item.Implementation.Manager != "nvm" {
				t.Fatal("expected NVM")
			}
			if item.Capability == "frontend.npm" && item.Implementation.Version != "11.21.3" {
				t.Fatal("incorrect npm")
			}
		default:
			if item.State != lockfile.StateUnresolved {
				t.Fatal("unsupported capability enabled")
			}
		}
	}
	value := mustBootstrapPlan(t, input)
	if value.Review.LockID != lock.ID || value.Review.NodeVersion != "26.15.1" {
		t.Fatal("inconsistent target")
	}
	snap.Schedule.Body = append(snap.Schedule.Body, ' ')
	input.Resolution.Catalog, err = NodeCatalog(snap, now)
	if err != nil || mustBootstrapPlan(t, input).ID == value.ID {
		t.Fatal("schedule digest not bound")
	}
	if _, err := NodeCatalog(snap, now.Add(6*time.Hour)); err == nil {
		t.Fatal("stale snapshot")
	}
}
