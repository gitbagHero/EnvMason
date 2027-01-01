package frontendinstall

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
)

type DefaultImpact string

const (
	DefaultUnchanged DefaultImpact = "unchanged"
	DefaultCreated   DefaultImpact = "create_default"
)

// RuntimePlan previews a separate Node stage. If bootstrap is needed it
// must finish first and all facts must be rediscovered before installation.
type RuntimePlan struct {
	Merge             *MergeEvidence `json:"existing_nvm,omitempty"`
	ID                string         `json:"id"`
	CreatedAt         time.Time      `json:"created_at"`
	ExpiresAt         time.Time      `json:"expires_at"`
	Executable        bool           `json:"executable"`
	Confirmable       bool           `json:"confirmable"`
	ReviewID          string         `json:"review_id"`
	BootstrapRequired bool           `json:"bootstrap_required"`
	DefaultImpact     DefaultImpact  `json:"default_impact"`
	Actions           []plan.Action  `json:"actions"`
}

func BuildRuntimePlan(input RuntimeInput, review RuntimeReview, now time.Time) (RuntimePlan, error) {
	current, err := PrepareRuntime(input, now)
	if err != nil {
		return RuntimePlan{}, err
	}
	if !reflect.DeepEqual(current, review) {
		return RuntimePlan{}, errors.New("plan Node: review differs from current facts")
	}
	value := RuntimePlan{
		CreatedAt: current.Bootstrap.CreatedAt, ExpiresAt: current.Bootstrap.ExpiresAt,
		ReviewID: current.ID, BootstrapRequired: len(current.Bootstrap.Actions) > 0,
		DefaultImpact: DefaultUnchanged, Actions: []plan.Action{},
	}
	var node, npm lockfile.Item
	for _, item := range current.Lock.Items {
		switch item.Capability {
		case profileresolver.CapabilityFrontendNode:
			node = item
		case profileresolver.CapabilityFrontendNPM:
			npm = item
		}
	}
	if node.Implementation == nil || npm.Implementation == nil {
		return RuntimePlan{}, errors.New("plan Node: unresolved Node or npm")
	}
	switch node.State {
	case lockfile.StateSatisfied:
		if npm.State != lockfile.StateSatisfied {
			return RuntimePlan{}, errors.New("plan Node: existing Node requires separate npm review")
		}
	case lockfile.StateInstallRequired:
		if npm.State != lockfile.StateInstallRequired {
			return RuntimePlan{}, errors.New("plan Node: inconsistent bundled npm")
		}
		action, impact, err := runtimeAction(input.Discovery.NVM, current, node.Implementation.Version, npm.Implementation.Version)
		if err != nil {
			return RuntimePlan{}, err
		}
		value.Actions = append(value.Actions, action)
		value.DefaultImpact = impact
	default:
		return RuntimePlan{}, errors.New("plan Node: conflicting runtime")
	}
	return sealRuntimePlan(value)
}

func sealRuntimePlan(value RuntimePlan) (RuntimePlan, error) {
	value.ID = ""
	data, err := json.Marshal(value)
	if err != nil {
		return RuntimePlan{}, errors.New("plan Node: cannot encode plan")
	}
	value.ID = digest(data)
	return value, nil
}

func runtimeAction(nvm nodejs.NVM, review RuntimeReview, target, npm string) (plan.Action, DefaultImpact, error) {
	// nvm_ensure_default_set runs even without --default. A floating alias
	// could silently change its resolution when a new version is added.
	risk, impact := plan.RiskR3, DefaultCreated
	defaultBefore, defaultAfter := "absent", "v"+target
	if known(nvm.DefaultVersion) {
		if strings.TrimPrefix(nvm.DefaultAlias, "v") != strings.TrimPrefix(nvm.DefaultVersion, "v") {
			return plan.Action{}, "", errors.New("plan Node: floating or indirect default requires separate review")
		}
		risk, impact = plan.RiskR2, DefaultUnchanged
		defaultBefore, defaultAfter = nvm.DefaultVersion, nvm.DefaultVersion
	} else if len(review.Retain) != 0 {
		return plan.Action{}, "", errors.New("plan Node: existing installation lacks a verified default")
	}
	return plan.Action{
		ID: "install-frontend-node", ToolID: "runtime.node", Adapter: "nvm", Operation: "install_version", TargetVersion: target,
		Risk: risk, Confirmation: plan.Confirmation{Required: true, Scope: "plan"}, Dependencies: []string{},
		Download: plan.Download{State: "unknown"},
		Preconditions: []plan.Check{
			{Kind: "runtime_review_matches", Subject: "frontend_node", Expected: review.ID},
			{Kind: "lock_id_matches", Subject: "frontend_node", Expected: review.Lock.ID},
			{Kind: "manager_available", Subject: "nvm", Expected: "true"},
			{Kind: "default_version", Subject: "nvm", Expected: defaultBefore},
			{Kind: "version_absent", Subject: "runtime.node", Expected: target},
			{Kind: "binary_only", Subject: "darwin-arm64", Expected: "true"},
			{Kind: "skip_default_packages", Subject: "nvm", Expected: "true"},
		},
		Verifications: []plan.Check{
			{Kind: "version_installed", Subject: "runtime.node", Expected: target},
			{Kind: "bundled_version", Subject: "ecosystem.npm", Expected: npm},
			{Kind: "default_version", Subject: "nvm", Expected: defaultAfter},
			{Kind: "new_shell_version", Subject: "runtime.node", Expected: defaultAfter},
			{Kind: "existing_versions_retained", Subject: "runtime.node", Expected: "true"},
			{Kind: "active_version_unchanged", Subject: "runtime.node", Expected: "true"},
			{Kind: "unchanged", Subject: "shell_profiles", Expected: "true"},
		},
		Recovery: plan.Recovery{Mode: "manual", Summary: "Stop on failure. Preserve prior versions and inspect the default alias. Changing the default or removing any installation requires separate explicit R3 confirmation."},
	}, impact, nil
}
