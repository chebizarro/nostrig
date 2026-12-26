// Command manifest-staging-policy publishes the owner-signed coordination policy a board needs
// before `manifest serve --dual-write` will coordinate claims, and prints the
// `--v3-policy-reference` value for it.
//
//	manifest-staging-policy --relay ws://127.0.0.1:17777 --repo-addr 30617:<owner>:fleet \
//	  --authority <arbiter pubkey> --writer <worker pubkey> ...
//
// The owner signs through the same environment as `manifest`: Signet/NIP-46 via
// MANIFEST_SIGNER_BUNKER_URL and MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE, or, outside
// production, a raw NOSTR_PRIVATE_KEY. Nothing secret is taken from flags.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/testsupport/liveacceptance"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, strings.TrimSpace(v)); return nil }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "manifest-staging-policy:", err)
		os.Exit(1)
	}
}

func run() error {
	var relays, authorities, writers list
	repo := flag.String("repo-addr", "", "board address 30617:<owner>:<id>; the key must be the owner's")
	flag.Var(&relays, "relay", "relay URL (repeatable)")
	flag.Var(&authorities, "authority", "coordinating arbiter pubkey (repeatable; defaults to the owner)")
	flag.Var(&writers, "writer", "pubkey allowed to write tasks, e.g. each worker and the dispatcher (repeatable)")
	flag.Parse()
	if *repo == "" || len(relays) == 0 {
		return errors.New("--repo-addr and --relay are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	signer, _, err := cliapp.ResolveSigner(ctx, cliapp.SignerOptions{}, true)
	if err != nil {
		return err
	}
	ownerPubKey, err := cliapp.PublicKeyFromSigner(ctx, signer)
	if err != nil {
		return err
	}
	evidence, err := liveacceptance.PublishCoordinationPolicyAs(ctx, relays, signer, ownerPubKey, *repo,
		// Writers also publish checkpoints: the arbiter checkpoints each claim it grants.
		liveacceptance.CoordinationPolicySpec{Authorities: authorities, Writers: writers, CheckpointPublishers: writers})
	if err != nil {
		return err
	}
	fmt.Printf("%s=%s,%s\n", *repo, evidence.Coordinate, evidence.EventID)
	return nil
}
