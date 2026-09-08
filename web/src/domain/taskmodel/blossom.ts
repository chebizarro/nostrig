const blossomExtRe = /([a-f0-9]{64})(\..+)?$/

/**
 * Removes the MIME extension suffix from a Blossom server URL so the last
 * path segment is exactly the 64-hex sha256.
 *
 * The vendored Blossom server appends an extension (e.g. ".png") to the digest
 * when it guesses a media type. Manifest's validators require the URL to end
 * in its sha256, so the extension must be stripped before constructing a
 * reference or passing the URL into validateArtifacts.
 *
 * Edge cases:
 *   - No extension present: returned unchanged.
 *   - Extension present: the extension and trailing dot are removed.
 *   - An unparseable URL is returned unchanged.
 *   - No 64-hex sha256 found in the path: returned unchanged.
 */
export function stripBlossomExtension(rawUrl: string): string {
  let url: URL
  try {
    url = new URL(rawUrl)
  } catch {
    return rawUrl
  }
  const replaced = url.pathname.replace(blossomExtRe, '$1')
  if (replaced === url.pathname) {
    return rawUrl
  }
  url.pathname = replaced
  return url.href
}