package frontendinstall

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/gitbagHero/EnvMason/internal/adapter/nodejs"
)

var errInitialization = errors.New("NVM preflight: existing directory does not match initial bootstrap")

func bootstrapMode(name string) os.FileMode {
	if name == "nvm-exec" {
		return 0700
	}
	return 0600
}

// Only the two missing paths of a fresh bootstrap and an unloaded shell
// can be explained by the exact three-file snapshot. Keep I06 unchanged.
func initialDiscovery(result nodejs.Result) bool {
	if result.State != nodejs.StateNotInstalled || result.NVM.State != nodejs.StateInstalled || result.NVM.Directory != "$HOME/.nvm" ||
		result.NVM.Loaded || known(result.NVM.DefaultAlias) || known(result.NVM.DefaultVersion) ||
		result.CurrentNodeID != "" || len(result.Nodes) != 0 || len(result.PackageManagers) != 0 {
		return false
	}
	for _, finding := range result.Findings {
		switch finding.Code {
		case "NVM_NOT_LOADED", "NVM_VERSIONS_UNAVAILABLE", "NVM_DEFAULT_ALIAS_UNAVAILABLE":
		default:
			return false
		}
	}
	return true
}

type initialState struct {
	manifest string
	entries  []os.FileInfo
}

func (s *initialState) same(other *initialState) bool {
	if s.manifest != other.manifest || len(s.entries) != len(other.entries) {
		return false
	}
	for i, f := range s.entries {
		if !os.SameFile(f, other.entries[i]) || !f.ModTime().Equal(other.entries[i].ModTime()) {
			return false
		}
	}
	return true
}

// Keep file identities private. Opening relative to the inspected root
// also bounds a racing replacement to the fixture being reviewed.
func inspectInitialization(location BootstrapLocation, pins []BootstrapFile) (*initialState, error) {
	home, err := inspectHome(location)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(location.Home)
	if err != nil {
		return nil, errInitialization
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(home, opened) {
		return nil, errInitialization
	}
	dir, err := root.Lstat(".nvm")
	if err != nil || dir.Mode() != os.ModeDir|0700 || !safeHome(dir) {
		return nil, errInitialization
	}
	nvm, err := root.OpenRoot(".nvm")
	if err != nil {
		return nil, errInitialization
	}
	defer nvm.Close()
	opened, err = nvm.Stat(".")
	if err != nil || !os.SameFile(dir, opened) {
		return nil, errInitialization
	}
	handle, err := nvm.Open(".")
	if err != nil {
		return nil, errInitialization
	}
	defer handle.Close()
	names, err := handle.Readdirnames(len(pins) + 1)
	if err != nil || len(names) != len(pins) {
		return nil, errInitialization
	}
	data, err := json.Marshal(pins)
	if err != nil {
		return nil, errInitialization
	}
	state := &initialState{manifest: digest(data), entries: []os.FileInfo{home, dir}}
	for _, pin := range pins {
		if !slices.Contains(names, pin.Name) {
			return nil, errInitialization
		}
		info, err := inspectPin(nvm, pin)
		if err != nil {
			return nil, err
		}
		state.entries = append(state.entries, info)
	}
	return state, nil
}

func inspectPin(root *os.Root, pin BootstrapFile) (os.FileInfo, error) {
	before, err := root.Lstat(pin.Name)
	if err != nil || !safePin(before, pin) {
		return nil, errInitialization
	}
	f, err := root.OpenFile(pin.Name, readPinFlags, 0)
	if err != nil {
		return nil, errInitialization
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || !safePin(opened, pin) {
		return nil, errInitialization
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(pin.Bytes)+1))
	if err != nil || len(b) != pin.Bytes || digest(b) != pin.Digest {
		return nil, errInitialization
	}
	return opened, nil
}
