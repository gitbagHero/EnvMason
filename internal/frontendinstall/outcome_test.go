package frontendinstall

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

func mustTools(t *testing.T, input RuntimeInput, tools versiondata.ToolSnapshot) ToolReview {
	t.Helper()
	value, err := ReviewTools(input, mustRuntime(t, input), tools, input.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func firstInstallFacts(i RuntimeInput) PostFacts {
	after := withTargetTools(i).Discovery
	after.NVM.Directory = "$HOME/.nvm"
	after.NVM.DefaultAlias = "v26.15.1"
	after.CurrentNodeID = ""
	for idx := range after.Nodes {
		n := &after.Nodes[idx]
		n.Effective, n.InPATH = false, false
		n.Path = strings.ReplaceAll(n.Path, "/Users/private", "$HOME")
		n.ResolvedPath = n.Path
	}
	for idx := range after.PackageManagers {
		tool := &after.PackageManagers[idx]
		tool.Path = strings.ReplaceAll(tool.Path, "/Users/private", "$HOME")
		tool.ResolvedPath = strings.ReplaceAll(tool.ResolvedPath, "/Users/private", "$HOME")
	}
	shell := after.Nodes[0]
	shell.Effective, shell.InPATH = true, true
	return PostFacts{ObservedAt: i.ObservedAt.Add(time.Minute), Discovery: after, NewShellNode: shell}
}

func TestReconcileFromEmpty(t *testing.T) {
	input, tools := selectedTools(true, true)
	before := mustTools(t, input, tools)
	post := firstInstallFacts(input)
	got, err := Reconcile(input, tools, before, post, post.ObservedAt)
	if err != nil {
		t.Fatal(err)
	}
	if got.Lock.Summary.Satisfied != 4 || len(got.Changes) != 4 || got.SecondPlan != "zero_actions" || got.ReviewID != before.ID ||
		!reflect.DeepEqual(got.Lock.Sources, before.Lock.Sources) || lockfile.Validate(got.Lock) != nil {
		t.Fatal("incorrect post state")
	}
	data, err := json.Marshal(got)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatal("private evidence in result")
	}
	input.Discovery = post.Discovery
	input.ObservedAt = post.ObservedAt
	resolved := mustTools(t, input, tools)
	if !reflect.DeepEqual(resolved.Lock, got.Lock) {
		t.Fatal("second resolution changed the Lock")
	}
	post.ObservedAt = post.ObservedAt.Add(time.Minute)
	again, err := Reconcile(input, tools, resolved, post, post.ObservedAt)
	if err != nil || len(again.Changes) != 0 || again.SecondPlan != "zero_actions" {
		t.Fatalf("not idempotent: %v", err)
	}
}

func TestReconcileRetainsOldDefault(t *testing.T) {
	input := runtimeInput("20.19.0")
	input.Discovery.NVM.DefaultAlias = "20.19.0"
	tools := versiondata.ToolSnapshot{}
	before := mustTools(t, input, tools)
	after := runtimeInput("20.19.0", "26.15.1").Discovery
	after.NVM.DefaultAlias = "20.19.0"
	post := PostFacts{ObservedAt: input.ObservedAt.Add(time.Minute), Discovery: after, NewShellNode: after.Nodes[0]}
	got, err := Reconcile(input, tools, before, post, post.ObservedAt)
	if err != nil || got.Lock.Summary.Satisfied != 2 || len(got.Changes) != 2 {
		t.Fatalf("coexistence failed: %v", err)
	}
	for name, mutate := range map[string]func(*PostFacts){
		"changed alias":       func(f *PostFacts) { f.Discovery.NVM.DefaultAlias = "20" },
		"missing old version": func(f *PostFacts) { f.Discovery.Nodes = f.Discovery.Nodes[1:] },
		"old npm replaced":    func(f *PostFacts) { f.Discovery.PackageManagers[0].Version = "11.22.0" },
		"added version": func(f *PostFacts) {
			f.Discovery = runtimeInput("20.19.0", "26.15.1", "24.0.0").Discovery
			f.Discovery.NVM.DefaultAlias = "20.19.0"
		},
		"wrong shell": func(f *PostFacts) { f.NewShellNode = f.Discovery.Nodes[1]; f.NewShellNode.Effective = true },
	} {
		t.Run(name, func(t *testing.T) {
			changed := post
			changed.Discovery.PackageManagers = append([]nodejs.PackageManager{}, post.Discovery.PackageManagers...)
			mutate(&changed)
			if _, err := Reconcile(input, tools, before, changed, changed.ObservedAt); err == nil {
				t.Fatal("unexpected convergence")
			}
		})
	}
}

func TestReconcileRejectsFalseSuccess(t *testing.T) {
	input, tools := selectedTools(true, true)
	for name, mutate := range map[string]func(*ToolReview, *PostFacts){
		"tampered":                 func(r *ToolReview, p *PostFacts) { r.Lock.ID = "private" },
		"before":                   func(r *ToolReview, p *PostFacts) { p.ObservedAt = input.ObservedAt },
		"expired catalog":          func(r *ToolReview, p *PostFacts) { p.ObservedAt = p.ObservedAt.Add(7 * time.Hour) },
		"wrong root":               func(r *ToolReview, p *PostFacts) { p.Discovery.NVM.Directory = "/private" },
		"wrong alias":              func(r *ToolReview, p *PostFacts) { p.Discovery.NVM.DefaultAlias = "node" },
		"wrong shell path":         func(r *ToolReview, p *PostFacts) { p.NewShellNode.Path = "/private" },
		"wrong shell architecture": func(r *ToolReview, p *PostFacts) { p.NewShellNode.Architecture = "amd64" },
		"not default":              func(r *ToolReview, p *PostFacts) { p.NewShellNode.Default = false },
		"not in PATH":              func(r *ToolReview, p *PostFacts) { p.NewShellNode.InPATH = false },
		"wrong shell binary":       func(r *ToolReview, p *PostFacts) { p.NewShellNode.ResolvedPath = "/private" },
		"active changed": func(r *ToolReview, p *PostFacts) {
			p.Discovery.Nodes[0].Effective = true
			p.Discovery.CurrentNodeID = p.Discovery.Nodes[0].ID
		},
		"missing": func(r *ToolReview, p *PostFacts) { p.Discovery.PackageManagers = p.Discovery.PackageManagers[:2] },
		"extra": func(r *ToolReview, p *PostFacts) {
			p.Discovery.PackageManagers = append(p.Discovery.PackageManagers, nodejs.PackageManager{Name: "yarn"})
		},
		"proxy":    func(r *ToolReview, p *PostFacts) { p.Discovery.PackageManagers[1].CorepackProxy = true },
		"conflict": func(r *ToolReview, p *PostFacts) { p.Discovery.PackageManagers[1].Version = "99.0.0" },
	} {
		t.Run(name, func(t *testing.T) {
			post := firstInstallFacts(input)
			review := mustTools(t, input, tools)
			mutate(&review, &post)
			got, err := Reconcile(input, tools, review, post, post.ObservedAt)
			if err == nil || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(got, Outcome{}) {
				t.Fatalf("unsafe success: %v", err)
			}
		})
	}
}

func TestReconcileRejectsExistingProxyAsNativeTool(t *testing.T) {
	input, tools := selectedTools(true, true)
	input = withTargetTools(input)
	for i, tool := range input.Discovery.PackageManagers {
		if tool.Name == "pnpm" {
			input.Discovery.PackageManagers[i].CorepackProxy = true
			input.Discovery.PackageManagers[i].ProviderVersion = "0.37.0"
		}
	}
	if _, err := PrepareRuntime(input, input.ObservedAt); err == nil {
		t.Fatal("proxy reported as a verified pnpm installation")
	}
	for i, tool := range input.Discovery.PackageManagers {
		if tool.Name == "pnpm" {
			input.Discovery.PackageManagers[i].Version = "unknown"
		}
	}
	review := mustTools(t, input, tools)
	if _, err := missingTools(review.Lock); err == nil {
		t.Fatal("would replace or accept a Corepack proxy")
	}
}
