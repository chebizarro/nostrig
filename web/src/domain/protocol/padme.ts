/**
 * Rounds a size up to the nearest PADME bucket boundary.
 *
 * The PADME (Padding Metadata Exposure) algorithm bucketed lengths so that an
 * observer learns only an order-of-magnitude measurement, not the exact byte
 * count. The buckets get coarser logarithmically in the logarithm of the input,
 * tying precision loss to the information already carried by the magnitude.
 *
 *    E = floor(log2(L))
 *    S = floor(log2(E)) + 1
 *    mask = (1 << (E - S)) - 1
 *    bucket = (L + mask) & ~mask
 *
 * Properties:
 *   - padmeBucket(x) >= x for all x >= 1
 *   - padmeBucket(padmeBucket(x)) === padmeBucket(x)
 *   - padmeBucket(0) === 0 (preserves reference-artifact rejection)
 */
export function padmeBucket(n: number): number {
  if (n <= 1) {
    return n
  }
  const L = Math.floor(n)
  const E = Math.floor(Math.log2(L))
  const S = Math.floor(Math.log2(E)) + 1
  if (E <= S) {
    return L
  }
  const bigL = BigInt(L)
  const shift = BigInt(E - S)
  const mask = (1n << shift) - 1n
  return Number((bigL + mask) & ~mask)
}

export const MIN_PADME_ATTACHMENT_SIZE = 64

/**
 * Reports whether value is a canonical Padme bucket output.
 *
 * A bucket output is exactly a fixed point of padmeBucket (the idempotency
 * property above), so membership is padmeBucket(value) === value. No precomputed
 * table is needed -- the previous implementation eagerly built a 100-million-entry
 * Set at module load, which blocked the semantic worker's boot for ~9 seconds.
 */
export function isPadmeBucket(value: number): boolean {
  return Number.isInteger(value) && value >= 0 && padmeBucket(value) === value
}