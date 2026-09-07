package teampolicy

import (
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// resolverAt builds a resolver whose clock is pinned to an explicit instant, so
// a test can put the wall clock somewhere other than the command's own instant
// and see which of the two questions notices.
func (f fixture) resolverAt(at int64) *EffectivePermissionResolver {
	return &EffectivePermissionResolver{options: ResolverOptions{
		Clock: func() time.Time { return time.Unix(at, 0).UTC() },
	}}
}

// TestHistoricalIngestIsNotJudgedAgainstTheWallClock is nostrig-sx5v, reproduced
// exactly as filed.
//
// A fresh reader syncing a repository whose events are older than the skew
// window used to see every grant-resolved event denied clock_skew at ingest, so
// the repository's history could not be reproduced by anybody who was not
// already running when it happened. The event is a historical fact, not a
// request to act: the only question is whether the signer was authorized at the
// instant it signed, and the reader's own clock is not evidence about that.
func TestHistoricalIngestIsNotJudgedAgainstTheWallClock(t *testing.T) {
	f := newFixture(t)
	signedAt := f.at
	// The reader syncs an hour after the event was signed, twelve times the
	// 300-second window.
	readerNow := f.at + 3600
	resolver := f.resolverAt(readerNow)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		f.grantRecord(t, grantSpec{
			principal: f.memberA, grantID: key(0x11),
			roles:   []protocol.GrantRole{protocol.GrantRoleTriager},
			methods: []string{"triage/accept"},
		}),
	})

	ingest := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: signedAt,
		Check: AuthorityCheckIngestHistorical, Method: "triage/accept",
	})
	if ingest.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("a fresh reader refused a signed historical event: %#v", ingest)
	}
	if ingest.RootPrincipal != f.memberA {
		t.Fatalf("historical ingest lost the chain root: %#v", ingest)
	}

	// The same request asked as a live dispatch is still refused for skew. The
	// two answers differing is the whole point: they are different questions.
	dispatch := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: signedAt,
		Check: AuthorityCheckDispatchLive, Method: "triage/accept",
	})
	if dispatch.Resolution != indexstore.AuthorizationDenied || dispatch.Reason != indexstore.ReasonClockSkew {
		t.Fatalf("the stale-replay defence did not hold for a live dispatch: %#v", dispatch)
	}
}

// TestDispatchStillRefusesACommandOutsideTheSkewWindow is the guarantee the fix
// may not weaken. A command is a request to act NOW; one dated far in the future
// is an attacker timing a mutation, and one dated far in the past is a replay.
func TestDispatchStillRefusesACommandOutsideTheSkewWindow(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolverAt(f.at)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		// Issued well before the window's floor, so every refusal below is the
		// skew bound and not the grant's own issuance instant.
		f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), issuedAt: f.at - 100_000}),
	})
	limit := int64(protocol.MaxSecurityClockSkewSeconds)

	for name, commandAt := range map[string]int64{
		"an hour in the future":        f.at + 3600,
		"an hour in the past":          f.at - 3600,
		"one second past the ceiling":  f.at + limit + 1,
		"one second before the floor":  f.at - limit - 1,
		"a year in the future":         f.at + 365*24*3600,
		"the far future of a replayer": f.at + 100*365*24*3600,
	} {
		decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.memberA, CommandAt: commandAt,
			Check: AuthorityCheckDispatchLive,
		})
		if decision.Resolution != indexstore.AuthorizationDenied || decision.Reason != indexstore.ReasonClockSkew {
			t.Fatalf("%s was admitted for live dispatch: %#v", name, decision)
		}
	}

	// Inside the window a live command is admitted, so the test above is
	// measuring the window rather than a resolver that refuses everything.
	for name, commandAt := range map[string]int64{
		"just inside the ceiling": f.at + limit - 1,
		"just inside the floor":   f.at - limit + 1,
		"exactly now":             f.at,
	} {
		decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.memberA, CommandAt: commandAt,
			Check: AuthorityCheckDispatchLive,
		})
		if decision.Resolution != indexstore.AuthorizationAllowed {
			t.Fatalf("%s was refused for live dispatch: %#v", name, decision)
		}
	}
}

// TestAFreshCommandResolvesIdenticallyUnderBothChecks is the no-regression
// assertion: for the case that always worked -- an event ingested within
// seconds of being signed, which is every event in a workspace that was already
// running -- the ingest-historical answer is the answer the unconditional rule
// gave, field for field.
func TestAFreshCommandResolvesIdenticallyUnderBothChecks(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolverAt(f.at)
	future := f.at + 3600
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		f.grantRecord(t, grantSpec{
			principal: f.memberA, grantID: key(0x11), expiresAt: &future,
			roles:    []protocol.GrantRole{protocol.GrantRoleTeamMember},
			methods:  []string{"task/update"},
			projects: []string{"project-a"},
		}),
	})
	request := PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at,
		Method: "task/update", Project: "project-a",
	}

	request.Check = AuthorityCheckDispatchLive
	live := resolver.ResolveSnapshot(snapshot, request)
	request.Check = AuthorityCheckIngestHistorical
	historical := resolver.ResolveSnapshot(snapshot, request)

	if live.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("live dispatch of a fresh command = %#v", live)
	}
	if !decisionsEqual(live, historical) {
		t.Fatalf("a fresh command resolved differently under the two checks:\n live = %#v\n hist = %#v", live, historical)
	}

	// A refusal that is not about the clock is also identical under both, so the
	// distinction cannot be used to escape a scope.
	request.Method = "task/delete"
	request.Check = AuthorityCheckDispatchLive
	liveDenied := resolver.ResolveSnapshot(snapshot, request)
	request.Check = AuthorityCheckIngestHistorical
	historicalDenied := resolver.ResolveSnapshot(snapshot, request)
	if liveDenied.Resolution != indexstore.AuthorizationDenied || liveDenied.Reason != indexstore.ReasonScopeEscalation {
		t.Fatalf("out-of-scope live dispatch = %#v", liveDenied)
	}
	if !decisionsEqual(liveDenied, historicalDenied) {
		t.Fatalf("an out-of-scope command resolved differently under the two checks:\n live = %#v\n hist = %#v", liveDenied, historicalDenied)
	}
}

// TestHistoricalIngestJudgesTheChainAtTheEventsOwnInstant covers the other
// wall-clock predicates in the same evaluation. A grant that has lapsed since
// the event was signed still authorized that event; a grant that had already
// lapsed, or was not yet issued, when the event was signed authorized nothing.
//
// The determinism is the point as much as the permissiveness: if "has it lapsed
// by now" were consulted at ingest, the same signed history would fold
// differently depending on the day a reader synced it, and no two readers could
// agree on a projection.
func TestHistoricalIngestJudgesTheChainAtTheEventsOwnInstant(t *testing.T) {
	f := newFixture(t)
	signedAt := f.at
	readerNow := f.at + 3600
	resolver := f.resolverAt(readerNow)
	lapsedSinceSigning := f.at + 10
	lapsedBeforeSigning := f.at - 10
	issuedAfterSigning := f.at + 10

	t.Run("a grant that lapsed after signing still authorized the event", func(t *testing.T) {
		snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
			f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), expiresAt: &lapsedSinceSigning}),
		})
		historical := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.memberA, CommandAt: signedAt,
			Check: AuthorityCheckIngestHistorical,
		})
		if historical.Resolution != indexstore.AuthorizationAllowed {
			t.Fatalf("historical ingest = %#v", historical)
		}
		// Dispatching now under the same lapsed grant is refused, because
		// dispatch is about to act.
		live := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.memberA, CommandAt: readerNow,
			Check: AuthorityCheckDispatchLive,
		})
		if live.Resolution != indexstore.AuthorizationDenied || live.Reason != indexstore.ReasonGrantExpired {
			t.Fatalf("live dispatch under a lapsed grant = %#v", live)
		}
	})

	t.Run("a grant that had already lapsed authorized nothing", func(t *testing.T) {
		snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
			f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), expiresAt: &lapsedBeforeSigning}),
		})
		historical := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.memberA, CommandAt: signedAt,
			Check: AuthorityCheckIngestHistorical,
		})
		if historical.Resolution != indexstore.AuthorizationDenied || historical.Reason != indexstore.ReasonGrantExpired {
			t.Fatalf("historical ingest under a grant expired at signing = %#v", historical)
		}
	})

	t.Run("a grant issued after the event authorized nothing", func(t *testing.T) {
		snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
			f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), issuedAt: issuedAfterSigning}),
		})
		historical := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.memberA, CommandAt: signedAt,
			Check: AuthorityCheckIngestHistorical,
		})
		if historical.Resolution != indexstore.AuthorizationDenied || historical.Reason != indexstore.ReasonGrantAbsent {
			t.Fatalf("historical ingest under a later grant = %#v", historical)
		}
	})

	t.Run("a revoked grant is refused under both checks", func(t *testing.T) {
		// Revocation is read from the projection rather than compared to a
		// clock, so it is not part of the split: a chain the retained history
		// shows revoked is refused however it is asked about.
		snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
			f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), state: protocol.RoleGrantRevoked}),
		})
		for name, check := range map[string]AuthorityCheckKind{
			"historical": AuthorityCheckIngestHistorical,
			"live":       AuthorityCheckDispatchLive,
		} {
			at := signedAt
			if check == AuthorityCheckDispatchLive {
				at = readerNow
			}
			decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
				Repository: f.repository, Signer: f.memberA, CommandAt: at, Check: check,
			})
			if decision.Resolution != indexstore.AuthorizationDenied || decision.Reason != indexstore.ReasonGrantRevoked {
				t.Fatalf("%s under a revoked grant = %#v", name, decision)
			}
		}
	})

	t.Run("a device certificate that lapsed after signing still certified it", func(t *testing.T) {
		snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
			f.grantRecord(t, grantSpec{
				principal: f.memberA, grantID: key(0x11),
				delegated: f.deviceA, expiresAt: &lapsedSinceSigning,
			}),
		})
		historical := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.deviceA, CommandAt: signedAt,
			Check: AuthorityCheckIngestHistorical,
		})
		if historical.Resolution != indexstore.AuthorizationAllowed || historical.RootPrincipal != f.memberA {
			t.Fatalf("historical ingest by a since-lapsed device = %#v", historical)
		}
		live := resolver.ResolveSnapshot(snapshot, PermissionRequest{
			Repository: f.repository, Signer: f.deviceA, CommandAt: readerNow,
			Check: AuthorityCheckDispatchLive,
		})
		if live.Resolution != indexstore.AuthorizationDenied || live.Reason != indexstore.ReasonGrantExpired {
			t.Fatalf("live dispatch by a lapsed device = %#v", live)
		}
	})
}

// TestAPermissionRequestMustNameItsCheckKind proves there is no default. A
// caller that does not say which question it is asking gets no answer, so a new
// call site cannot silently inherit either rule -- which is how the two
// guarantees stay distinguishable rather than drifting back together.
func TestAPermissionRequestMustNameItsCheckKind(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolverAt(f.at)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)}),
	})

	// The zero value, which is what a forgetful caller passes.
	decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at,
	})
	if decision.Resolution != indexstore.AuthorizationUnresolved ||
		decision.Reason != indexstore.ReasonAuthorityCheckUnspecified {
		t.Fatalf("an unspecified check kind was answered: %#v", decision)
	}
	// Unresolved rather than denied: it is a defect in the question, not a
	// conclusion about the grants, and it must never be logged as one.
	if decision.Completeness == indexstore.CompletenessComplete {
		t.Fatalf("an unanswerable question reported complete evidence: %#v", decision)
	}

	// A kind nobody defined is refused the same way, so the enum stays closed.
	invented := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at,
		Check: AuthorityCheckKind("whatever_is_convenient"),
	})
	if invented.Resolution != indexstore.AuthorizationUnresolved ||
		invented.Reason != indexstore.ReasonAuthorityCheckUnspecified {
		t.Fatalf("an invented check kind was answered: %#v", invented)
	}

	if AuthorityCheckUnspecified.Valid() || AuthorityCheckKind("ingest").Valid() {
		t.Fatal("AuthorityCheckKind.Valid admits a kind that is not one of the two")
	}
	if !AuthorityCheckIngestHistorical.Valid() || !AuthorityCheckDispatchLive.Valid() {
		t.Fatal("AuthorityCheckKind.Valid refuses one of the two kinds")
	}
}

// TestAMissingCommandInstantIsRefusedUnderBothChecks: dropping the wall-clock
// comparison for a historical ingest does not drop the requirement that the
// event have an instant at all. Without one there is nothing to judge the chain
// against.
func TestAMissingCommandInstantIsRefusedUnderBothChecks(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolverAt(f.at)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)}),
	})
	for name, check := range map[string]AuthorityCheckKind{
		"historical": AuthorityCheckIngestHistorical,
		"live":       AuthorityCheckDispatchLive,
	} {
		for _, at := range []int64{0, -1} {
			decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
				Repository: f.repository, Signer: f.memberA, CommandAt: at, Check: check,
			})
			if decision.Resolution != indexstore.AuthorizationUnresolved ||
				decision.Reason != indexstore.ReasonClockSkew {
				t.Fatalf("%s with command_at=%d = %#v", name, at, decision)
			}
		}
	}
}

// decisionsEqual compares the fields a consumer acts on. It exists so the
// no-regression assertion compares whole decisions rather than one resolution
// enum, which would pass while the scopes underneath it changed.
func decisionsEqual(left, right PermissionDecision) bool {
	if left.Resolution != right.Resolution || left.Reason != right.Reason ||
		left.Completeness != right.Completeness || left.Detail != right.Detail ||
		left.RootPrincipal != right.RootPrincipal || left.Team != right.Team ||
		left.GrantID != right.GrantID || left.PolicyRevision != right.PolicyRevision ||
		left.WorkerIdentity != right.WorkerIdentity || left.ReviewerIdentity != right.ReviewerIdentity {
		return false
	}
	if len(left.EffectiveRoles) != len(right.EffectiveRoles) {
		return false
	}
	for i := range left.EffectiveRoles {
		if left.EffectiveRoles[i] != right.EffectiveRoles[i] {
			return false
		}
	}
	for _, pair := range [][2][]string{
		{left.RepositoryScopes, right.RepositoryScopes},
		{left.ProjectScopes, right.ProjectScopes},
		{left.TaskScopes, right.TaskScopes},
		{left.MethodScopes, right.MethodScopes},
		{left.ChainEventIDs, right.ChainEventIDs},
	} {
		if len(pair[0]) != len(pair[1]) {
			return false
		}
		for i := range pair[0] {
			if pair[0][i] != pair[1][i] {
				return false
			}
		}
	}
	return true
}
