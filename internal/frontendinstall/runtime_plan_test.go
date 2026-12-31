package frontendinstall

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/plan"
)

func TestRuntimePlanDefaultImpact(t *testing.T) {
	for _, tc := range []struct {
		name      string
		versions  []string
		alias     string
		wantRisk  plan.Risk
		bootstrap bool
		after     string
	}{
		{"clean", nil, "", plan.RiskR3, true, "v26.15.1"},
		{"empty NVM", nil, "", plan.RiskR3, false, "v26.15.1"},
		{"exact", []string{"20.19.0"}, "v20.19.0", plan.RiskR2, false, "v20.19.0"},
		{"unprefixed", []string{"20.19.0"}, "20.19.0", plan.RiskR2, false, "v20.19.0"},
		{"already installed", []string{"20.19.0", "26.15.1"}, "node", "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := runtimeInput(tc.versions...)
			if tc.name == "empty NVM" {
				i.Discovery.NVM = nodejs.NVM{State: nodejs.StateInstalled, Directory: "$HOME/.nvm"}
			}
			i.Discovery.NVM.DefaultAlias = tc.alias
			review := mustRuntime(t, i)
			value, err := BuildRuntimePlan(i, review, i.ObservedAt)
			if err != nil || value.Confirmable || value.Executable || value.BootstrapRequired != tc.bootstrap || value.ReviewID != review.ID || value.ID == review.Bootstrap.ID {
				t.Fatalf("unsafe plan: %v", err)
			}
			if tc.wantRisk == "" {
				if len(value.Actions) != 0 || value.DefaultImpact != DefaultUnchanged {
					t.Fatal("reinstalls target")
				}
				return
			}
			if len(value.Actions) != 1 {
				t.Fatal("expected separate Node action")
			}
			action := value.Actions[0]
			if action.Risk != tc.wantRisk || !action.Confirmation.Required || action.Confirmation.Scope != "plan" || action.TargetVersion != "26.15.1" ||
				action.ToolID != "runtime.node" || action.Operation != "install_version" || action.Adapter != "nvm" || action.ElevationRequired || action.RestartRequired ||
				(value.DefaultImpact == DefaultCreated) != (tc.wantRisk == plan.RiskR3) {
				t.Fatal("incorrect default risk or target")
			}
			values := map[string]string{}
			for _, check := range action.Verifications {
				values[check.Kind] = check.Expected
			}
			if values["default_version"] != tc.after || values["new_shell_version"] != tc.after || values["bundled_version"] != "11.21.3" || values["existing_versions_retained"] != "true" {
				t.Fatal("missing postconditions")
			}
			same, err := BuildRuntimePlan(i, review, i.ObservedAt)
			if err != nil || !reflect.DeepEqual(value, same) {
				t.Fatal("unstable runtime plan")
			}
			if _, err := BuildRuntimePlan(i, review, value.ExpiresAt); err == nil {
				t.Fatal("expired plan")
			}
		})
	}
}

func TestRuntimePlanRefusals(t *testing.T) {
	for _, alias := range []string{"20", "node", "stable", "lts/*", "private", "v21.0.0", ""} {
		i := runtimeInput("20.19.0")
		i.Discovery.NVM.DefaultAlias = alias
		if alias == "" {
			i.Discovery.NVM.DefaultVersion = ""
			i.Discovery.Nodes[0].Default = false
		}
		if value, err := BuildRuntimePlan(i, mustRuntime(t, i), i.ObservedAt); err == nil || strings.Contains(err.Error(), "private") || len(value.Actions) != 0 {
			t.Fatal("unsafe alias handling")
		}
	}
	i := runtimeInput("26.15.1")
	i.Discovery.PackageManagers[0].Version = "12.0.0"
	if _, err := BuildRuntimePlan(i, mustRuntime(t, i), i.ObservedAt); err == nil {
		t.Fatal("unexpected npm downgrade")
	}
	i = runtimeInput()
	review := mustRuntime(t, i)
	review.Bootstrap.Actions[0].Risk = plan.RiskR1
	if _, err := BuildRuntimePlan(i, review, i.ObservedAt); err == nil {
		t.Fatal("accepted tampered review")
	}
}
