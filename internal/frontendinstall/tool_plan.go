package frontendinstall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/profileresolver"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

type ToolPlan struct {
	ID              string        `json:"id"`
	CreatedAt       time.Time     `json:"created_at"`
	ExpiresAt       time.Time     `json:"expires_at"`
	Executable      bool          `json:"executable"`
	Confirmable     bool          `json:"confirmable"`
	RuntimePlanID   string        `json:"runtime_plan_id"`
	RuntimeRequired bool          `json:"runtime_required"`
	Evidence        ArchiveReview `json:"evidence"`
	Actions         []plan.Action `json:"actions"`
}

// PrepareToolPlan is an online preview. It never installs or enables tools.
func PrepareToolPlan(ctx context.Context, input RuntimeInput, runtime RuntimeReview, tools versiondata.ToolSnapshot, review ToolReview) (ToolPlan, error) {
	client := bootstrapClient()
	defer client.CloseIdleConnections()
	return prepareToolPlan(ctx, input, runtime, tools, review, client, time.Now)
}

func prepareToolPlan(ctx context.Context, input RuntimeInput, runtime RuntimeReview, tools versiondata.ToolSnapshot, review ToolReview, client *http.Client, now func() time.Time) (ToolPlan, error) {
	node, err := BuildRuntimePlan(input, runtime, now())
	if err != nil {
		return ToolPlan{}, err
	}
	evidence, err := checkToolArchives(ctx, input, runtime, tools, review, client, now)
	if err != nil {
		return ToolPlan{}, err
	}
	return buildToolPlan(node, runtime, review, evidence)
}

func buildToolPlan(node RuntimePlan, runtime RuntimeReview, review ToolReview, evidence ArchiveReview) (ToolPlan, error) {
	result := ToolPlan{CreatedAt: node.CreatedAt, ExpiresAt: node.ExpiresAt, RuntimePlanID: node.ID, RuntimeRequired: len(node.Actions) > 0,
		Evidence: evidence, Actions: []plan.Action{}}
	for _, item := range review.Lock.Items {
		if !optionalTool(item) || item.State != lockfile.StateInstallRequired {
			continue
		}
		action, err := toolAction(review, evidence, item, runtime.Bootstrap.Review.NodeVersion)
		if err != nil {
			return ToolPlan{}, err
		}
		result.Actions = append(result.Actions, action)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return ToolPlan{}, errors.New("plan tools: cannot encode plan")
	}
	result.ID = digest(data)
	return result, nil
}

func optionalTool(item lockfile.Item) bool {
	return item.Capability == profileresolver.CapabilityFrontendCorepack || item.Capability == profileresolver.CapabilityFrontendPNPM
}

func missingTools(lock lockfile.Lock) (map[string]bool, error) {
	needed := map[string]bool{}
	for _, item := range lock.Items {
		if !optionalTool(item) {
			continue
		}
		switch item.State {
		case lockfile.StateInstallRequired:
			needed[item.Implementation.PackageID] = true
		case lockfile.StateSatisfied:
			continue
		default:
			return nil, errors.New("plan tools: existing or unresolved tool requires separate review")
		}
	}
	return needed, nil
}

func toolAction(review ToolReview, evidence ArchiveReview, item lockfile.Item, node string) (plan.Action, error) {
	name := item.Implementation.PackageID
	var total int64
	action := plan.Action{
		ID: "install-frontend-" + name, ToolID: item.Implementation.ToolID, Adapter: "npm", Operation: "install_package", TargetVersion: item.Implementation.Version,
		Risk: plan.RiskR2, Dependencies: []string{}, Confirmation: plan.Confirmation{Required: true, Scope: "plan"},
		Download: plan.Download{State: "known", Bytes: &total},
		Preconditions: []plan.Check{
			{Kind: "tool_review_matches", Subject: "frontend_node", Expected: review.ID},
			{Kind: "lock_id_matches", Subject: "frontend_node", Expected: review.Lock.ID},
			{Kind: "target_nvm_version", Subject: "runtime.node", Expected: node},
			{Kind: "path_absent", Subject: "$NODE_ROOT/bin/" + name, Expected: "true"},
			{Kind: "package_absent", Subject: name, Expected: "true"},
			{Kind: "install_scripts", Subject: name, Expected: "disabled"},
			{Kind: "automatic_bin_links", Subject: name, Expected: "disabled"},
		},
		Verifications: []plan.Check{
			{Kind: "tool_version", Subject: name, Expected: item.Implementation.Version},
			{Kind: "owned_by_node", Subject: name, Expected: node},
			{Kind: "only_new_command", Subject: "$NODE_ROOT/bin", Expected: name},
			{Kind: "unchanged", Subject: "other_runtimes", Expected: "true"},
			{Kind: "unchanged", Subject: "default_alias", Expected: "true"},
			{Kind: "unchanged", Subject: "project_files", Expected: "true"},
		},
		Recovery: plan.Recovery{Mode: "manual", Summary: "Stop on failure and inspect the target Node. Removing partial packages or commands requires separate explicit R3 confirmation."},
	}
	var command VerifiedArchive
	for _, release := range review.Releases {
		native := name == "pnpm" && release.Name == "@pnpm/exe.darwin-arm64"
		if release.Name != name && !native {
			continue
		}
		var archive VerifiedArchive
		for _, candidate := range evidence.Archives {
			if candidate.Package == release.Name {
				archive = candidate
				break
			}
		}
		if archive.Bytes <= 0 || archive.EntryDigest == "" {
			return plan.Action{}, errors.New("plan tools: missing verified archive")
		}
		total += int64(archive.Bytes)
		action.Preconditions = append(action.Preconditions, plan.Check{Kind: "archive_integrity", Subject: release.Tarball, Expected: release.Integrity})
		// pnpm 12 ships a placeholder in the main package. Only the platform
		// package provides the actual executable.
		if native {
			action.Operation = "install_native_package"
			action.Preconditions = append(action.Preconditions, plan.Check{Kind: "package_absent", Subject: release.Name, Expected: "true"})
		}
		if native || command.Entry == "" {
			command = archive
		}
	}
	if command.Entry == "" {
		return plan.Action{}, errors.New("plan tools: no selected entry")
	}
	action.Verifications = append(action.Verifications, plan.Check{Kind: "entry_sha256", Subject: command.Package + "/" + command.Entry, Expected: command.EntryDigest})
	return action, nil
}
