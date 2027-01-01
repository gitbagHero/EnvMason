package frontendinstall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"time"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
	"github.com/gitbagHero/EnvMason/internal/versiondata"
)

// Preview is an audit view, never a combined authorization. In particular,
// confirming an NVM bootstrap must not also authorize the initial default.
type Preview struct {
	// Only preparePreview sets this marker. Serialized audit output cannot
	// be used as the source of actions, even with a recomputed digest.
	issuedID          string
	issuedAt          time.Time
	DestinationDigest string             `json:"destination_digest"`
	ID                string             `json:"id"`
	Executable        bool               `json:"executable"`
	Confirmable       bool               `json:"confirmable"`
	Runtime           RuntimeReview      `json:"runtime"`
	BootstrapCheck    BootstrapPreflight `json:"bootstrap_check"`
	Node              RuntimePlan        `json:"node_plan"`
	Tools             ToolReview         `json:"tools"`
	Packages          ToolPlan           `json:"tool_plan"`
	ActionCount       int                `json:"action_count"`
	KnownBytes        int64              `json:"known_bytes"`
	UnknownDownloads  int                `json:"unknown_downloads"`
}

// PreparePreview takes a discovery snapshot collected after fetching the
// metadata. Only pinned files and selected, missing packages are fetched.
func PreparePreview(ctx context.Context, input RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation) (Preview, error) {
	client := bootstrapClient()
	defer client.CloseIdleConnections()
	return preparePreview(ctx, input, tools, location, client, time.Now, bootstrapFiles(), func(ctx context.Context, file BootstrapFile) error {
		return checkDownload(ctx, client, file)
	})
}

func preparePreview(ctx context.Context, input RuntimeInput, tools versiondata.ToolSnapshot, location BootstrapLocation,
	client *http.Client, now func() time.Time, pins []BootstrapFile, check func(context.Context, BootstrapFile) error) (Preview, error) {
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	var existing *initialState
	input.initialized = ""
	if input.Discovery.NVM.State == nodejs.StateInstalled && len(input.Discovery.Nodes) == 0 {
		if !initialDiscovery(input.Discovery) {
			return Preview{}, errInitialization
		}
		var err error
		existing, err = inspectInitialization(location, pins)
		if err != nil {
			return Preview{}, err
		}
		input.initialized = existing.manifest
	}
	at := now()
	runtime, err := PrepareRuntime(input, at)
	if err != nil {
		return Preview{}, err
	}
	node, err := BuildRuntimePlan(input, runtime, at)
	if err != nil {
		return Preview{}, err
	}
	selected, err := ReviewTools(input, runtime, tools, at)
	if err != nil {
		return Preview{}, err
	}
	if _, err = missingTools(selected.Lock); err != nil {
		return Preview{}, err
	}
	if len(runtime.Retain) > 0 {
		merge, err := inspectMerge(ctx, location, input.Discovery, runtime, selected)
		if err != nil {
			return Preview{}, err
		}
		node.Merge = &merge
		node, err = sealRuntimePlan(node)
		if err != nil {
			return Preview{}, err
		}
	}
	catalog, err := NodeCatalog(input.Snapshot, at)
	if err != nil {
		return Preview{}, err
	}
	resolution, _, err := runtimeResolution(input, catalog)
	if err != nil {
		return Preview{}, err
	}
	bootstrap := BootstrapInput{Resolution: resolution, NVM: input.Discovery.NVM}
	var home os.FileInfo
	if node.BootstrapRequired {
		home, err = inspectDestination(location)
		if err != nil {
			return Preview{}, err
		}
	}
	verified, err := preflightBootstrap(ctx, bootstrap, runtime.Bootstrap, location, now, check)
	if err != nil {
		return Preview{}, err
	}
	node, err = withDistribution(ctx, client, node, now)
	if err != nil {
		return Preview{}, err
	}
	archives, err := checkToolArchives(ctx, input, runtime, tools, selected, client, now)
	if err != nil {
		return Preview{}, err
	}
	packages, err := buildToolPlan(node, runtime, selected, archives)
	if err != nil {
		return Preview{}, err
	}
	if node.Merge != nil {
		after, err := inspectMerge(ctx, location, input.Discovery, runtime, selected)
		if err != nil {
			return Preview{}, err
		}
		if *node.Merge != after {
			return Preview{}, errMergeDrift
		}
	}
	if existing != nil {
		after, err := inspectInitialization(location, pins)
		if err != nil || !existing.same(after) {
			return Preview{}, errInitialization
		}
	}
	if home != nil {
		current, err := inspectDestination(location)
		if err != nil || !os.SameFile(home, current) {
			return Preview{}, errors.New("frontend preview: bootstrap location changed during package checks")
		}
	}
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	final, err := ReviewTools(input, runtime, tools, now())
	if err != nil || !reflect.DeepEqual(final, selected) {
		return Preview{}, errors.New("frontend preview: snapshot expired or changed")
	}
	value := Preview{
		Runtime: runtime, BootstrapCheck: verified, Node: node, Tools: selected, Packages: packages,
		ActionCount: len(runtime.Bootstrap.Actions) + len(node.Actions) + len(packages.Actions),
		KnownBytes:  int64(verified.VerifiedBytes),
	}
	for _, action := range node.Actions {
		if action.Download.Bytes == nil {
			value.UnknownDownloads++
		} else {
			value.KnownBytes += *action.Download.Bytes
		}
	}
	for _, entry := range packages.Evidence.Archives {
		value.KnownBytes += int64(entry.Bytes)
	}
	value.DestinationDigest, err = destinationDigest(home, existing, node.Merge)
	if err != nil {
		return Preview{}, err
	}
	result, err := sealPreview(value)
	if err != nil {
		return Preview{}, err
	}
	result.issuedAt = now().UTC()
	if result.issuedAt.Before(result.Node.CreatedAt) || !result.issuedAt.Before(result.Node.ExpiresAt) {
		return Preview{}, errStage
	}
	result.issuedID = result.ID
	return result, nil
}

func sealPreview(value Preview) (Preview, error) {
	value.ID = ""
	data, err := json.Marshal(value)
	if err != nil {
		return Preview{}, errors.New("frontend preview: unable to encode result")
	}
	value.ID = digest(data)
	return value, nil
}

// Bind the actual destination without exposing paths or file identities.
// An unrelated change to the home directory's contents is immaterial.
func destinationDigest(home os.FileInfo, initial *initialState, merge *MergeEvidence) (string, error) {
	if merge != nil {
		return merge.StateDigest, nil
	}
	if initial != nil {
		home = initial.entries[0]
	}
	if home == nil {
		return "", errInitialization
	}
	stamp, ok := mergeStamp(home)
	if !ok {
		return "", errInitialization
	}
	stamp.Size, stamp.Modified = 0, 0
	stamps := []fileStamp{stamp}
	if initial != nil {
		for _, entry := range initial.entries[1:] {
			item, ok := mergeStamp(entry)
			if !ok {
				return "", errInitialization
			}
			stamps = append(stamps, item)
		}
	}
	data, err := json.Marshal(stamps)
	if err != nil {
		return "", errInitialization
	}
	return digest(data), nil
}
