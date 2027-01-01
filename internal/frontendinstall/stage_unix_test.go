//go:build unix

package frontendinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

type stageFixture struct {
	fresh   RuntimeInput
	tools   versiondata.ToolSnapshot
	loc     BootstrapLocation
	pins    []BootstrapFile
	preview Preview
}

func newStageFixture(t *testing.T, mode string) stageFixture {
	t.Helper()
	input, tools, files := toolFixture(t)
	loc := BootstrapLocation{Home: testHome(t)}
	pins := bootstrapFiles()
	switch mode {
	case "clean":
	case "initialized":
		loc, pins = initialFixture(t)
	case "merge", "tools", "none":
		createMergeFixture(t, loc, mode != "merge", mode == "none")
	default:
		t.Fatal("invalid fixture")
	}
	discover := func(i RuntimeInput) nodejs.Result {
		if mode != "clean" && mode != "initialized" {
			return discoverMerge(t, i, loc, "v20.19.0")
		}
		result, err := nodejs.Discover(t.Context(), nodejs.Request{Home: loc.Home, WorkingDirectory: loc.Home, PathDirectories: []string{loc.Home}, CollectedAt: i.ObservedAt, ProcessArchitecture: i.Target.Architecture})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	input.Discovery = discover(input)
	p, _, err := previewFixture(t, input, loc, tools, files, nil, pins, func(context.Context, BootstrapFile) error {
		if mode != "clean" {
			t.Fatal("unnecessary initialization")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	input.ObservedAt = input.ObservedAt.Add(time.Minute)
	input.Discovery = discover(input)
	return stageFixture{input, tools, loc, pins, p}
}

func (f stageFixture) review(ctx context.Context, id string, at time.Time) (StageReview, error) {
	return reviewNextStage(ctx, f.fresh, f.tools, f.loc, f.preview, id, func() time.Time { return at }, f.pins)
}

func TestReviewNextStage(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		stage  Stage
		risk   plan.Risk
		count  int
		impact DefaultImpact
	}{
		{"clean", StageBootstrap, plan.RiskR2, 1, ""},
		{"initialized", StageNode, plan.RiskR3, 1, DefaultCreated},
		{"merge", StageNode, plan.RiskR2, 1, DefaultUnchanged},
		{"tools", StageTools, plan.RiskR2, 2, ""},
		{"none", StageNone, plan.RiskR0, 0, ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newStageFixture(t, tc.mode)
			p := f.preview
			original, _ := json.Marshal(p)
			got, err := f.review(t.Context(), p.ID, f.fresh.ObservedAt)
			if err != nil {
				t.Fatal(err)
			}
			if got.Stage != tc.stage || got.Risk != tc.risk || got.DefaultImpact != tc.impact || len(got.Actions) != tc.count ||
				got.ID == "" || got.ID == got.PreviewID || got.ID == got.CandidateID || got.ID == got.ReviewID || got.PreviewID != p.ID ||
				got.Confirmable || got.Executable || got.CreatedAt != p.Node.CreatedAt || got.ExpiresAt != p.Node.ExpiresAt {
				t.Fatal("stage, identity or validity mismatch")
			}
			var candidate, review string
			lock := p.Tools.Lock.ID
			switch tc.stage {
			case StageBootstrap:
				candidate, review, lock = p.Runtime.Bootstrap.ID, p.Runtime.Bootstrap.Review.ID, p.Runtime.Lock.ID
			case StageNode:
				candidate, review, lock = p.Node.ID, p.Runtime.ID, p.Runtime.Lock.ID
			case StageTools:
				candidate, review = p.Packages.ID, p.Tools.ID
			}
			if got.CandidateID != candidate || got.ReviewID != review || got.LockID != lock {
				t.Fatal("wrong stage binding")
			}
			expected := map[plan.Risk]string{plan.RiskR0: "none", plan.RiskR2: "plan_and_stage_review", plan.RiskR3: "explicit_initial_default"}
			if got.FutureConfirmation != expected[tc.risk] {
				t.Fatal("wrong confirmation requirement")
			}
			data, err := json.Marshal(got)
			if err != nil || bytes.Contains(data, []byte(f.loc.Home)) || bytes.Contains(data, []byte("private")) {
				t.Fatal("sensitive stage output")
			}
			if _, err := plan.Decode(data); err == nil {
				t.Fatal("stage review decoded as a Plan")
			}
			repeat, err := f.review(t.Context(), p.ID, got.ExpiresAt.Add(-time.Nanosecond))
			if err != nil || !reflect.DeepEqual(repeat, got) {
				t.Fatal("stage changed or renewed")
			}
			if len(got.Actions) > 0 {
				got.Actions[0].Preconditions[0].Expected = "private"
				*got.Actions[0].Download.Bytes = 0
				if reflect.DeepEqual(repeat, got) {
					t.Fatal("shared action fields")
				}
			}
			after, _ := json.Marshal(f.preview)
			if !bytes.Equal(original, after) {
				t.Fatal("preview modified")
			}
		})
	}
}

func TestStageRefusesReplayOrSubstitution(t *testing.T) {
	for _, mode := range []string{"old", "before issue", "expired", "future", "cancel", "different home", "directory appeared", "serialized", "skip", "other ID", "attach execution", "changed profile", "changed catalog", "tamper downstream", "rehashed"} {
		t.Run(mode, func(t *testing.T) {
			f := newStageFixture(t, "clean")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			at, id := f.fresh.ObservedAt, f.preview.ID
			switch mode {
			case "old":
				f.fresh.ObservedAt = f.preview.Node.CreatedAt
			case "before issue":
				f.preview.issuedAt = f.fresh.ObservedAt
			case "future":
				f.fresh.ObservedAt = at.Add(time.Second)
			case "expired":
				at = f.preview.Node.ExpiresAt
			case "cancel":
				cancel()
			case "different home":
				f.loc.Home = testHome(t)
			case "directory appeared":
				if err := os.Mkdir(filepath.Join(f.loc.Home, ".nvm"), 0700); err != nil {
					t.Fatal(err)
				}
			case "serialized":
				data, _ := json.Marshal(f.preview)
				f.preview = Preview{}
				if err := json.Unmarshal(data, &f.preview); err != nil {
					t.Fatal(err)
				}
			case "skip":
				f.preview.Runtime.Bootstrap.Actions = nil
			case "other ID":
				id = f.preview.Runtime.Bootstrap.ID
			case "attach execution":
				f.preview.Node.Executable = true
			case "changed profile":
				f.fresh.Profile.Name = "other"
			case "changed catalog":
				f.tools.PNPM.Body = append(bytes.Clone(f.tools.PNPM.Body), ' ')
			case "tamper downstream":
				f.preview.Packages.Actions[0].TargetVersion = "private"
			case "rehashed":
				f.preview.Node.Actions[0].Risk = plan.RiskR2
				f.preview, _ = sealPreview(f.preview)
				id = f.preview.ID
			}
			got, err := f.review(ctx, id, at)
			if err == nil || !reflect.DeepEqual(got, StageReview{}) || strings.Contains(err.Error(), f.loc.Home) || strings.Contains(err.Error(), "private") {
				t.Fatalf("invalid input produced stage data: %v", err)
			}
		})
	}
}

func TestStageRejectsChangedInitialAndMergeState(t *testing.T) {
	for _, mode := range []string{"initialized", "merge", "tools", "none"} {
		t.Run(mode, func(t *testing.T) {
			f := newStageFixture(t, mode)
			if mode == "initialized" {
				// Same three file digests but a different home and directory.
				f.loc, _ = initialFixture(t)
			} else {
				writeFixture(t, filepath.Join(f.loc.Home, ".nvm", "nvm.sh"), "private replacement")
			}
			if got, err := f.review(t.Context(), f.preview.ID, f.fresh.ObservedAt); err == nil || !reflect.DeepEqual(got, StageReview{}) {
				t.Fatal("changed installation accepted")
			}
		})
	}
}

// Even if a future producer changes an action, widening the stage
// allowlist requires a deliberate change to the handoff contract.
func TestStageRefusesUnsupportedActions(t *testing.T) {
	f := newStageFixture(t, "initialized")
	p := f.preview
	for _, change := range []func(*plan.Action){
		func(a *plan.Action) { a.Risk = plan.RiskR2 },
		func(a *plan.Action) { a.Operation = "set_default" },
		func(a *plan.Action) { a.Adapter = "other" },
		func(a *plan.Action) { a.Confirmation.Required = false },
		func(a *plan.Action) { a.Confirmation.Scope = "preview" },
		func(a *plan.Action) { a.ElevationRequired = true },
		func(a *plan.Action) { a.Dependencies = []string{"bootstrap-nvm"} },
		func(a *plan.Action) { a.Download.Bytes = nil },
		func(a *plan.Action) { a.Verifications = nil },
		func(a *plan.Action) { a.Recovery.Summary = "" },
	} {
		bad := p
		bad.Node.Actions = []plan.Action{p.Node.Actions[0]}
		change(&bad.Node.Actions[0])
		if got, err := selectStage(bad); err == nil || !reflect.DeepEqual(got, StageReview{}) {
			t.Fatal("unsafe candidate passed stage boundary")
		}
	}
}
