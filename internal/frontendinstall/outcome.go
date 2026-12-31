package frontendinstall

import (
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/profile"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

// PostFacts must come from a separate observation of the original shell
// and a new, isolated shell. This function never launches either.
type PostFacts struct {
	ObservedAt   time.Time
	Discovery    nodejs.Result
	NewShellNode nodejs.NodeInstallation
}

type CapabilityChange struct {
	Capability string                   `json:"capability"`
	Before     lockfile.ResolutionState `json:"before"`
	After      lockfile.ResolutionState `json:"after"`
}

type Outcome struct {
	ReviewID   string             `json:"review_id"`
	Lock       lockfile.Lock      `json:"lock"`
	Changes    []CapabilityChange `json:"changes"`
	SecondPlan string             `json:"second_plan"`
}

// Reconcile reuses the original profile and both frozen catalogs. It proves
// convergence of observed state only, not execution or user authorization.
func Reconcile(before RuntimeInput, tools versiondata.ToolSnapshot, review ToolReview, after PostFacts, now time.Time) (Outcome, error) {
	if !after.ObservedAt.After(before.ObservedAt) || after.ObservedAt.After(now) {
		return Outcome{}, errors.New("verify frontend: independent current observation required")
	}
	original, err := PrepareRuntime(before, before.ObservedAt)
	if err != nil {
		return Outcome{}, err
	}
	initial, err := ReviewTools(before, original, tools, before.ObservedAt)
	if err != nil || !reflect.DeepEqual(initial, review) {
		return Outcome{}, errors.New("verify frontend: original review mismatch")
	}
	first, err := BuildRuntimePlan(before, original, before.ObservedAt)
	if err != nil {
		return Outcome{}, err
	}
	if _, err := missingTools(initial.Lock); err != nil {
		return Outcome{}, err
	}
	next := before
	next.ObservedAt = after.ObservedAt
	next.Discovery = after.Discovery
	current, err := PrepareRuntime(next, now)
	if err != nil {
		return Outcome{}, err
	}
	if err := retainedState(before.Discovery, after, first, original.Bootstrap.Review.NodeVersion); err != nil {
		return Outcome{}, err
	}
	final, err := ReviewTools(next, current, tools, now)
	if err != nil {
		return Outcome{}, err
	}
	second, err := BuildRuntimePlan(next, current, now)
	if err != nil || second.BootstrapRequired || len(second.Actions) != 0 {
		return Outcome{}, errors.New("verify frontend: runtime installation incomplete")
	}
	pending, err := missingTools(final.Lock)
	if err != nil || len(pending) > 0 {
		return Outcome{}, errors.New("verify frontend: package manager installation incomplete")
	}
	if err := retainedTools(before.Discovery, after.Discovery, initial.Lock, original.Bootstrap.Review.NodeVersion); err != nil {
		return Outcome{}, err
	}

	changes := []CapabilityChange{}
	for index, item := range final.Lock.Items {
		if item.Module != profile.ModuleFrontendNode || item.Capability == profileresolver.CapabilityFrontendBrowserTesting {
			continue
		}
		if item.State != lockfile.StateSatisfied {
			return Outcome{}, errors.New("verify frontend: unsatisfied target")
		}
		prior := initial.Lock.Items[index]
		if prior.State != item.State {
			changes = append(changes, CapabilityChange{Capability: item.Capability, Before: prior.State, After: item.State})
		}
	}
	return Outcome{ReviewID: initial.ID, Lock: final.Lock, Changes: changes, SecondPlan: "zero_actions"}, nil
}

func retainedState(before nodejs.Result, post PostFacts, first RuntimePlan, target string) error {
	after := post.Discovery
	if before.CurrentNodeID != after.CurrentNodeID || before.NVM.Loaded != after.NVM.Loaded {
		return errors.New("verify frontend: active environment changed")
	}
	if first.BootstrapRequired {
		if after.NVM.Directory != "$HOME/.nvm" {
			return errors.New("verify frontend: unexpected bootstrap location")
		}
	} else if after.NVM.Directory != before.NVM.Directory {
		return errors.New("verify frontend: NVM location changed")
	}
	if first.DefaultImpact == DefaultCreated {
		if strings.TrimPrefix(after.NVM.DefaultAlias, "v") != target || after.NVM.DefaultVersion != "v"+target {
			return errors.New("verify frontend: unexpected initial default")
		}
	} else if before.NVM.DefaultAlias != after.NVM.DefaultAlias || before.NVM.DefaultVersion != after.NVM.DefaultVersion {
		return errors.New("verify frontend: default selection changed")
	}
	matched := false
	for _, node := range after.Nodes {
		if node.Default && post.NewShellNode.Effective && post.NewShellNode.Manager == nodejs.ManagerNVM &&
			post.NewShellNode.ID == node.ID && post.NewShellNode.ResolvedPath == node.ResolvedPath &&
			post.NewShellNode.Version == node.Version && node.Version == after.NVM.DefaultVersion {
			matched = true
		}
	}
	if !matched {
		return errors.New("verify frontend: new shell default mismatch")
	}
	existing := map[string]nodejs.NodeInstallation{}
	for _, node := range before.Nodes {
		existing[node.ID] = node
	}
	for _, node := range after.Nodes {
		old, ok := existing[node.ID]
		if ok {
			if old != node {
				return errors.New("verify frontend: retained Node changed")
			}
			delete(existing, node.ID)
		} else if node.NormalizedVersion != target || len(first.Actions) == 0 {
			return errors.New("verify frontend: unexpected Node installation")
		}
	}
	if len(existing) != 0 {
		return errors.New("verify frontend: previous Node missing")
	}
	return nil
}

func retainedTools(before, after nodejs.Result, initial lockfile.Lock, target string) error {
	var owner string
	for _, node := range after.Nodes {
		if node.NormalizedVersion == target {
			owner = node.ID
		}
	}
	allowed := map[string]bool{}
	for _, item := range initial.Items {
		if item.Module == profile.ModuleFrontendNode && item.State == lockfile.StateInstallRequired &&
			(item.Capability == profileresolver.CapabilityFrontendNPM || optionalTool(item)) {
			allowed[item.Implementation.PackageID] = true
		}
	}
	existing := map[nodejs.PackageManager]int{}
	for _, pkg := range before.PackageManagers {
		existing[pkg]++
	}
	for _, pkg := range after.PackageManagers {
		if existing[pkg] > 0 {
			existing[pkg]--
			continue
		}
		if pkg.NodeInstallationID != owner || !allowed[pkg.Name] || pkg.CorepackProxy {
			return errors.New("verify frontend: unexpected tool or owner change")
		}
		delete(allowed, pkg.Name)
	}
	for _, count := range existing {
		if count != 0 {
			return errors.New("verify frontend: retained tool missing")
		}
	}
	if len(allowed) != 0 {
		return errors.New("verify frontend: selected tool missing")
	}
	return nil
}
