import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const repoVersion = readFileSync(join(root, 'VERSION'), 'utf8').trim()

const PLATFORMS = [
  ['reflect-darwin-arm64', 'darwin', 'arm64'],
  ['reflect-darwin-x64', 'darwin', 'x64'],
  ['reflect-linux-arm64', 'linux', 'arm64'],
  ['reflect-linux-x64', 'linux', 'x64'],
  ['reflect-win32-arm64', 'win32', 'arm64'],
  ['reflect-win32-x64', 'win32', 'x64'],
]

test('npm root and platform packages match VERSION and pass npm pack --dry-run', () => {
  const rootPkg = JSON.parse(readFileSync(join(root, 'npm/reflect/package.json'), 'utf8'))
  assert.equal(rootPkg.version, repoVersion)
  for (const [dir, osName, cpuName] of PLATFORMS) {
    const pkg = JSON.parse(readFileSync(join(root, 'npm', dir, 'package.json'), 'utf8'))
    assert.equal(pkg.version, repoVersion, `${dir} version mismatch`)
    assert.deepEqual(pkg.os, [osName])
    assert.deepEqual(pkg.cpu, [cpuName])
    assert.equal(rootPkg.optionalDependencies[pkg.name], repoVersion)
  }

  const out = execFileSync('npm', ['pack', '--dry-run', '--json'], {
    cwd: join(root, 'npm/reflect'),
    encoding: 'utf8',
  })
  const packed = JSON.parse(out)
  assert.equal(packed[0].version, repoVersion)
  assert.ok(packed[0].files.length > 0)
})
