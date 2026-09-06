package protocol

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	SchemaIdentityAuthorityV1 = "manifest.identity-authority.v1"
	SchemaIdentityBindingV1   = "manifest.identity-binding.v1"
	IdentityAuthorityEntityID = "current"
	IdentitySaltBytes         = 32
	MaxIdentityIssuerBytes    = 512
	MaxIdentitySubjectBytes   = 1024
	MaxOIDCIssuers            = 64
	MaxSCIMGroupMappings      = 256
	SCIMGroupHashDomain       = "manifest.scim-group.v1"
)

// IdentityAuthorityV1 is owner-signed repository state naming the sole
// principal permitted to attest external-identity bindings. Salt is public
// per-repository domain separation. SubjectHash is defined as lowercase hex
// SHA-256(u32be(len(salt)) || salt || u32be(len(issuer)) || issuer ||
// u32be(len(subject)) || subject), with byte lengths and exact UTF-8 input.
type IdentityAuthorityV1 struct {
	Schema          string                      `json:"schema"`
	Repository      string                      `json:"repository"`
	Policy          string                      `json:"policy"`
	PolicyEventID   string                      `json:"policy_event_id"`
	PreviousEventID string                      `json:"previous_event_id,omitempty"`
	AuthorityPubKey string                      `json:"authority_pubkey"`
	Salt            string                      `json:"salt"`
	OIDCIssuers     []string                    `json:"oidc_issuers,omitempty"`
	SCIM            *IdentitySCIMProvisioningV1 `json:"scim,omitempty"`
}

// IdentitySCIMProvisioningV1 is owner-signed mapping state. Raw SCIM user and
// group identifiers never appear here: the daemon hashes them locally with the
// repository salt. A SCIM user externalId is the OIDC subject for Issuer.
type IdentitySCIMProvisioningV1 struct {
	Issuer string                       `json:"issuer"`
	Groups []IdentitySCIMGroupMappingV1 `json:"groups"`
}

type IdentitySCIMGroupMappingV1 struct {
	ExternalIDHash   string      `json:"external_id_hash"`
	Team             string      `json:"team"`
	Roles            []GrantRole `json:"roles"`
	RepositoryScopes []string    `json:"repository_scopes"`
	ProjectScopes    []string    `json:"project_scopes,omitempty"`
	MethodScopes     []string    `json:"method_scopes,omitempty"`
}

type IdentityBindingAction string

const (
	IdentityBindingBind   IdentityBindingAction = "bind"
	IdentityBindingUnbind IdentityBindingAction = "unbind"
	IdentityBindingRotate IdentityBindingAction = "rotate"
)

func (a IdentityBindingAction) Valid() bool {
	return a == IdentityBindingBind || a == IdentityBindingUnbind || a == IdentityBindingRotate
}

type IdentityBindingV1 struct {
	Schema                   string                `json:"schema"`
	Repository               string                `json:"repository"`
	Policy                   string                `json:"policy"`
	PolicyEventID            string                `json:"policy_event_id"`
	IdentityAuthority        string                `json:"identity_authority"`
	IdentityAuthorityEventID string                `json:"identity_authority_event_id"`
	Issuer                   string                `json:"issuer"`
	SubjectHash              string                `json:"subject_hash"`
	PubKey                   string                `json:"pubkey"`
	PreviousEventID          string                `json:"previous_event_id,omitempty"`
	Action                   IdentityBindingAction `json:"action"`
}

func IdentitySubjectHash(saltHex, issuer, subject string) (string, error) {
	if !canonicalIssuer(issuer) {
		return "", fmt.Errorf("issuer must be a canonical absolute https URL no longer than %d bytes", MaxIdentityIssuerBytes)
	}
	if subject == "" || len(subject) > MaxIdentitySubjectBytes || subject != strings.TrimSpace(subject) || !utf8.ValidString(subject) || strings.ContainsRune(subject, '\x00') || strings.ContainsAny(subject, "\r\n") {
		return "", fmt.Errorf("subject must be canonical non-empty UTF-8")
	}
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) != IdentitySaltBytes || saltHex != strings.ToLower(saltHex) {
		return "", fmt.Errorf("salt must be %d bytes of lowercase hex", IdentitySaltBytes)
	}
	h := sha256.New()
	for _, part := range [][]byte{salt, []byte(issuer), []byte(subject)} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SCIMGroupExternalIDHash prevents raw enterprise group identifiers from
// reaching relays. Its framing is SHA-256 over u32be-length framed domain,
// decoded salt, issuer, and raw externalId bytes.
func SCIMGroupExternalIDHash(saltHex, issuer, externalID string) (string, error) {
	if !canonicalIssuer(issuer) {
		return "", fmt.Errorf("issuer must be a canonical absolute https URL")
	}
	if externalID == "" || len(externalID) > MaxIdentitySubjectBytes || externalID != strings.TrimSpace(externalID) || !utf8.ValidString(externalID) || strings.ContainsRune(externalID, '\x00') || strings.ContainsAny(externalID, "\r\n") {
		return "", fmt.Errorf("SCIM externalId must be canonical non-empty UTF-8")
	}
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) != IdentitySaltBytes || saltHex != strings.ToLower(saltHex) {
		return "", fmt.Errorf("salt must be %d bytes of lowercase hex", IdentitySaltBytes)
	}
	h := sha256.New()
	for _, part := range [][]byte{[]byte(SCIMGroupHashDomain), salt, []byte(issuer), []byte(externalID)} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func identitySortedUnique(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	result := out[:0]
	for _, value := range out {
		if value != "" && (len(result) == 0 || result[len(result)-1] != value) {
			result = append(result, value)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func canonicalIssuer(value string) bool {
	if value == "" || len(value) > MaxIdentityIssuerBytes || value != strings.TrimSpace(value) || !utf8.ValidString(value) || strings.ContainsRune(value, '\x00') || strings.ContainsAny(value, "\r\n") {
		return false
	}
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

func IdentityAuthorityDValue(repository string) (string, error) {
	return EntityDValue(EntityIdentityAuthority, repository, IdentityAuthorityEntityID)
}
func IdentityAuthorityCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntityIdentityAuthority, owner, repository, IdentityAuthorityEntityID)
}
func IdentityBindingDValue(repository, subjectHash string) (string, error) {
	return EntityDValue(EntityIdentityBinding, repository, subjectHash)
}

func CanonicalIdentityAuthorityV1(in IdentityAuthorityV1) (IdentityAuthorityV1, error) {
	out := in
	if out.Schema != SchemaIdentityAuthorityV1 {
		return out, fmt.Errorf("identity authority schema must be %s", SchemaIdentityAuthorityV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return out, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return out, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) || (out.PreviousEventID != "" && !lowerHexID(out.PreviousEventID)) {
		return out, fmt.Errorf("identity authority event pins must be lowercase event IDs")
	}
	if !lowerHexID(out.AuthorityPubKey) {
		return out, fmt.Errorf("authority_pubkey must be a lowercase public key")
	}
	salt, err := hex.DecodeString(out.Salt)
	if err != nil || len(salt) != IdentitySaltBytes || out.Salt != strings.ToLower(out.Salt) {
		return out, fmt.Errorf("salt must be %d bytes of lowercase hex", IdentitySaltBytes)
	}
	if len(out.OIDCIssuers) > MaxOIDCIssuers {
		return out, fmt.Errorf("too many oidc_issuers")
	}
	out.OIDCIssuers = append([]string(nil), out.OIDCIssuers...)
	for _, issuer := range out.OIDCIssuers {
		if !canonicalIssuer(issuer) {
			return out, fmt.Errorf("oidc issuer must be a canonical absolute https URL")
		}
	}
	sort.Strings(out.OIDCIssuers)
	for i := 1; i < len(out.OIDCIssuers); i++ {
		if out.OIDCIssuers[i-1] == out.OIDCIssuers[i] {
			return out, fmt.Errorf("oidc_issuers must be unique")
		}
	}
	if len(out.OIDCIssuers) == 0 {
		out.OIDCIssuers = nil
	}
	if out.SCIM != nil {
		scim := *out.SCIM
		if !canonicalIssuer(scim.Issuer) || !containsString(out.OIDCIssuers, scim.Issuer) {
			return out, fmt.Errorf("scim issuer must be present in oidc_issuers")
		}
		if len(scim.Groups) > MaxSCIMGroupMappings {
			return out, fmt.Errorf("too many scim group mappings")
		}
		scim.Groups = append([]IdentitySCIMGroupMappingV1(nil), scim.Groups...)
		seenTeams := make(map[string]struct{}, len(scim.Groups))
		for i := range scim.Groups {
			mapping := &scim.Groups[i]
			if !lowerHexID(mapping.ExternalIDHash) {
				return out, fmt.Errorf("scim group external_id_hash must be lowercase 32-byte hex")
			}
			anchor, err := TeamAnchorRepository(mapping.Team)
			if err != nil || anchor != out.Repository {
				return out, fmt.Errorf("scim group team must be anchored in the authority repository")
			}
			if _, duplicate := seenTeams[mapping.Team]; duplicate {
				return out, fmt.Errorf("scim group mappings must target unique teams")
			}
			seenTeams[mapping.Team] = struct{}{}
			if len(mapping.Roles) == 0 || len(mapping.Roles) > MaxGrantRoles {
				return out, fmt.Errorf("scim group roles are invalid")
			}
			mapping.Roles = append([]GrantRole(nil), mapping.Roles...)
			sort.Slice(mapping.Roles, func(i, j int) bool { return mapping.Roles[i] < mapping.Roles[j] })
			for j, role := range mapping.Roles {
				if !role.Grantable() || j > 0 && mapping.Roles[j-1] == role {
					return out, fmt.Errorf("scim group roles must be unique grantable roles")
				}
			}
			scopes, err := canonicalGrantScopes(grantScopeInput{
				repositoryScopes: mapping.RepositoryScopes,
				projectScopes:    mapping.ProjectScopes,
				methodScopes:     mapping.MethodScopes,
			})
			if err != nil {
				return out, fmt.Errorf("scim group scopes: %w", err)
			}
			mapping.RepositoryScopes = scopes.repositoryScopes
			mapping.ProjectScopes = scopes.projectScopes
			mapping.MethodScopes = scopes.methodScopes
			if !containsString(mapping.RepositoryScopes, out.Repository) {
				return out, fmt.Errorf("scim group repository_scopes must include the authority repository")
			}
			for _, repository := range mapping.RepositoryScopes {
				if err := validateRepositoryCoordinate(repository); err != nil || repository != out.Repository {
					return out, fmt.Errorf("scim group repository scope must equal the authority repository")
				}
			}
		}
		sort.Slice(scim.Groups, func(i, j int) bool { return scim.Groups[i].ExternalIDHash < scim.Groups[j].ExternalIDHash })
		for i := 1; i < len(scim.Groups); i++ {
			if scim.Groups[i-1].ExternalIDHash == scim.Groups[i].ExternalIDHash {
				return out, fmt.Errorf("scim group mappings must have unique hashes and teams")
			}
		}
		out.SCIM = &scim
	}
	return out, nil
}
func ValidateIdentityAuthority(v IdentityAuthorityV1) error {
	c, err := CanonicalIdentityAuthorityV1(v)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(c, v) {
		return fmt.Errorf("identity authority is not canonical")
	}
	return nil
}
func ValidateIdentityAuthoritySuccession(prev, next IdentityAuthorityV1) error {
	if prev.Repository != next.Repository || prev.Salt != next.Salt {
		return fmt.Errorf("identity authority succession changes repository or salt")
	}
	return nil
}
func BuildIdentityAuthorityEntity(v IdentityAuthorityV1) (CollaborationEntity, error) {
	c, err := CanonicalIdentityAuthorityV1(v)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityIdentityAuthority, c.Repository, IdentityAuthorityEntityID, c)
}
func DecodeIdentityAuthority(e CollaborationEntity) (IdentityAuthorityV1, error) {
	if e.Schema != SchemaCollaborationEntityV1 || e.Type != EntityIdentityAuthority || e.ID != IdentityAuthorityEntityID {
		return IdentityAuthorityV1{}, fmt.Errorf("entity is not an identity authority")
	}
	var v IdentityAuthorityV1
	if err := strictFormulaDecode(e.Data, &v); err != nil {
		return v, err
	}
	if err := ValidateIdentityAuthority(v); err != nil {
		return v, err
	}
	if e.Scope != v.Repository {
		return v, fmt.Errorf("identity authority entity identity does not match data")
	}
	return v, nil
}

func CanonicalIdentityBindingV1(in IdentityBindingV1) (IdentityBindingV1, error) {
	out := in
	if out.Schema != SchemaIdentityBindingV1 {
		return out, fmt.Errorf("identity binding schema must be %s", SchemaIdentityBindingV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return out, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return out, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) || !lowerHexID(out.IdentityAuthorityEventID) || !lowerHexID(out.SubjectHash) || !lowerHexID(out.PubKey) || (out.PreviousEventID != "" && !lowerHexID(out.PreviousEventID)) {
		return out, fmt.Errorf("identity binding hashes, pubkeys, and event pins must be lowercase 32-byte hex")
	}
	coord, err := IdentityAuthorityCoordinate(out.Repository)
	if err != nil || out.IdentityAuthority != coord {
		return out, fmt.Errorf("identity_authority does not match repository")
	}
	if !canonicalIssuer(out.Issuer) {
		return out, fmt.Errorf("issuer must be a canonical absolute https URL")
	}
	if !out.Action.Valid() {
		return out, fmt.Errorf("action must be bind, unbind, or rotate")
	}
	if (out.PreviousEventID == "") != (out.Action == IdentityBindingBind) {
		return out, fmt.Errorf("only a root binding may omit previous_event_id")
	}
	return out, nil
}
func ValidateIdentityBinding(v IdentityBindingV1) error {
	_, err := CanonicalIdentityBindingV1(v)
	return err
}
func ValidateIdentityBindingSubject(v IdentityBindingV1, authority IdentityAuthorityV1, rawSubject string) error {
	if v.Repository != authority.Repository {
		return fmt.Errorf("identity authority repository mismatch")
	}
	got, err := IdentitySubjectHash(authority.Salt, v.Issuer, rawSubject)
	if err != nil {
		return err
	}
	if got != v.SubjectHash {
		return fmt.Errorf("subject_hash does not match issuer, subject, and authority salt")
	}
	return nil
}
func ValidateIdentityBindingSuccession(prev, next IdentityBindingV1) error {
	if prev.Repository != next.Repository || prev.Issuer != next.Issuer || prev.SubjectHash != next.SubjectHash {
		return fmt.Errorf("identity binding succession changes identity")
	}
	switch next.Action {
	case IdentityBindingRotate:
		if prev.Action == IdentityBindingUnbind || prev.PubKey == next.PubKey {
			return fmt.Errorf("rotate requires an active binding and a new pubkey")
		}
	case IdentityBindingUnbind:
		if prev.Action == IdentityBindingUnbind || prev.PubKey != next.PubKey {
			return fmt.Errorf("unbind requires an active binding and unchanged pubkey")
		}
	case IdentityBindingBind:
		return fmt.Errorf("successor may not use bind")
	}
	return nil
}
func BuildIdentityBindingEntity(v IdentityBindingV1) (CollaborationEntity, error) {
	c, err := CanonicalIdentityBindingV1(v)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityIdentityBinding, c.Repository, c.SubjectHash, c)
}
func DecodeIdentityBinding(e CollaborationEntity) (IdentityBindingV1, error) {
	if e.Schema != SchemaCollaborationEntityV1 || e.Type != EntityIdentityBinding {
		return IdentityBindingV1{}, fmt.Errorf("entity is not an identity binding")
	}
	var v IdentityBindingV1
	if err := strictFormulaDecode(e.Data, &v); err != nil {
		return v, err
	}
	if err := ValidateIdentityBinding(v); err != nil {
		return v, err
	}
	if e.Scope != v.Repository || e.ID != v.SubjectHash {
		return v, fmt.Errorf("identity binding entity identity does not match data")
	}
	return v, nil
}
