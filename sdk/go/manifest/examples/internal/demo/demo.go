// Package demo holds the shared plumbing the example programs use.
//
// It exists so each example is the SIX LINES that matter for its scope profile
// rather than forty lines of flag parsing repeated four times -- and so the
// hermetic tests can run exactly the code the programs run, instead of a
// parallel copy that could pass while the programs did not compile.
package demo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	manifest "github.com/chebizarro/nostrig/sdk/go/manifest"
)

// Options are what every example needs to reach a coordinator.
type Options struct {
	Endpoint   string
	Repository string
	Grant      string
	Task       string
}

// Parse reads the options from flags, falling back to the environment so an
// example can run against a local harness with nothing but exports set.
func Parse(name string, args []string) (Options, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	options := Options{
		Endpoint:   envOr("MANIFEST_API_URL", "http://127.0.0.1:8090/graphql"),
		Repository: os.Getenv("MANIFEST_REPO_ADDR"),
		Grant:      os.Getenv("MANIFEST_INSTALLATION_GRANT"),
	}
	flags.StringVar(&options.Endpoint, "endpoint", options.Endpoint, "GraphQL endpoint")
	flags.StringVar(&options.Repository, "repository", options.Repository, "repository coordinate")
	flags.StringVar(&options.Grant, "grant", options.Grant, "installation grant event ID")
	flags.StringVar(&options.Task, "task", options.Task, "task id, where the example needs one")
	if err := flags.Parse(args); err != nil {
		return Options{}, err
	}
	if strings.TrimSpace(options.Repository) == "" || strings.TrimSpace(options.Grant) == "" {
		return Options{}, fmt.Errorf("--repository and --grant are required (or MANIFEST_REPO_ADDR and MANIFEST_INSTALLATION_GRANT)")
	}
	return options, nil
}

// Client builds a client for one installation.
//
// The signer here is a PLACEHOLDER that produces a structurally valid but
// cryptographically meaningless event, so an example runs against a hermetic
// server without carrying a key. A real integration replaces exactly this
// function with its own keystore, NIP-46 bunker, or hardware signer -- which is
// the entire reason Signer is a function type.
func Client(options Options, profiles ...manifest.ScopeProfile) (*manifest.Client, error) {
	return manifest.New(manifest.Config{
		Endpoint: options.Endpoint,
		Credential: manifest.Credential{
			Signer:                   PlaceholderSigner(),
			InstallationGrantEventID: options.Grant,
			Installation: manifest.Installation{
				Repository: options.Repository, Profiles: profiles,
			},
		},
	})
}

// PlaceholderSigner returns a signer that shapes a valid event and signs
// nothing. It is exported so the tests use the same one the programs do.
func PlaceholderSigner() manifest.Signer {
	return func(_ context.Context, event manifest.UnsignedEvent) (manifest.SignedEvent, error) {
		body, err := json.Marshal(event)
		if err != nil {
			return manifest.SignedEvent{}, err
		}
		digest := sha256.Sum256(body)
		return manifest.SignedEvent{
			ID: hex.EncodeToString(digest[:]), PubKey: strings.Repeat("b", 64),
			Kind: event.Kind, CreatedAt: event.CreatedAt, Tags: event.Tags,
			Content: event.Content, Sig: strings.Repeat("c", 128),
		}, nil
	}
}

// Report prints one outcome the way an operator wants to read it, including the
// two refusals this SDK is built to make legible.
func Report(label string, data json.RawMessage, err error) error {
	if err == nil {
		fmt.Printf("%s: ok %s\n", label, compact(data))
		return nil
	}
	switch typed := err.(type) {
	case *manifest.ScopeError:
		// Refused locally, before anything was signed or sent.
		fmt.Printf("%s: refused before the wire: %v\n", label, typed)
	case *manifest.UnservedMethodError:
		// Returned rather than printed, so every example FAILS on it.
		//
		// It used to be printed: the whole notification:read profile and most of
		// project:read had no GraphQL field, and an example that refused to run
		// would have been an example of nothing. nostrig-rvzz closed that, and an
		// unserved profile method is now a contract defect rather than a fact to
		// report -- so the examples are the thing that says so if it reopens.
		return fmt.Errorf("%s: %w", label, typed)
	case *manifest.RateLimitError:
		fmt.Printf("%s: %v (retry after %s; this SDK does not retry for you)\n", label, typed, typed.RetryAfter)
	case *manifest.APIError:
		fmt.Printf("%s: the coordinator refused: [%s] %s\n", label, typed.Code, typed.Message)
	default:
		return err
	}
	return nil
}

func compact(data json.RawMessage) string {
	if len(data) == 0 {
		return "(no data)"
	}
	if len(data) > 200 {
		return string(data[:200]) + "..."
	}
	return string(data)
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
