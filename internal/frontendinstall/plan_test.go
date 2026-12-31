package frontendinstall

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/inventory"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/plan"
)

func mustBootstrapPlan(t *testing.T, input BootstrapInput) BootstrapPlan {
	t.Helper()
	value, err := BuildBootstrapPlan(input, mustReview(t, input), input.Resolution.GeneratedAt)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestBootstrapPlanReviewOnly(t *testing.T) {
	input := bootstrapInput()
	review := mustReview(t, input)
	now := input.Resolution.GeneratedAt
	value, err := BuildBootstrapPlan(input, review, now)
	if err != nil {
		t.Fatal(err)
	}
	if value.Confirmable || value.Executable || len(value.Actions) != 1 || !reflect.DeepEqual(value.Review, review) ||
		!value.CreatedAt.Equal(now) || !value.ExpiresAt.Equal(now.Add(plan.DefaultTTL)) {
		t.Fatal("unexpected bootstrap plan")
	}
	action := value.Actions[0]
	if action.ToolID != "manager.nvm" || action.Operation != "bootstrap" || action.Adapter != "nvm" ||
		action.TargetVersion != "0.40.4" || action.Risk != plan.RiskR2 || action.ElevationRequired || action.RestartRequired ||
		!action.Confirmation.Required || action.Confirmation.Scope != "plan" || action.Download.Bytes == nil || *action.Download.Bytes != 154222 {
		t.Fatal("invalid action identity, risk, confirmation or download")
	}
	data, err := RenderBootstrapPlan(input, value, now)
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/bootstrap-plan.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, golden) {
		t.Fatal("bootstrap plan differs from reviewed JSON fixture")
	}
	if _, err := plan.Decode(data); err == nil {
		t.Fatal("internal draft accepted as a public Plan")
	}
	if !reflect.DeepEqual(input, bootstrapInput()) || !reflect.DeepEqual(review, mustReview(t, input)) {
		t.Fatal("input or review mutated")
	}
	review.CreateFiles[0].URI = "private"
	if _, err := RenderBootstrapPlan(input, value, now); err != nil {
		t.Fatal("plan aliases caller review")
	}
	other := mustBootstrapPlan(t, input)
	*other.Actions[0].Download.Bytes = 1
	other.Actions[0].Preconditions[0].Expected = "private"
	if _, err := RenderBootstrapPlan(input, value, now); err != nil {
		t.Fatal("two plans share mutable state")
	}
}

func TestBootstrapPlanUsesOriginalTimeWindow(t *testing.T) {
	input := bootstrapInput()
	review := mustReview(t, input)
	value := mustBootstrapPlan(t, input)
	later, err := BuildBootstrapPlan(input, review, value.ExpiresAt.Add(-time.Nanosecond))
	if err != nil || !reflect.DeepEqual(later, value) {
		t.Fatal("plan changed or expired before the deadline")
	}
	for _, now := range []time.Time{{}, value.CreatedAt.Add(-time.Nanosecond), value.ExpiresAt, value.ExpiresAt.Add(time.Hour)} {
		if data, err := RenderBootstrapPlan(input, value, now); err == nil || data != nil {
			t.Fatal("rendered outside validity window")
		}
	}
	input.Resolution.GeneratedAt = value.ExpiresAt
	if _, err := BuildBootstrapPlan(input, review, value.ExpiresAt); err == nil {
		t.Fatal("renewed expired review with new timestamp")
	}
}

func TestBootstrapPlanPreservesExisting(t *testing.T) {
	input := bootstrapInput()
	input.NVM = nodejs.NVM{State: nodejs.StateInstalled, Directory: "/Users/private/.nvm", DefaultAlias: "private"}
	input.Resolution.Inventory.Tools = []inventory.Tool{{ID: "runtime.node", Installations: []inventory.Installation{
		{Manager: "nvm", Version: "20.19.4", Path: "/Users/private/.nvm/versions/node/v20.19.4/bin/node"},
	}}}
	value := mustBootstrapPlan(t, input)
	if !value.Review.PreserveExisting || value.Review.NodeState != lockfile.StateConflict || len(value.Actions) != 0 {
		t.Fatal("existing version must remain visible as a conflict with no bootstrap")
	}
	data, err := RenderBootstrapPlan(input, value, value.CreatedAt)
	if err != nil || strings.Contains(string(data), "private") || !bytes.Contains(data, []byte(`"actions": []`)) {
		t.Fatal("invalid or sensitive existing-installation plan")
	}
}

func TestBootstrapPlanRejectsDrift(t *testing.T) {
	for name, change := range map[string]func(*BootstrapInput){
		"profile": func(i *BootstrapInput) { i.Resolution.Profile.Name = "other" },
		"catalog": func(i *BootstrapInput) { i.Resolution.Catalog.Sources[0].Digest = digest([]byte("changed")) },
		"target": func(i *BootstrapInput) {
			i.Resolution.Target.OSVersion = "15.6.2"
			i.Resolution.Inventory.System.OSVersion = "15.6.2"
		},
		"existing": func(i *BootstrapInput) { i.NVM = nodejs.NVM{State: nodejs.StateInstalled, Directory: "private"} },
		"unknown":  func(i *BootstrapInput) { i.NVM.State = nodejs.StateUnknown },
	} {
		t.Run(name, func(t *testing.T) {
			input := bootstrapInput()
			value := mustBootstrapPlan(t, input)
			change(&input)
			if data, err := RenderBootstrapPlan(input, value, value.CreatedAt); err == nil || data != nil || strings.Contains(err.Error(), "private") {
				t.Fatal("unsafe output on drift")
			}
		})
	}
}

func TestBootstrapPlanRejectsRehashedChanges(t *testing.T) {
	for name, change := range map[string]func(*BootstrapPlan){
		"executable":      func(p *BootstrapPlan) { p.Executable = true },
		"confirmable":     func(p *BootstrapPlan) { p.Confirmable = true },
		"expiry":          func(p *BootstrapPlan) { p.ExpiresAt = p.ExpiresAt.Add(time.Hour) },
		"risk":            func(p *BootstrapPlan) { p.Actions[0].Risk = plan.RiskR1 },
		"no verification": func(p *BootstrapPlan) { p.Actions[0].Verifications = nil },
		"overwrite":       func(p *BootstrapPlan) { p.Actions[0].Preconditions[2].Expected = "false" },
		"command":         func(p *BootstrapPlan) { p.Actions[0].Operation = "private" },
		"file":            func(p *BootstrapPlan) { p.Review.CreateFiles[0].URI = "https://private.example" },
		"extra action":    func(p *BootstrapPlan) { p.Actions = append(p.Actions, p.Actions[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			input := bootstrapInput()
			value := mustBootstrapPlan(t, input)
			change(&value)
			value.ID = ""
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			value.ID = digest(raw)
			if data, err := RenderBootstrapPlan(input, value, value.CreatedAt); err == nil || data != nil || strings.Contains(err.Error(), "private") {
				t.Fatal("accepted tampered plan")
			}
		})
	}
}
