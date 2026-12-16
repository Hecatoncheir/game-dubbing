// Модуль ooz-wasm используется только для чтения сжатых блоков.
import { readFileSync, realpathSync, writeFileSync } from 'node:fs'
import { join, sep, relative, isAbsolute } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createHash } from 'node:crypto'

const [modulePath, root, output] = process.argv.slice(1)
const { decompressUnsafe } = await import(pathToFileURL(modulePath))
const base = realpathSync(root)

function extract(source, start, size) {
  const total = source.readUInt32LE(0)
  const count = source.readUInt32LE(36)
  const width = source.readUInt32LE(40)
  if (width !== 262144 || count !== Math.ceil(total / width) ||
      source.readUInt32LE(8) !== 48 + 4 * count ||
      !size || size > 512 * 1024 * 1024 || start + size > total) {
    throw Error('Некорректный диапазон Bundles2')
  }
  const bytes = Buffer.alloc(size)
  let pos = 60 + 4 * count
  for (let i = 0; i * width < start + size; i++) {
    const next = pos + source.readUInt32LE(60 + 4 * i)
    if (next <= pos || next > source.length) throw Error('Обрезан блок Bundles2')
    const offset = i * width
    if (offset + width > start) {
      const raw = decompressUnsafe(source.subarray(pos, next), Math.min(width, total - offset))
      bytes.set(raw.subarray(Math.max(0, start - offset), start + size - offset), Math.max(0, offset - start))
    }
    pos = next
  }
  return bytes
}

const groups = JSON.parse(readFileSync(0, 'utf8'))
for (const [file, entries] of Object.entries(groups)) {
  const path = realpathSync(join(base, file))
  const local = relative(base, path)
  if (isAbsolute(local) || local.split(sep)[0] === '..') throw Error('Путь вне Bundles2')
  const source = readFileSync(path)
  if (file === '_.index.bin') {
    const digest = createHash('sha256').update(source).digest('hex')
    process.stdout.write(digest)
  }
  for (const { ID, Start, Size } of entries) {
    const bytes = extract(source, Start, Size || source.readUInt32LE(0))
    writeFileSync(join(output, String(ID)), bytes, { flag: 'wx', mode: 0o600 })
  }
}
