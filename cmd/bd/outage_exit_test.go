package main

import (
	"net"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

// A relay outage during a coordinated mutation exits 7, end to end.
//
// The command is a real `bd create` against a port nothing is listening on: it
// resolves its workspace, builds and signs its request, and then cannot reach a
// single relay to prove the exchange. Nothing was established -- not even
// whether the coordinator saw the command -- which is what exit 7 says, and it
// is not an internal fault of this process, which is what exit 1 would have
// said (nostrig-kzp).
//
// A closed port is used rather than a fake, because the classification has to
// hold for the transport error a real outage produces.
func TestACreateAgainstAnUnreachableRelayExitsIncomplete(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	chdir(t, bdWorkspaceDir(t))
	index := seedIndex(t, true)
	// A local-dev key so signing is not what fails; the outage must be.
	t.Setenv("NOSTR_PRIVATE_KEY", strings.Repeat("a", 64))
	t.Setenv("MANIFEST_ENV", "development")
	result := index.run(t, "--json", "--timeout", "3s",
		"--relay", "ws://"+address, "--recipient", bdTestRecipient,
		"create", "an unreachable create")

	if result.exit != bdcompat.ExitIncomplete {
		t.Fatalf("exit = %d, want %d (stderr %q)", result.exit, bdcompat.ExitIncomplete, result.stderr)
	}
	if !strings.Contains(result.stderr, "incomplete") {
		t.Errorf("stderr = %q, want the incomplete error kind", result.stderr)
	}
	spec, ok := bdcompat.Catalog().Lookup("create")
	if !ok {
		t.Fatal("create must be cataloged")
	}
	if !slicesContainInt(spec.ExitCodes, bdcompat.ExitIncomplete) {
		t.Error("the create row does not declare the exit it just produced")
	}
}
