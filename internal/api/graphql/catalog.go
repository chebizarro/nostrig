package graphql

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Catalog versions. They are on the wire so an integration can detect that the
// contract it generated its client from has moved.
const (
	MutationCatalogVersion = "manifest.api.mutation-catalog.v1"
	ReadCatalogVersion     = "manifest.api.read-catalog.v1"
)

// MutationSpecV1 is one publishable method as the public contract states it.
type MutationSpecV1 struct {
	Method         string
	Mutation       string
	Resource       string
	Revision       string
	CLIOperation   string
	OfflineQueue   string
	Aliases        []string
	RequiredParams []string
	OptionalParams []string
	AllowedRoles   []string
}

// MutationCatalogV1 is the complete publishable method surface.
type MutationCatalogV1 struct {
	Version string
	Methods []MutationSpecV1
}

// ReadSpecV1 is one non-mutating method this facade answers.
type ReadSpecV1 struct {
	Method         string
	Resource       string
	RequiredParams []string
	OptionalParams []string
	AllowedRoles   []string
}

// ReadCatalogV1 is the complete read surface this facade authorizes against.
type ReadCatalogV1 struct {
	Version string
	Methods []ReadSpecV1
}

// MutationCatalog derives the public mutation contract from the coordinator's
// own method registry.
//
// It is generated rather than restated for the same reason the bd command
// catalog is: a hand-written contract drifts from the surface it claims to
// describe, and the drift is invisible until a client signs a request the
// coordinator refuses. A checked-in golden asserts the generated result, so a
// registry change that alters the public contract has to be acknowledged.
func MutationCatalog() MutationCatalogV1 {
	descriptors := taskfabric.MethodDescriptors()
	catalog := MutationCatalogV1{Version: MutationCatalogVersion, Methods: make([]MutationSpecV1, 0, len(descriptors))}
	for _, descriptor := range descriptors {
		if descriptor.Mutation == taskfabric.MutationNone {
			continue
		}
		catalog.Methods = append(catalog.Methods, MutationSpecV1{
			Method: descriptor.Name, Mutation: string(descriptor.Mutation),
			Resource: string(descriptor.Resource), Revision: string(descriptor.Revision),
			CLIOperation: descriptor.CLIOperation, OfflineQueue: string(descriptor.OfflineQueue),
			Aliases:        sortedStrings(descriptor.Aliases),
			RequiredParams: sortedStrings(descriptor.Parameters.Required),
			OptionalParams: sortedStrings(descriptor.Parameters.Optional),
			AllowedRoles:   sortedRoles(descriptor.AllowedRoles),
		})
	}
	sort.Slice(catalog.Methods, func(i, j int) bool { return catalog.Methods[i].Method < catalog.Methods[j].Method })
	return catalog
}

// ReadCatalog derives the read contract from the registry and the projected
// read gateway, so a published read scope is one the gateway actually answers.
func ReadCatalog() ReadCatalogV1 {
	answered := make(map[string]struct{})
	for _, method := range taskfabric.ProjectedReadMethods() {
		answered[method] = struct{}{}
	}
	catalog := ReadCatalogV1{Version: ReadCatalogVersion, Methods: make([]ReadSpecV1, 0, len(answered))}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if _, ok := answered[descriptor.Name]; !ok {
			continue
		}
		catalog.Methods = append(catalog.Methods, ReadSpecV1{
			Method: descriptor.Name, Resource: string(descriptor.Resource),
			RequiredParams: sortedStrings(descriptor.Parameters.Required),
			OptionalParams: sortedStrings(descriptor.Parameters.Optional),
			AllowedRoles:   sortedRoles(descriptor.AllowedRoles),
		})
	}
	sort.Slice(catalog.Methods, func(i, j int) bool { return catalog.Methods[i].Method < catalog.Methods[j].Method })
	return catalog
}

func sortedStrings(input []string) []string {
	out := append([]string{}, input...)
	sort.Strings(out)
	return out
}

func sortedRoles(input []taskfabric.Role) []string {
	out := make([]string, 0, len(input))
	for _, role := range input {
		out = append(out, string(role))
	}
	sort.Strings(out)
	return out
}
