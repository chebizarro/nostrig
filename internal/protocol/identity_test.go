package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type identityVectors struct {
	Accepted []struct {
		Salt        string `json:"salt"`
		Issuer      string `json:"issuer"`
		Subject     string `json:"subject"`
		FramedHex   string `json:"framed_hex"`
		SubjectHash string `json:"subject_hash"`
	} `json:"accepted"`
	Refused []struct {
		Name    string `json:"name"`
		Issuer  string `json:"issuer"`
		Subject string `json:"subject"`
	} `json:"refused"`
}

func TestIdentityAcceptedAndRefusedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/identity/v1/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v identityVectors
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Accepted) != 1 || len(v.Refused) < 3 {
		t.Fatal("incomplete identity vectors")
	}
	a := v.Accepted[0]
	got, err := IdentitySubjectHash(a.Salt, a.Issuer, a.Subject)
	if err != nil || got != a.SubjectHash {
		t.Fatalf("hash=%s err=%v want=%s", got, err, a.SubjectHash)
	}
	for _, r := range v.Refused {
		if _, err := IdentitySubjectHash(a.Salt, r.Issuer, r.Subject); err == nil {
			t.Errorf("%s accepted", r.Name)
		}
	}
}
func TestIdentityBindingSuccession(t *testing.T) {
	base := IdentityBindingV1{Repository: "r", Issuer: "https://id.example", SubjectHash: strings.Repeat("a", 64), PubKey: strings.Repeat("b", 64), Action: IdentityBindingBind}
	rot := base
	rot.Action = IdentityBindingRotate
	rot.PubKey = strings.Repeat("c", 64)
	if err := ValidateIdentityBindingSuccession(base, rot); err != nil {
		t.Fatal(err)
	}
	bad := rot
	bad.PubKey = base.PubKey
	if err := ValidateIdentityBindingSuccession(base, bad); err == nil {
		t.Fatal("unchanged rotation accepted")
	}
	unbound := base
	unbound.Action = IdentityBindingUnbind
	if err := ValidateIdentityBindingSuccession(base, unbound); err != nil {
		t.Fatal(err)
	}
}
