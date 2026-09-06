// Package identitydaemon implements the OIDC identification bridge.
//
// OIDC is used only to identify an external subject. It never authenticates a
// Manifest session, authorizes a Manifest action, or signs a Nostr event. The
// only state change produced by this package is an ordinary caller-signed
// identity/bind mutation submitted by the configured identity authority.
package identitydaemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

const (
	ChallengeKind    = 27235 // existing NIP-98 kind; this work allocates no new kind
	ChallengePurpose = "manifest.identity-request-bind.v1"
	MaxChallengeAge  = 10 * time.Minute
)

type BindingChallenge struct {
	RequestID   string `json:"request_id"`
	Repository  string `json:"repository"`
	Issuer      string `json:"issuer"`
	SubjectHash string `json:"subject_hash"`
	PubKey      string `json:"pubkey"`
	Nonce       string `json:"nonce"`
}

func BuildChallengeEvent(value BindingChallenge, at time.Time) (*gonostr.Event, error) {
	if err := validateChallenge(value); err != nil {
		return nil, err
	}
	pubkey, err := gonostr.PubKeyFromHex(value.PubKey)
	if err != nil {
		return nil, errors.New("challenge pubkey is invalid")
	}
	return &gonostr.Event{Kind: gonostr.Kind(ChallengeKind), PubKey: pubkey, CreatedAt: gonostr.Timestamp(at.UTC().Unix()), Content: "", Tags: gonostr.Tags{
		gonostr.Tag{"purpose", ChallengePurpose}, gonostr.Tag{"request", value.RequestID},
		gonostr.Tag{"repository", value.Repository}, gonostr.Tag{"issuer", value.Issuer},
		gonostr.Tag{"subject_hash", value.SubjectHash}, gonostr.Tag{"pubkey", value.PubKey},
		gonostr.Tag{"nonce", value.Nonce},
	}}, nil
}

func SignChallenge(ctx context.Context, signer nip34.Signer, value BindingChallenge, at time.Time) (*gonostr.Event, error) {
	if signer == nil {
		return nil, errors.New("a Nostr signer is required")
	}
	event, err := BuildChallengeEvent(value, at)
	if err != nil {
		return nil, err
	}
	if err := signer.SignEvent(ctx, event); err != nil {
		return nil, fmt.Errorf("sign binding challenge: %w", err)
	}
	return event, nil
}

func VerifyChallenge(event *gonostr.Event, now time.Time) (BindingChallenge, error) {
	if event == nil || event.Kind != gonostr.Kind(ChallengeKind) || event.Content != "" {
		return BindingChallenge{}, errors.New("binding challenge event is invalid")
	}
	if !event.CheckID() || !event.VerifySignature() {
		return BindingChallenge{}, errors.New("binding challenge signature is invalid")
	}
	created := time.Unix(int64(event.CreatedAt), 0)
	if created.Before(now.UTC().Add(-MaxChallengeAge)) || created.After(now.UTC().Add(time.Minute)) {
		return BindingChallenge{}, errors.New("binding challenge is expired or future-dated")
	}
	get := func(name string) (string, error) {
		var value string
		count := 0
		for _, tag := range event.Tags {
			if len(tag) == 2 && tag[0] == name {
				value = tag[1]
				count++
			}
		}
		if count != 1 {
			return "", fmt.Errorf("binding challenge requires exactly one %s tag", name)
		}
		return value, nil
	}
	purpose, err := get("purpose")
	if err != nil || purpose != ChallengePurpose {
		return BindingChallenge{}, errors.New("binding challenge purpose is invalid")
	}
	var out BindingChallenge
	for name, target := range map[string]*string{"request": &out.RequestID, "repository": &out.Repository, "issuer": &out.Issuer, "subject_hash": &out.SubjectHash, "pubkey": &out.PubKey, "nonce": &out.Nonce} {
		*target, err = get(name)
		if err != nil {
			return BindingChallenge{}, err
		}
	}
	if event.PubKey.Hex() != out.PubKey {
		return BindingChallenge{}, errors.New("binding challenge pubkey does not match signer")
	}
	if err := validateChallenge(out); err != nil {
		return BindingChallenge{}, err
	}
	return out, nil
}

func validateChallenge(v BindingChallenge) error {
	if !opaque(v.RequestID, 128) || !opaque(v.Repository, 512) || requireSameOrigin(v.Issuer, v.Issuer) != nil || !lowerHex(v.SubjectHash, 64) || !lowerHex(v.PubKey, 64) || !opaque(v.Nonce, 256) {
		return errors.New("binding challenge fields are invalid")
	}
	return nil
}
func opaque(v string, max int) bool {
	return v != "" && len(v) <= max && v == strings.TrimSpace(v) && !strings.ContainsAny(v, "\r\n\x00")
}
func lowerHex(v string, n int) bool {
	if len(v) != n {
		return false
	}
	for _, c := range v {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
