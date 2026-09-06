// Package manifest is the reference Go client for the Manifest Collaboration
// API v1.
//
// # NOT a Manifest authority path
//
// This SDK is a CONVENIENCE WRAPPER FOR THIRD-PARTY INTEGRATIONS ONLY.
//
// It is not, and must never become, a way to change Manifest state. Every
// mutation flows through the coordinator: a caller-signed Nostr event, wrapped
// per NIP-59, authorized against signed grants through the registry, and folded
// by the materializer into a projection that any relay-direct peer can rebuild
// for itself. This client only ever asks that chain to do something and reports
// what it said.
//
// Concretely, the mutation flow here is: PrepareMutation returns an UNSIGNED
// event, the caller signs it with a key this package never sees, and
// SubmitSignedMutation forwards those exact bytes. There is no path in this
// package that produces signed Manifest state, and there is no path that
// bypasses the coordinator.
//
// The Manifest web client does NOT use this SDK or this API. It is a first-class
// Nostr peer that reads relays and signs events directly, per the Nostr-first
// directive. Anything reachable here is reachable there without a server.
//
// # Authority
//
// The coordinator is the ONLY authority. This package performs client-side
// scope validation as a fast-fail convenience -- so a call that cannot succeed
// fails before it costs a signature and a round trip -- and that check is
// advisory in exactly one direction: it can refuse a call the coordinator would
// also refuse, and it can never admit one the coordinator would not. A local
// "yes" means nothing until the coordinator agrees.
//
// # Publication
//
// This package deliberately imports nothing from the service's internal
// packages. Its entire knowledge of the wire contract is generated from the
// published artifacts under docs/api/v1, so it can be split into its own module
// by adding a go.mod beside it, without moving a file. TestSDKDependsOnNothingInternal
// enforces that.
package manifest

//go:generate go run ./internal/gen/cmd/gencontract .
