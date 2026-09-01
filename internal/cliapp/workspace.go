package cliapp

import "github.com/chebizarro/nostrig/internal/workspace"

// WorkspaceOverrideRequest decouples explicit CLI-presence tracking from
// Cobra. Set booleans preserve intentionally supplied empty values so strict
// validation cannot be bypassed.
type WorkspaceOverrideRequest struct {
	RepositoryAddr    string
	RepositoryAddrSet bool
	Relays            []string
	RelaysSet         bool
	SignerRef         string
	SignerRefSet      bool
	IndexPath         string
	IndexPathSet      bool
}

func WorkspaceOverrides(request WorkspaceOverrideRequest) workspace.Overrides {
	overrides := workspace.Overrides{}
	if request.RepositoryAddrSet {
		value := request.RepositoryAddr
		overrides.RepositoryAddr = &value
	}
	if request.RelaysSet {
		values := append([]string(nil), request.Relays...)
		overrides.Relays = &values
	}
	if request.SignerRefSet {
		value := request.SignerRef
		overrides.SignerRef = &value
	}
	if request.IndexPathSet {
		value := request.IndexPath
		overrides.IndexPath = &value
	}
	return overrides
}
