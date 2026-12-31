package versiondata

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const installRelease = `{"version":"v26.15.1","date":"2026-12-17","files":["osx-arm64-tar"],"npm":"11.21.3","lts":"Lithium"}`
const installSchedule = `{"v26":{"start":"2026-05-05","lts":"2026-10-28","end":"2029-04-30","codename":"Lithium"}}`

func installationSnapshot() NodeSnapshot {
	at := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	return NodeSnapshot{Releases: CacheEntry{Body: []byte("[" + installRelease + "]"), FetchedAt: at}, Schedule: CacheEntry{Body: []byte(installSchedule), FetchedAt: at}}
}

func TestInstallationSelection(t *testing.T) {
	input := installationSnapshot()
	others := `{"version":"v27.0.0","lts":false},{"version":"v28.0.0-rc.1","lts":"preview"},{"version":"v26.5.0","lts":"Lithium"}`
	for _, rows := range []string{others + "," + installRelease, installRelease + "," + others} {
		input.Releases.Body = []byte("[" + rows + "]")
		got, err := input.MacARM64LTS(input.Releases.FetchedAt.Add(nodeReleaseTTL - time.Nanosecond))
		if err != nil || got != (NodeDistribution{"26.15.1", "11.21.3"}) {
			t.Fatalf("selection=%+v, %v", got, err)
		}
	}
}

func TestInstallationMetadataRefusals(t *testing.T) {
	for name, change := range map[string]func(*NodeSnapshot){
		"old releases":  func(s *NodeSnapshot) { s.Releases.FetchedAt = s.Releases.FetchedAt.Add(-nodeReleaseTTL) },
		"old schedule":  func(s *NodeSnapshot) { s.Schedule.FetchedAt = s.Schedule.FetchedAt.Add(-nodeScheduleTTL) },
		"future":        func(s *NodeSnapshot) { s.Schedule.FetchedAt = s.Schedule.FetchedAt.Add(time.Second) },
		"missing":       func(s *NodeSnapshot) { s.Schedule.Body = nil },
		"extra":         func(s *NodeSnapshot) { s.Releases.Body = append(s.Releases.Body, '0') },
		"ambiguous":     func(s *NodeSnapshot) { s.Releases.Body = []byte("[" + installRelease + "," + installRelease + "]") },
		"duplicate key": func(s *NodeSnapshot) { s.Releases.Body = []byte(`[{"NPM":"private",` + installRelease[1:] + "]") },
		"EOL": func(s *NodeSnapshot) {
			s.Schedule.Body = []byte(strings.ReplaceAll(installSchedule, "2029-04-30", "2026-12-31"))
		},
		"premature": func(s *NodeSnapshot) {
			s.Schedule.Body = []byte(strings.ReplaceAll(installSchedule, "2026-10-28", "2026-12-18"))
		},
		"wrong name": func(s *NodeSnapshot) {
			s.Schedule.Body = []byte(strings.ReplaceAll(installSchedule, "Lithium", "private"))
		},
		"schedule alias": func(s *NodeSnapshot) {
			s.Schedule.Body = []byte(installSchedule[:len(installSchedule)-1] + ",\"026\"" + installSchedule[6:])
		},
		"oversized": func(s *NodeSnapshot) { s.Schedule.Body = make([]byte, maxResponse+1) },
	} {
		t.Run(name, func(t *testing.T) {
			s := installationSnapshot()
			now := s.Releases.FetchedAt
			change(&s)
			if got, err := s.MacARM64LTS(now); err == nil || got != (NodeDistribution{}) || strings.Contains(err.Error(), "private") {
				t.Fatalf("result=%v, %v", got, err)
			}
		})
	}
	for _, pair := range [][2]string{{"11.21.3", "11.2.0-rc.1"}, {"v26.15.1", "bad"}, {"2026-12-17", "2030-01-01"}, {"osx-arm64-tar", "osx-x64-tar"}, {`"Lithium"`, "true"}} {
		s := installationSnapshot()
		row := strings.ReplaceAll(installRelease, pair[0], pair[1])
		s.Releases.Body = []byte(`[{"version":"v24.0.0","lts":"Krypton"},` + row + "]")
		if _, err := s.MacARM64LTS(s.Releases.FetchedAt); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}

func TestFetchNodeSnapshotOnlyOfficialSources(t *testing.T) {
	for _, fail := range []bool{false, true} {
		var urls []string
		client := NewClient(Config{Endpoints: Endpoints{NodeReleases: "https://private.example"}, HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			urls = append(urls, r.URL.String())
			if fail && len(urls) == 2 {
				return nil, errors.New("private")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("snapshot"))}, nil
		})}})
		snap, err := client.fetchNodeSnapshot(context.Background())
		if !reflect.DeepEqual(urls, []string{OfficialEndpoints().NodeReleases, OfficialEndpoints().NodeSchedule}) {
			t.Fatal("unexpected source")
		}
		if fail {
			if err == nil || !strings.Contains(err.Error(), "schedule") || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(snap, NodeSnapshot{}) {
				t.Fatal("partial data or unsafe error")
			}
		} else if err != nil || string(snap.Releases.Body) != "snapshot" || string(snap.Schedule.Body) != "snapshot" {
			t.Fatal("missing response")
		}
	}
}
