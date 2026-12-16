// 私钥只留在内存里。用 Go overlay 把测试公钥编进临时节点，不改仓库的签名根。
import { execFileSync } from 'node:child_process'
import { createHash, generateKeyPairSync, sign } from 'node:crypto'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

const work = resolve(process.argv[2])
const mode = process.env.UPGRADE_SOURCES ?? 'current'
if (!['current', 'released', 'pre-heartbeat'].includes(mode)) throw new Error('UPGRADE_SOURCES 只支持 current、released 或 pre-heartbeat')
// 固定已发布提交，不执行调用者指定的任意历史代码。
const releases = {
  A: ['v2026.12.1797230807', '31850e5b6e80e9317bc5d05b185ddb12e57abb77'],
  B: mode === 'pre-heartbeat'
    ? ['v2026.12.1797248215', '79f5ea55ca38bec0c91f83c77ff8d4d544c05bfb']
    : ['v2026.12.1797303356', '2bab20e8b76d630b02e06094451f2645831c86ee'],
}

function nodeSource(version) {
  if (mode === 'current' || !releases[version]) return resolve('pdnd')
  const [tag, commit] = releases[version]
  const root = `${work}/source-${version}`
  mkdirSync(root)
  console.log(`${version}: ${tag} (${commit})`)
  execFileSync('git', ['--no-replace-objects', 'archive', '-o', `${root}/source.tar`, commit, 'pdnd', 'nodeapi'])
  execFileSync('tar', ['-xf', `${root}/source.tar`, '-C', root])
  return `${root}/pdnd`
}

const digest = data => createHash('sha256').update(data).digest('hex')
const { publicKey, privateKey } = generateKeyPairSync('ed25519')
const pub = publicKey.export({ format: 'der', type: 'spki' }).subarray(-32)
writeFileSync(`${work}/test.pub`, pub.toString('base64'))

function overlay(pdnd, version) {
  const key = `${pdnd}/upgrade/keys/test-e2e.pub`
  // 在各版自己的接收入口记任务号，避免把当前通道实现带进旧版。
  const session = `${pdnd}/panel/session.go`
  const receive = 'if u := body.Command.GetUpgrade(); u != nil {'
  const source = readFileSync(session, 'utf8')
  if (source.split(receive).length !== 2) throw new Error(`请核对 ${version} 节点升级接收入口`)
  const patched = `${work}/session-${version}.go`
  const path = `${work}/overlay-${version}.json`
  writeFileSync(patched, source.replace(receive, `${receive}\nprintln("upgrade-received", u.GetJobId())`))
  writeFileSync(path, JSON.stringify({ Replace: { [key]: `${work}/test.pub`, [session]: patched } }))
  return path
}

const arch = execFileSync('go', ['env', 'GOARCH'], { encoding: 'utf8' }).trim()
const versions = process.env.UPGRADE_DRILL === 'rapid' ? 'ABCDE' : 'ABC'
for (const [index, version] of [...versions].entries()) {
  const serial = 101 + index
  const dir = `${work}/${version}`
  const file = `pandora-native-linux-${arch}`
  mkdirSync(dir)
  const pdnd = nodeSource(version)
  execFileSync('go', ['-C', pdnd, 'build', '-buildvcs=false', '-overlay', overlay(pdnd, version), '-ldflags',
    `-s -w -X main.buildVersion=${version} -X main.buildSerial=${serial}`, '-o', `${dir}/${file}`, '.'], { stdio: 'inherit' })
  const sha256 = digest(readFileSync(`${dir}/${file}`))
  const manifest = JSON.stringify({ schema: 1, version, serial, artifacts: { [`linux-${arch}`]: { file, sha256 } } })
  writeFileSync(`${dir}/pdnd-manifest.json`, manifest)
  writeFileSync(`${dir}/pdnd-manifest.json.sig`, JSON.stringify({
    key_id: digest(pub).slice(0, 16), sig: sign(null, Buffer.from(manifest), privateKey).toString('base64'),
  }))
}
