/**
 * MD5 over bytes, matching the digest the server stores in
 * `knowledge.file_hash` (see `calculateFileHash` in the Go service).
 *
 * The browser has no built-in MD5 — `crypto.subtle` only offers SHA-* — and the
 * upload-conflict preflight has to compare the local file with the stored hash
 * *before* sending any bytes, so a small, dependency-free implementation lives
 * here. A SHA digest would be useless for that comparison: it would never equal
 * the stored MD5.
 */

const SHIFTS = [
  7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22, 7, 12, 17, 22,
  5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20, 5, 9, 14, 20,
  4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23, 4, 11, 16, 23,
  6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21, 6, 10, 15, 21,
] as const

const CONSTANTS = Array.from(
  { length: 64 },
  (_, index) => Math.floor(Math.abs(Math.sin(index + 1)) * 0x100000000) >>> 0,
)

export interface Md5Digest {
  /** Feed the next bytes of the message. */
  update(bytes: Uint8Array): void
  /** Finalise and return the lowercase hex digest. The instance must not be reused. */
  hex(): string
}

export function createMd5(): Md5Digest {
  let a = 0x67452301
  let b = 0xefcdab89
  let c = 0x98badcfe
  let d = 0x10325476
  let totalBytes = 0
  const buffer = new Uint8Array(64)
  let buffered = 0

  const compress = (block: Uint8Array) => {
    const words = new Uint32Array(16)
    for (let index = 0; index < 16; index++) {
      const offset = index * 4
      words[index] = (
        block[offset]! |
        (block[offset + 1]! << 8) |
        (block[offset + 2]! << 16) |
        (block[offset + 3]! << 24)
      ) >>> 0
    }
    let a0 = a
    let b0 = b
    let c0 = c
    let d0 = d
    for (let index = 0; index < 64; index++) {
      let f: number
      let g: number
      if (index < 16) {
        f = (b0 & c0) | (~b0 & d0)
        g = index
      } else if (index < 32) {
        f = (d0 & b0) | (~d0 & c0)
        g = (5 * index + 1) % 16
      } else if (index < 48) {
        f = b0 ^ c0 ^ d0
        g = (3 * index + 5) % 16
      } else {
        f = c0 ^ (b0 | ~d0)
        g = (7 * index) % 16
      }
      f = (f + a0 + CONSTANTS[index]! + words[g]!) >>> 0
      a0 = d0
      d0 = c0
      c0 = b0
      b0 = (b0 + ((f << SHIFTS[index]!) | (f >>> (32 - SHIFTS[index]!)))) >>> 0
    }
    a = (a + a0) >>> 0
    b = (b + b0) >>> 0
    c = (c + c0) >>> 0
    d = (d + d0) >>> 0
  }

  const update = (bytes: Uint8Array) => {
    totalBytes += bytes.length
    let offset = 0
    if (buffered > 0) {
      const needed = 64 - buffered
      const take = Math.min(needed, bytes.length)
      buffer.set(bytes.subarray(0, take), buffered)
      buffered += take
      offset += take
      if (buffered === 64) {
        compress(buffer)
        buffered = 0
      }
    }
    while (offset + 64 <= bytes.length) {
      compress(bytes.subarray(offset, offset + 64))
      offset += 64
    }
    if (offset < bytes.length) {
      buffer.set(bytes.subarray(offset), 0)
      buffered = bytes.length - offset
    }
  }

  const hex = () => {
    const bitLength = totalBytes * 8
    // Padding: 0x80, then zeros until 56 mod 64, then the 64-bit little-endian
    // bit length. Message lengths that need more than 2^32 bits are not a
    // realistic document size, so the high word is derived arithmetically.
    const paddingLength = buffered < 56 ? 56 - buffered : 120 - buffered
    const tail = new Uint8Array(paddingLength + 8)
    tail[0] = 0x80
    const high = Math.floor(bitLength / 0x100000000)
    const low = bitLength >>> 0
    tail[paddingLength] = low & 0xff
    tail[paddingLength + 1] = (low >>> 8) & 0xff
    tail[paddingLength + 2] = (low >>> 16) & 0xff
    tail[paddingLength + 3] = (low >>> 24) & 0xff
    tail[paddingLength + 4] = high & 0xff
    tail[paddingLength + 5] = (high >>> 8) & 0xff
    tail[paddingLength + 6] = (high >>> 16) & 0xff
    tail[paddingLength + 7] = (high >>> 24) & 0xff
    update(tail)
    const digest = new Uint8Array(16)
    const words = [a, b, c, d]
    for (let index = 0; index < 4; index++) {
      const word = words[index]!
      digest[index * 4] = word & 0xff
      digest[index * 4 + 1] = (word >>> 8) & 0xff
      digest[index * 4 + 2] = (word >>> 16) & 0xff
      digest[index * 4 + 3] = (word >>> 24) & 0xff
    }
    return [...digest].map(byte => byte.toString(16).padStart(2, '0')).join('')
  }

  return { update, hex }
}

/** MD5 of an in-memory byte array, as lowercase hex. */
export function md5Hex(bytes: Uint8Array): string {
  const digest = createMd5()
  digest.update(bytes)
  return digest.hex()
}

/** Bytes hashed per read; large enough to be fast, small enough to stay responsive. */
const FILE_HASH_CHUNK_BYTES = 4 * 1024 * 1024

/**
 * MD5 of a File, streamed in chunks so a 50 MB document does not have to be
 * loaded into memory at once. `onProgress` receives 0..1.
 */
export async function fileMd5Hex(
  file: Blob,
  onProgress?: (ratio: number) => void,
): Promise<string> {
  const digest = createMd5()
  const total = file.size
  let offset = 0
  while (offset < total) {
    const end = Math.min(total, offset + FILE_HASH_CHUNK_BYTES)
    const slice = typeof file.slice === 'function'
      ? file.slice(offset, end)
      : file
    const buffer = await slice.arrayBuffer()
    digest.update(new Uint8Array(buffer))
    offset = end
    onProgress?.(total === 0 ? 1 : offset / total)
  }
  onProgress?.(1)
  return digest.hex()
}

/** Which MD5 is available for a File; null when the browser cannot read it. */
export async function safeFileMd5Hex(file: File): Promise<string | null> {
  try {
    return await fileMd5Hex(file)
  } catch {
    return null
  }
}
