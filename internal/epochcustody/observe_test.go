package epochcustody

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestClassifyRejection(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		want      rejectionKind
		wantGroup string
	}{
		{
			name:      "expired delivery",
			err:       fmt.Errorf("%w", nip34.ErrEpochDeliveryExpired),
			want:      rejectionExpired,
			wantGroup: "expired",
		},
		{
			name:      "inner key decrypt failure",
			err:       fmt.Errorf("%w: integrity check failed", nip34.ErrEpochKeyDecryptFailed),
			want:      rejectionDecryptFailed,
			wantGroup: "decrypt-failed",
		},
		{
			name:      "bad key material shape",
			err:       fmt.Errorf("%w: key is not 32 bytes", nip34.ErrEpochKeyValidationFailed),
			want:      rejectionValidationFailed,
			wantGroup: "validation-failed",
		},
		{
			name:      "adopt failure — seal error",
			err:       fmt.Errorf("seal epoch key for custody: encryption error"),
			want:      rejectionValidationFailed,
			wantGroup: "validation-failed",
		},
		{
			name:      "wrapped decrypt error still catches inner",
			err:       fmt.Errorf("%w: %w", nip34.ErrEpochKeyDecryptFailed, fmt.Errorf("NIP-44: authentication tag mismatch")),
			want:      rejectionDecryptFailed,
			wantGroup: "decrypt-failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyRejection(tt.err)
			if got != tt.want {
				t.Errorf("classifyRejection(%q) = %d, want %d (%s)", tt.err, got, tt.want, tt.wantGroup)
			}
		})
	}
}

func TestObserveSumInvariant(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	custodian := newTestCustodian(t, root, secret)
	empty := &emptyRelay{}
	result, err := Observe(context.Background(), empty, []string{"wss://empty.test"}, custodian, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	checkSum(t, result)

	if result.Examined != 0 || result.Adopted != 0 || result.Ignored != 0 || result.Unusable != 0 {
		t.Errorf("empty relay produced non-zero result: %#v", result)
	}
}

func TestObserveClassifiesForeignEnvelopes(t *testing.T) {
	root := t.TempDir()
	secret := gonostr.Generate()
	custodian := newTestCustodian(t, root, secret)

	fake := &warehouseRelay{wraps: []*gonostr.Event{{
		Kind: gonostr.Kind(protocol.KindGiftWrap),
		Tags: gonostr.Tags{{protocol.TagPubKey, secret.Public().Hex()}},
	}}}

	result, err := Observe(context.Background(), fake, []string{"wss://fake.test"}, custodian, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	if result.Examined != 1 || result.Ignored != 1 {
		t.Errorf("foreign envelope: %#v", result)
	}
	checkSum(t, result)
	if result.Unusable != 0 || result.Expired != 0 || result.DecryptFailed != 0 || result.ValidationFailed != 0 {
		t.Errorf("foreign envelope leaked into rejection counters: %#v", result)
	}
}

func TestRejectionCountersAreMutuallyExclusive(t *testing.T) {
	classifications := map[rejectionKind][]error{
		rejectionExpired: {
			fmt.Errorf("%w", nip34.ErrEpochDeliveryExpired),
			fmt.Errorf("%w: at wall time 1234567890", nip34.ErrEpochDeliveryExpired),
		},
		rejectionDecryptFailed: {
			fmt.Errorf("%w: NIP-44 authentication failed", nip34.ErrEpochKeyDecryptFailed),
			fmt.Errorf("%w: ciphertext too short", nip34.ErrEpochKeyDecryptFailed),
		},
		rejectionValidationFailed: {
			fmt.Errorf("%w: key is not 32 bytes", nip34.ErrEpochKeyValidationFailed),
			errors.New("some adopt failure"),
		},
	}

	for _, e := range classifications[rejectionExpired] {
		if isForeignEnvelope(e) {
			t.Errorf("%q incorrectly classified as foreign", e)
		}
		if classifyRejection(e) != rejectionExpired {
			t.Errorf("%q not classified as expired", e)
		}
		for _, other := range []rejectionKind{rejectionDecryptFailed, rejectionValidationFailed} {
			if classifyRejection(e) == other {
				t.Errorf("%q matched wrong counter %d", e, other)
			}
		}
	}

	for _, e := range classifications[rejectionDecryptFailed] {
		if isForeignEnvelope(e) {
			t.Errorf("%q incorrectly classified as foreign", e)
		}
		if classifyRejection(e) != rejectionDecryptFailed {
			t.Errorf("%q not classified as decrypt-failed", e)
		}
		for _, other := range []rejectionKind{rejectionExpired, rejectionValidationFailed} {
			if classifyRejection(e) == other {
				t.Errorf("%q matched wrong counter %d", e, other)
			}
		}
	}

	for _, e := range classifications[rejectionValidationFailed] {
		if isForeignEnvelope(e) {
			t.Errorf("%q incorrectly classified as foreign", e)
		}
		if classifyRejection(e) != rejectionValidationFailed {
			t.Errorf("%q not classified as validation-failed", e)
		}
		for _, other := range []rejectionKind{rejectionExpired, rejectionDecryptFailed} {
			if classifyRejection(e) == other {
				t.Errorf("%q matched wrong counter %d", e, other)
			}
		}
	}
}

func checkSum(t *testing.T, result ObserveResult) {
	t.Helper()
	want := result.Expired + result.DecryptFailed + result.ValidationFailed
	if result.Unusable != want {
		t.Errorf("sum invariant broken: Unusable=%d, Expired=%d + DecryptFailed=%d + ValidationFailed=%d = %d",
			result.Unusable, result.Expired, result.DecryptFailed, result.ValidationFailed, want)
	}
}

type emptyRelay struct{}

func (r *emptyRelay) Fetch(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
	return nil, nil
}

type warehouseRelay struct{ wraps []*gonostr.Event }

func (r *warehouseRelay) Fetch(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
	out := make([]*gonostr.Event, 0, len(r.wraps))
	for _, wrap := range r.wraps {
		matchKind := false
		for _, k := range filter.Kinds {
			if wrap.Kind == k {
				matchKind = true
				break
			}
		}
		if len(filter.Kinds) > 0 && !matchKind {
			continue
		}
		matchTag := false
		for name, wanted := range filter.Tags {
			for _, tag := range wrap.Tags {
				if len(tag) < 2 || tag[0] != name {
					continue
				}
				for _, value := range wanted {
					if strings.EqualFold(tag[1], value) {
						matchTag = true
						break
					}
				}
				if matchTag {
					break
				}
			}
			if !matchTag {
				continue
			}
		}
		out = append(out, wrap)
	}
	return out, nil
}
