/**
 * The semantic core's identity.
 *
 * It matches the Go `Config.MaterializerVersion` the corpora were generated
 * under. A checkpoint carries the version that produced it, and restoring one
 * under a different version is refused rather than reinterpreted.
 */
export const PROTOCOL_VERSION = '3'
export const SEMANTIC_CORE_VERSION = 'work-item-1'
