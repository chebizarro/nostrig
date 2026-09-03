package protocol

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	NamespaceTaskCheckpoint = "task"
	maxDValueBytes          = 512
)

// DValue is the decoded form of a Manifest namespaced d tag.
type DValue struct {
	Namespace string
	Scope     string
	ID        string
}

// BuildDValue constructs namespace:<escaped-scope>:<escaped-id>. Components use
// canonical RFC 3986 percent-encoding so colons in Nostr coordinates are safe.
func BuildDValue(namespace, scope, id string) (string, error) {
	if err := validateNamespace(namespace); err != nil {
		return "", err
	}
	if scope == "" || id == "" || !utf8.ValidString(scope) || !utf8.ValidString(id) {
		return "", fmt.Errorf("d scope and id must be non-empty UTF-8")
	}
	d := namespace + ":" + escapeDComponent(scope) + ":" + escapeDComponent(id)
	if len(d) > maxDValueBytes {
		return "", fmt.Errorf("d value exceeds %d bytes", maxDValueBytes)
	}
	return d, nil
}

// EntityDValue builds the canonical d value for an entity type.
func EntityDValue(entityType EntityType, scope, id string) (string, error) {
	namespace, ok := entityType.Namespace()
	if !ok {
		return "", fmt.Errorf("unknown entity type %q", entityType)
	}
	return BuildDValue(namespace, scope, id)
}

// TaskCheckpointDValue builds the canonical d value for TaskCheckpointV3.
func TaskCheckpointDValue(repositoryCoordinate, taskID string) (string, error) {
	return BuildDValue(NamespaceTaskCheckpoint, repositoryCoordinate, taskID)
}

// EntityCoordinate builds the addressable kind-30910 coordinate for an entity
// authored by author. Callers never assemble coordinate strings by hand, so a
// scope containing colons stays canonically encoded.
func EntityCoordinate(entityType EntityType, author, scope, id string) (string, error) {
	if len(author) != 64 || !isHex(author, 32) || author != strings.ToLower(author) {
		return "", fmt.Errorf("entity coordinate author must be a lowercase public key")
	}
	d, err := EntityDValue(entityType, scope, id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%s:%s", KindCollaborationEntity, author, d), nil
}

// OrganizationDValue builds org:<encoded-anchor-repository>:<organization-id>.
func OrganizationDValue(anchorRepository, organizationID string) (string, error) {
	return EntityDValue(EntityOrganization, anchorRepository, organizationID)
}

// TeamDValue builds team:<encoded-organization-coordinate>:<team-id>.
func TeamDValue(organizationCoordinate, teamID string) (string, error) {
	return EntityDValue(EntityTeam, organizationCoordinate, teamID)
}

// RoleGrantDValue builds grant:<encoded-team-coordinate>:<principal-pubkey>.
func RoleGrantDValue(teamCoordinate, principal string) (string, error) {
	return EntityDValue(EntityRoleGrantSnapshot, teamCoordinate, principal)
}

// ProjectDValue builds project:<encoded-repository>:<project-id> or
// initiative:<encoded-repository>:<project-id>.
//
// A project-family entity is anchored at its repository, not at a team: a team
// association is planning metadata a project may change, and moving a project
// between teams must not change the coordinate every task, parent, and
// dependency already names.
func ProjectDValue(entityType EntityType, repository, projectID string) (string, error) {
	if entityType != EntityProject && entityType != EntityInitiative {
		return "", fmt.Errorf("entity type %q is not a project-family entity", entityType)
	}
	return EntityDValue(entityType, repository, projectID)
}

// ParseDValue parses and canonicalizes a Manifest d value.
func ParseDValue(value string) (DValue, error) {
	if len(value) > maxDValueBytes {
		return DValue{}, fmt.Errorf("d value exceeds %d bytes", maxDValueBytes)
	}
	parts := strings.Split(value, ":")
	if len(parts) != 3 {
		return DValue{}, fmt.Errorf("d value must have namespace:scope:id form")
	}
	if err := validateNamespace(parts[0]); err != nil {
		return DValue{}, err
	}
	scope, err := unescapeDComponent(parts[1])
	if err != nil || scope == "" {
		return DValue{}, fmt.Errorf("invalid d scope")
	}
	id, err := unescapeDComponent(parts[2])
	if err != nil || id == "" {
		return DValue{}, fmt.Errorf("invalid d id")
	}
	if !utf8.ValidString(scope) || !utf8.ValidString(id) {
		return DValue{}, fmt.Errorf("d scope and id must be UTF-8")
	}
	parsed := DValue{Namespace: parts[0], Scope: scope, ID: id}
	canonical, err := BuildDValue(parsed.Namespace, parsed.Scope, parsed.ID)
	if err != nil || canonical != value {
		return DValue{}, fmt.Errorf("d value is not canonically encoded")
	}
	return parsed, nil
}

// ValidateRepositoryCoordinate reports whether value is a well-formed kind-30617
// repository coordinate. It is exported so packages outside this one can hold
// themselves to the same anchor rule instead of accepting any string that
// happens to contain colons.
func ValidateRepositoryCoordinate(value string) error { return validateRepositoryCoordinate(value) }

// ValidatePolicyCoordinate reports whether value identifies
// policy:<repository>:current for the given repository.
func ValidatePolicyCoordinate(value, repository string) error {
	return validatePolicyCoordinate(value, repository)
}

// OpaqueReference bounds an opaque delivery-channel or delivery-target
// reference to a shape that cannot express a URL, a credential, or whitespace.
//
// Signed state is public to everyone who can read the entity carrying it, so a
// reference in it must be resolvable only by an adapter that already holds the
// secret out of band. This grammar is shared by view subscription targets and
// notification routes deliberately: two grammars would eventually differ, and
// the looser one would become the way to smuggle a webhook URL into a signed
// preference.
func OpaqueReference(value string, maxBytes int) bool {
	if value == "" || maxBytes <= 0 || len(value) > maxBytes {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-' || c == '/':
			if index == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validateNamespace(namespace string) error {
	if namespace == "" || len(namespace) > 32 {
		return fmt.Errorf("invalid d namespace")
	}
	for _, r := range namespace {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("invalid d namespace %q", namespace)
		}
	}
	return nil
}

func escapeDComponent(value string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

func unescapeDComponent(value string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '%' {
			b.WriteByte(value[i])
			continue
		}
		if i+2 >= len(value) {
			return "", fmt.Errorf("truncated percent escape")
		}
		hi, ok := fromHex(value[i+1])
		if !ok {
			return "", fmt.Errorf("invalid percent escape")
		}
		lo, ok := fromHex(value[i+2])
		if !ok {
			return "", fmt.Errorf("invalid percent escape")
		}
		b.WriteByte(hi<<4 | lo)
		i += 2
	}
	return b.String(), nil
}

func fromHex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}
