// Command manifest-staging-policy publishes the owner-signed coordination policy a board needs
// before `manifest serve --dual-write` will coordinate claims, and prints the
// `--v3-policy-reference` value for it.
//
//	NOSTR_PRIVATE_KEY=<owner hex key, from a file> manifest-staging-policy \
//	  --relay ws://127.0.0.1:17777 --repo-addr 30617:<owner>:fleet --authority <arbiter pubkey> \
//	  --writer <worker pubkey> ...
//
// The key is read from the environment only. Production boards should get the same event from a
// first-class `manifest` command; this exists so staging can be stood up from scratch.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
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
	secret := strings.TrimSpace(os.Getenv("NOSTR_PRIVATE_KEY"))
	if secret == "" || *repo == "" || len(relays) == 0 {
		return errors.New("NOSTR_PRIVATE_KEY, --repo-addr and --relay are required")
	}
	sk, err := gonostr.SecretKeyFromHex(secret)
	if err != nil {
		return fmt.Errorf("NOSTR_PRIVATE_KEY: %w", err)
	}
	signer, err := manifestnostr.NewPrivateKeySigner(secret)
	if err != nil {
		return err
	}
	owner := liveacceptance.Actor{Name: "owner", PubKey: sk.Public().Hex(), Signer: signer}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	evidence, err := liveacceptance.PublishCoordinationPolicy(ctx, relays, owner, *repo,
		// Writers also publish checkpoints: the arbiter checkpoints each claim it grants.
		liveacceptance.CoordinationPolicySpec{Authorities: authorities, Writers: writers, CheckpointPublishers: writers})
	if err != nil {
		return err
	}
	fmt.Printf("%s=%s,%s\n", *repo, evidence.Coordinate, evidence.EventID)
	return nil
}
