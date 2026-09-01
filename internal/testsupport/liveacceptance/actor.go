// Package liveacceptance is the reusable infrastructure shared by every test
// that runs against real relay infrastructure.
//
// It exists because two independent live suites — the three-agent acceptance
// workflow and the bd compatibility live tier — need exactly the same
// primitives: an ephemeral signing identity, a supervised taskfabric service,
// a free loopback address, a relay readiness probe, isolated Manifest
// workspaces, and a redacted diagnostic snapshot. Duplicating them would let
// the two suites drift on the one thing they must agree about, which is what
// "the infrastructure is ready" means.
//
// The package is deliberately narrow:
//
//   - It owns no domain workflow. Task transitions, dependency semantics,
//     import rules, and projection logic all remain in the product; a live
//     test drives them, and this package never models them.
//   - It takes no dependency on the testing package, so it compiles and is
//     itself unit-tested in the untagged build.
//   - It never surfaces key material. A secret reaches a child process
//     through an explicit environment map and nothing else.
package liveacceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
)

// SignerEnv is the existing local-development signing variable.
//
// A live child process is handed an ephemeral key through this variable rather
// than through a flag, because the compatibility shell deliberately exposes no
// secret-bearing flag and a command line would survive in shell history and in
// every process listing on the machine.
const SignerEnv = "NOSTR_PRIVATE_KEY"

// Actor is one ephemeral signing identity generated for a single run.
//
// The secret is unexported and has no accessor. It leaves the value only
// through ProcessEnvironment, which is the one place a caller has to be
// deliberate about handing it to a child process. Every other route out of the
// type — String, GoString, JSON — is overridden to redact it, so an actor can
// be logged or serialized into a CI artifact without leaking the key.
type Actor struct {
	Name   string
	PubKey string
	Signer *manifestnostr.PrivateKeySigner

	secret string
}

// NewActor generates a fresh identity. Keys are never reused across runs, so a
// live run can never be influenced by state a previous run authored.
func NewActor(name string) (Actor, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return Actor{}, errors.New("an actor needs a name")
	}
	secret := gonostr.Generate()
	signer, err := manifestnostr.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		return Actor{}, fmt.Errorf("actor %s: %w", trimmed, err)
	}
	return Actor{
		Name:   trimmed,
		PubKey: secret.Public().Hex(),
		Signer: signer,
		secret: secret.Hex(),
	}, nil
}

// ProcessEnvironment is the only way the secret leaves the actor. It returns a
// fresh map each call so a caller cannot mutate the actor's identity by
// editing a shared one.
func (a Actor) ProcessEnvironment() map[string]string {
	if a.secret == "" {
		return nil
	}
	return map[string]string{SignerEnv: a.secret}
}

// Identity is the safe projection of an actor: name and public key only.
func (a Actor) Identity() ActorIdentity {
	return ActorIdentity{Name: a.Name, PubKey: a.PubKey}
}

// String satisfies fmt.Stringer, so %v and %s cannot print the secret.
func (a Actor) String() string {
	return fmt.Sprintf("actor %s pubkey=%s", a.Name, a.PubKey)
}

// GoString satisfies fmt.GoStringer, so %#v cannot print the secret either.
// Without it, %#v would reach the unexported field directly.
func (a Actor) GoString() string {
	return fmt.Sprintf("liveacceptance.Actor{Name:%q, PubKey:%q, secret:%q}", a.Name, a.PubKey, RedactedToken)
}

// MarshalJSON keeps the signer and the secret out of any serialized record.
// The default encoder would otherwise walk the exported Signer field.
func (a Actor) MarshalJSON() ([]byte, error) {
	return json.Marshal(a.Identity())
}

// ActorIdentity is the redacted identity written into diagnostics.
type ActorIdentity struct {
	Name   string `json:"name"`
	PubKey string `json:"pubkey"`
}

// Identities projects a set of actors for diagnostics in one call.
func Identities(actors ...Actor) []ActorIdentity {
	if len(actors) == 0 {
		return nil
	}
	identities := make([]ActorIdentity, 0, len(actors))
	for _, actor := range actors {
		identities = append(identities, actor.Identity())
	}
	return identities
}
