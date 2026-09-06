package main

import (
	"sync"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// workspaceRelayHealth returns the process-wide per-relay state machine backed
// by the workspace's durable health document.
//
// It is a singleton because the document is the shared opinion: a scan and a
// publish in the same process that each held their own machine would write over
// each other's view of the same relay, and the last writer would win by accident
// rather than by evidence. The file lock protects across processes; this
// protects within one.
var (
	relayHealthOnce sync.Once
	relayHealth     *nip34.PoolHealth
	relayHealthErr  error
)

func workspaceRelayHealth() (*nip34.PoolHealth, error) {
	relayHealthOnce.Do(func() {
		path := nip34.RelayHealthPathFor(defaultOutboxPath())
		if path == "" {
			return
		}
		store, err := nip34.OpenRelayHealthStore(path)
		if err != nil {
			relayHealthErr = err
			return
		}
		relayHealth, relayHealthErr = nip34.NewPoolHealth(nip34.HealthOptions{Store: store})
	})
	return relayHealth, relayHealthErr
}
