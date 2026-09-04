package graphql

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// One identifier is admitted once. That is the whole content of the word
// "replay" here: a captured request that is still fresh must not be usable a
// second time.
func TestReplayCacheAdmitsAnIdentifierOnce(t *testing.T) {
	cache := NewReplayCache(16)
	now := time.Unix(1_700_000_000, 0).UTC()
	if err := cache.Admit("abc", now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cache.Admit("abc", now, time.Minute); err == nil {
		t.Fatal("a replayed identifier was admitted")
	}
	// Case is not an identity: the same event presented with different casing
	// is the same event.
	if err := cache.Admit("ABC", now, time.Minute); err == nil {
		t.Fatal("a replayed identifier was admitted under a different casing")
	}
}

// An identifier past its freshness window is no longer a replay risk, so its
// slot is reclaimed rather than held forever.
func TestReplayCacheReclaimsExpiredEntries(t *testing.T) {
	cache := NewReplayCache(16)
	base := time.Unix(1_700_000_000, 0).UTC()
	if err := cache.Admit("abc", base, time.Minute); err != nil {
		t.Fatal(err)
	}
	later := base.Add(2 * time.Minute)
	if err := cache.Admit("abc", later, time.Minute); err != nil {
		t.Fatalf("an expired identifier was not reclaimed: %v", err)
	}
	if cache.Len() != 1 {
		t.Fatalf("cache holds %d entries after reclamation", cache.Len())
	}
}

// A full cache fails closed. Evicting an unexpired identifier to make room
// would manufacture, on demand, exactly the window a replay needs -- and an
// attacker who can fill the cache chooses when that window opens.
func TestReplayCacheFailsClosedAtCapacity(t *testing.T) {
	cache := NewReplayCache(4)
	now := time.Unix(1_700_000_000, 0).UTC()
	for index := 0; index < 4; index++ {
		if err := cache.Admit(fmt.Sprintf("id-%d", index), now, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := cache.Admit("overflow", now, time.Minute); err == nil {
		t.Fatal("a full cache admitted a new identifier")
	}
	// The earlier identifiers are still protected: capacity pressure must not
	// silently turn one of them back into a usable replay.
	if err := cache.Admit("id-0", now, time.Minute); err == nil {
		t.Fatal("capacity pressure released an unexpired identifier")
	}
}

// Two concurrent presentations of one captured request resolve to exactly one
// acceptance. Checking and inserting under one lock is what makes that true.
func TestReplayCacheAdmitsOnceUnderConcurrency(t *testing.T) {
	cache := NewReplayCache(MaxReplayCacheEntries)
	now := time.Unix(1_700_000_000, 0).UTC()
	const racers = 64
	var wait sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	wait.Add(racers)
	for index := 0; index < racers; index++ {
		go func() {
			defer wait.Done()
			if err := cache.Admit("contended", now, time.Minute); err == nil {
				mu.Lock()
				admitted++
				mu.Unlock()
			}
		}()
	}
	wait.Wait()
	if admitted != 1 {
		t.Fatalf("%d concurrent presentations were admitted, want exactly 1", admitted)
	}
}

// An empty identifier is not an identifier.
func TestReplayCacheRefusesAnEmptyIdentifier(t *testing.T) {
	if err := NewReplayCache(4).Admit("   ", time.Now(), time.Minute); err == nil {
		t.Fatal("an empty identifier was admitted")
	}
}

// The configured limit is a ceiling rather than a suggestion.
func TestReplayCacheLimitIsBounded(t *testing.T) {
	if NewReplayCache(0).limit != MaxReplayCacheEntries {
		t.Fatal("a zero limit did not take the documented maximum")
	}
	if NewReplayCache(MaxReplayCacheEntries*10).limit != MaxReplayCacheEntries {
		t.Fatal("the documented maximum was widened by configuration")
	}
}
