package protocol

import (
	"net/url"
	"regexp"
)

var blossomExtRe = regexp.MustCompile(`([a-f0-9]{64})(\..+)?$`)

// StripBlossomExtension removes the MIME extension suffix from a Blossom
// server URL so the last path segment is exactly the 64-hex sha256.
//
// The vendored Blossom server appends an extension (e.g. ".png") to the digest
// when it guesses a media type. Manifest's validators require the URL to end
// in its sha256, so the extension must be stripped before constructing a
// reference or passing the URL into validateArtifacts.
//
// Edge cases:
//   - No extension present: returned unchanged.
//   - Extension present: the extension and trailing dot are removed.
//   - The URL is unparseable: returned unchanged.
//   - No 64-hex sha256 found in the path: returned unchanged.
func StripBlossomExtension(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	replaced := blossomExtRe.ReplaceAllString(u.Path, "${1}")
	if replaced == u.Path {
		return rawURL
	}
	u.Path = replaced
	return u.String()
}
