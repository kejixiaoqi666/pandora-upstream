// 私钥只留在内存里。用 Go overlay 把测试公钥编进临时节点，不改仓库的签名根。
import { execFileSync } from 'node:child_process'
import { createHash, generateKeyPairSync, sign } from 'node:crypto'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

const work = process.argv[2]
const digest = data => createHash('sha256').update(data).digest('hex')
const { publicKey, privateKey } = generateKeyPairSync('ed25519')
const pub = publicKey.export({ format: 'der', type: 'spki' }).subarray(-32)
writeFileSync(`${work}/test.pub`, pub.toString('base64'))
const key = resolve('pdnd/upgrade/keys/test-e2e.pub')
writeFileSync(`${work}/overlay.json`, JSON.stringify({ Replace: { [key]: `${work}/test.pub` } }))
const arch = execFileSync('go', ['env', 'GOARCH'], { encoding: 'utf8' }).trim()
for (const [index, version] of [...'ABC'].entries()) {
  const serial = 101 + index
  const dir = `${work}/${version}`
  const file = `pandora-native-linux-${arch}`
  mkdirSync(dir)
  execFileSync('go', ['-C', 'pdnd', 'build', '-overlay', `${work}/overlay.json`, '-ldflags',
    `-s -w -X main.buildVersion=${version} -X main.buildSerial=${serial}`, '-o', `${dir}/${file}`, '.'], { stdio: 'inherit' })
  const sha256 = digest(readFileSync(`${dir}/${file}`))
  const manifest = JSON.stringify({ schema: 1, version, serial, artifacts: { [`linux-${arch}`]: { file, sha256 } } })
  writeFileSync(`${dir}/pdnd-manifest.json`, manifest)
  writeFileSync(`${dir}/pdnd-manifest.json.sig`, JSON.stringify({
    key_id: digest(pub).slice(0, 16), sig: sign(null, Buffer.from(manifest), privateKey).toString('base64'),
  }))
}
