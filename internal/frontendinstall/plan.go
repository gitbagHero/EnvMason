package frontendinstall

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"time"

	"github.com/gitbagHero/EnvMason/internal/lockfile"
	"github.com/gitbagHero/EnvMason/internal/plan"
)

// BootstrapPlan is a review-only snapshot. It has no public Plan schema
// version and cannot be passed to the executor. The action describes the
// confirmation a future installation would require.
type BootstrapPlan struct {
	ID          string          `json:"id"`
	CreatedAt   time.Time       `json:"created_at"`
	ExpiresAt   time.Time       `json:"expires_at"`
	Executable  bool            `json:"executable"`
	Confirmable bool            `json:"confirmable"`
	Target      lockfile.Target `json:"target"`
	Review      BootstrapReview `json:"review"`
	Actions     []plan.Action   `json:"actions"`
}

// BuildBootstrapPlan binds the original resolution time so rebuilding from
// the same snapshot cannot renew the review window or change the Plan ID.
func BuildBootstrapPlan(input BootstrapInput, review BootstrapReview, now time.Time) (BootstrapPlan, error) {
	created := input.Resolution.GeneratedAt.UTC()
	expires := created.Add(plan.DefaultTTL)
	if created.IsZero() || now.Before(created) || !now.Before(expires) {
		return BootstrapPlan{}, errors.New("build NVM bootstrap plan: resolution is missing, in the future or expired")
	}
	current, err := PrepareBootstrapReview(input)
	if err != nil {
		return BootstrapPlan{}, err
	}
	if !reflect.DeepEqual(current, review) {
		return BootstrapPlan{}, errors.New("build NVM bootstrap plan: review does not match current facts and pins")
	}
	value := BootstrapPlan{
		CreatedAt: created, ExpiresAt: expires,
		Target: input.Resolution.Target, Review: current, Actions: []plan.Action{},
	}
	if !current.PreserveExisting {
		value.Actions = append(value.Actions, bootstrapAction(current))
	}
	data, err := json.Marshal(value)
	if err != nil {
		return BootstrapPlan{}, errors.New("build NVM bootstrap plan: cannot encode snapshot")
	}
	value.ID = digest(data)
	return value, nil
}

// RenderBootstrapPlan re-derives every field before emitting the review.
// A caller-supplied ID alone is never evidence of a valid action.
func RenderBootstrapPlan(input BootstrapInput, value BootstrapPlan, now time.Time) ([]byte, error) {
	expected, err := BuildBootstrapPlan(input, value.Review, now)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(value, expected) {
		return nil, errors.New("render NVM bootstrap plan: plan differs from the reviewed change")
	}
	data, err := json.MarshalIndent(expected, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func bootstrapAction(review BootstrapReview) plan.Action {
	const directory = "$NVM_DIR"
	var total int64
	checks := []plan.Check{
		{Kind: "lock_id_matches", Subject: "frontend_node", Expected: review.LockID},
		{Kind: "bootstrap_review_matches", Subject: "manager.nvm", Expected: review.ID},
		{Kind: "path_absent", Subject: directory, Expected: "true"},
	}
	verify := []plan.Check{
		{Kind: "directory_mode", Subject: directory, Expected: "0700"},
		{Kind: "directory_entry_count", Subject: directory, Expected: strconv.Itoa(len(review.CreateFiles))},
	}
	for _, file := range review.CreateFiles {
		total += int64(file.Bytes)
		checks = append(checks, plan.Check{Kind: "download_sha256", Subject: file.URI, Expected: file.Digest})
		mode := "0600"
		if file.Name == "nvm-exec" {
			mode = "0700"
		}
		path := directory + "/" + file.Name
		verify = append(verify,
			plan.Check{Kind: "regular_file_sha256", Subject: path, Expected: file.Digest},
			plan.Check{Kind: "file_mode", Subject: path, Expected: mode},
		)
	}
	verify = append(verify,
		plan.Check{Kind: "unchanged", Subject: "shell_profiles", Expected: "true"},
		plan.Check{Kind: "unchanged", Subject: "node_installations", Expected: "true"},
		plan.Check{Kind: "unchanged", Subject: "default_alias", Expected: "true"},
	)
	return plan.Action{
		ID: "bootstrap-nvm", ToolID: "manager.nvm", Operation: "bootstrap", Adapter: "nvm",
		TargetVersion: review.BootstrapVersion, Risk: plan.RiskR2, Dependencies: []string{},
		Confirmation:  plan.Confirmation{Required: true, Scope: "plan"},
		Download:      plan.Download{State: "known", Bytes: &total},
		Preconditions: checks, Verifications: verify,
		Recovery: plan.Recovery{Mode: "manual", Summary: "Stop on failure and preserve any partial files for inspection. Removal requires a separate R3 Plan and explicit confirmation."},
	}
}
