import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createMd5, fileMd5Hex, md5Hex, safeFileMd5Hex } from './md5.ts'

const encoder = new TextEncoder()

test('MD5 matches the published test vectors', () => {
  assert.equal(md5Hex(encoder.encode('')), 'd41d8cd98f00b204e9800998ecf8427e')
  assert.equal(md5Hex(encoder.encode('a')), '0cc175b9c0f1b6a831c399e269772661')
  assert.equal(md5Hex(encoder.encode('abc')), '900150983cd24fb0d6963f7d28e17f72')
  assert.equal(md5Hex(encoder.encode('message digest')), 'f96b697d7cb7938d525a2f31aaf161d0')
  assert.equal(
    md5Hex(encoder.encode('12345678901234567890123456789012345678901234567890123456789012345678901234567890')),
    '57edf4a22be3c955ac49da2e2107b67a',
  )
})

test('MD5 does not depend on how the input is chunked', () => {
  const message = encoder.encode('The quick brown fox jumps over the lazy dog')
  const expected = '9e107d9d372bb6826bd81d3542a419d6'
  assert.equal(md5Hex(message), expected)

  for (const size of [1, 7, 13, 55, 56, 63, 64, 65, 100]) {
    const digest = createMd5()
    for (let offset = 0; offset < message.length; offset += size) {
      digest.update(message.subarray(offset, offset + size))
    }
    assert.equal(digest.hex(), expected, `chunk size ${size}`)
  }
})

test('file MD5 hashes a Blob in chunks and reports progress', async () => {
  const bytes = encoder.encode('hello world')
  const blob = new Blob([bytes])
  const progress: number[] = []
  assert.equal(await fileMd5Hex(blob, ratio => progress.push(ratio)), md5Hex(bytes))
  assert.equal(progress.at(-1), 1)
})

test('safeFileMd5Hex degrades to null instead of throwing', async () => {
  const broken = {
    size: 4,
    slice: () => ({ arrayBuffer: () => Promise.reject(new Error('unreadable')) }),
  } as unknown as File
  assert.equal(await safeFileMd5Hex(broken), null)
})
