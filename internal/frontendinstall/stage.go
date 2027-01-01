package frontendinstall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"time"

	"github.com/gitbagHero/EnvMason/internal/plan"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

type Stage string

const (
	StageBootstrap Stage = "bootstrap_nvm"
	StageNode      Stage = "install_node"
	StageTools     Stage = "install_tools"
	StageNone      Stage = "no_changes"
)

// StageReview is an audit view of the first outstanding stage only.
// Its ID is never an executable Plan ID or a confirmation receipt.
type StageReview struct {
	ID                 string        `json:"id"`
	Stage              Stage         `json:"stage"`
	PreviewID          string        `json:"preview_id"`
	CandidateID        string        `json:"candidate_id,omitempty"`
	ReviewID           string        `json:"review_id,omitempty"`
	LockID             string        `json:"lock_id"`
	CreatedAt          time.Time     `json:"created_at"`
	ExpiresAt          time.Time     `json:"expires_at"`
	Risk               plan.Risk     `json:"risk"`
	DefaultImpact      DefaultImpact `json:"default_impact,omitempty"`
	FutureConfirmation string        `json:"future_confirmation"`
	Confirmable        bool          `json:"confirmable"`
	Executable         bool          `json:"executable"`
	Actions            []plan.Action `json:"actions"`
}

var errStage = errors.New("frontend stage: invalid or stale preview, prepare a new review")

// ReviewNextStage accepts a core-issued in-memory preview and a separately
// retained ID. It neither accepts a caller-selected stage nor calls an adapter
// to install anything. The newer observation must use the original catalogs.
func ReviewNextStage(ctx context.Context, fresh RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation, reviewed Preview, reviewedID string) (StageReview, error) {
	return reviewNextStage(ctx, fresh, tools, location, reviewed, reviewedID, time.Now, bootstrapFiles())
}

func reviewNextStage(ctx context.Context, fresh RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation, p Preview, id string, now func() time.Time, pins []BootstrapFile) (StageReview, error) {
	if err := recheckPreview(ctx, fresh, tools, location, p, id, now, pins); err != nil {
		return StageReview{}, err
	}
	return selectStage(p)
}

// Recheck local evidence offline. Never move the catalog/Plan time window
// forward to match a newer observation.
func recheckPreview(ctx context.Context, fresh RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation, p Preview, id string, now func() time.Time, pins []BootstrapFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	at := now()
	if id == "" || p.issuedID != id || p.ID != id || p.Executable || p.Confirmable ||
		p.issuedAt.Before(p.Node.CreatedAt) || !fresh.ObservedAt.After(p.issuedAt) || fresh.ObservedAt.After(at) || !at.Before(p.Node.ExpiresAt) {
		return errStage
	}
	sealed, err := sealPreview(p)
	if err != nil || sealed.ID != id {
		return errStage
	}
	fresh.ObservedAt = p.Node.CreatedAt
	fresh.initialized = ""
	var home os.FileInfo
	var initial *initialState
	switch {
	case p.Node.BootstrapRequired:
		home, err = inspectDestination(location)
	case p.Runtime.InitializedManifest != "":
		initial, err = inspectInitialization(location, pins)
		if err == nil {
			fresh.initialized = initial.manifest
		}
	case p.Node.Merge == nil:
		return errStage
	}
	if err != nil {
		return err
	}
	runtime, err := PrepareRuntime(fresh, at)
	if err != nil || !reflect.DeepEqual(runtime, p.Runtime) {
		return errStage
	}
	if p.Node.Merge != nil {
		current, err := inspectMerge(ctx, location, fresh.Discovery, runtime, p.Tools)
		if err != nil {
			return err
		}
		if current != *p.Node.Merge {
			return errMergeDrift
		}
	}
	destination, err := destinationDigest(home, initial, p.Node.Merge)
	if err != nil || destination != p.DestinationDigest {
		return errStage
	}
	selected, err := ReviewTools(fresh, runtime, tools, now())
	if err != nil || !reflect.DeepEqual(selected, p.Tools) {
		return errStage
	}
	return ctx.Err()
}

func selectStage(p Preview) (StageReview, error) {
	bootstrap := p.Runtime.Bootstrap
	value := StageReview{PreviewID: p.ID, CreatedAt: p.Node.CreatedAt, ExpiresAt: p.Node.ExpiresAt,
		Risk: plan.RiskR2, FutureConfirmation: "plan_and_stage_review"}
	switch {
	case len(bootstrap.Actions) > 0:
		value.Stage = StageBootstrap
		value.CandidateID, value.ReviewID, value.LockID = bootstrap.ID, bootstrap.Review.ID, bootstrap.Review.LockID
		value.Actions = bootstrap.Actions
	case len(p.Node.Actions) > 0:
		value.Stage = StageNode
		value.CandidateID, value.ReviewID, value.LockID = p.Node.ID, p.Runtime.ID, p.Runtime.Lock.ID
		value.DefaultImpact = p.Node.DefaultImpact
		if value.DefaultImpact == DefaultCreated {
			value.Risk = plan.RiskR3
			value.FutureConfirmation = "explicit_initial_default"
		}
		value.Actions = p.Node.Actions
	case len(p.Packages.Actions) > 0:
		value.Stage = StageTools
		value.CandidateID, value.ReviewID, value.LockID = p.Packages.ID, p.Tools.ID, p.Tools.Lock.ID
		value.Actions = p.Packages.Actions
	default:
		value.Stage, value.LockID = StageNone, p.Tools.Lock.ID
		value.Risk, value.FutureConfirmation = plan.RiskR0, "none"
		value.Actions = []plan.Action{}
	}
	for _, action := range value.Actions {
		if !value.permits(action) {
			return StageReview{}, errStage
		}
	}
	// Hash the complete view and detach all slices and download byte pointers
	// from the original preview, including nested checks.
	data, err := json.Marshal(value)
	if err != nil {
		return StageReview{}, errStage
	}
	var result StageReview
	if json.Unmarshal(data, &result) != nil {
		return StageReview{}, errStage
	}
	result.ID = digest(data)
	return result, nil
}

func (s StageReview) permits(a plan.Action) bool {
	if a.Risk != s.Risk || !a.Confirmation.Required || a.Confirmation.Scope != "plan" ||
		a.ElevationRequired || a.RestartRequired || len(a.Dependencies) > 0 || len(a.Preconditions) == 0 || len(a.Verifications) == 0 ||
		a.Recovery.Mode != "manual" || a.Recovery.Summary == "" || a.Download.State != "known" || a.Download.Bytes == nil || *a.Download.Bytes <= 0 {
		return false
	}
	switch s.Stage {
	case StageBootstrap:
		return len(s.Actions) == 1 && a.Adapter == "nvm" && a.ToolID == "manager.nvm" && a.Operation == "bootstrap"
	case StageNode:
		return len(s.Actions) == 1 && a.Adapter == "nvm" && a.ToolID == "runtime.node" && a.Operation == "install_version" &&
			(s.DefaultImpact == DefaultCreated || s.DefaultImpact == DefaultUnchanged)
	case StageTools:
		return a.Adapter == "npm" && (a.ToolID == plan.NodeToolCorepack && a.Operation == "install_package" ||
			a.ToolID == plan.NodeToolPNPM && (a.Operation == "install_package" || a.Operation == "install_native_package"))
	}
	return false
}
