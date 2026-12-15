import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const repoVersion = readFileSync(join(root, 'VERSION'), 'utf8').trim()

test('Zed extension.toml is valid and aligned with VERSION', () => {
  const toml = readFileSync(join(root, 'editors/zed/extension.toml'), 'utf8')
  assert.match(toml, /id\s*=\s*"reflect"/)
  assert.match(toml, /schema_version\s*=\s*1/)
  assert.ok(toml.includes(`version = "${repoVersion}"`), `zed version must match VERSION (${repoVersion})`)
  assert.ok(toml.includes(`v${repoVersion}/reflect_${repoVersion}_darwin_arm64.tar.gz`))
  assert.ok(toml.includes(`v${repoVersion}/reflect_${repoVersion}_linux_amd64.tar.gz`))
  assert.ok(toml.includes('args = ["acp"]'))
})

test('JetBrains acp-server.json is valid and aligned with VERSION', () => {
  const jb = JSON.parse(readFileSync(join(root, 'editors/jetbrains/acp-server.json'), 'utf8'))
  assert.equal(jb.protocol, 'acp')
  assert.equal(jb.protocol_version, 1)
  assert.equal(jb.command, 'reflect')
  assert.deepEqual(jb.args, ['acp'])
  assert.equal(jb.version, repoVersion)
})

test('VS Code package.json is valid and aligned with VERSION', () => {
  const pkg = JSON.parse(readFileSync(join(root, 'editors/vscode/package.json'), 'utf8'))
  assert.equal(pkg.name, 'reflect-vscode')
  assert.equal(pkg.version, repoVersion)
  assert.ok(Array.isArray(pkg.contributes.commands) && pkg.contributes.commands.length >= 6)
})

test('flake.nix fetches verified release archives with real SRI hashes', () => {
  const flake = readFileSync(join(root, 'flake.nix'), 'utf8')
  assert.ok(flake.includes('pkgs.stdenvNoCC.mkDerivation'))
  assert.ok(flake.includes('pkgs.fetchurl'))
  assert.ok(!flake.includes('vendorHash = null'))
  const hashes = flake.match(/hash = "sha256-[A-Za-z0-9+/=]{43,44}";/g) || []
  assert.equal(hashes.length, 4)
})
