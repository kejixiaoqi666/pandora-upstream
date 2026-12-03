// 独立于Go/Pion实现的公开预共享夹具；运行node生成可复核的JSON和MAC。
const { createHash, createHmac } = require('node:crypto');

const parameters = {
  version: 1,
  scope: '01'.repeat(16),
  user: 'public-user-fixture',
  session: '02'.repeat(16),
  role: 'controlling',
  issued_at: 1800000000,
  expires_at: 1800000060,
  ice: {
    usernameFragment: 'publicIceUser',
    password: 'publicIceFixture'.repeat(2),
    iceLite: false,
  },
  candidates: [{
    foundation: '1234',
    priority: 2130706431,
    address: '192.0.2.1',
    protocol: 1, // Pion ICEProtocolUDP的JSON值，不是String()的udp。
    port: 23456,
    type: 'host',
    component: 1,
    relatedAddress: '',
    relatedPort: 0,
    tcpType: '',
    sdpMid: '',
    sdpMLineIndex: 0,
  }],
  dtls: {
    role: 2, // Pion DTLSRoleClient的JSON值。
    fingerprints: [{ algorithm: 'sha-256', value: Array(32).fill('01').join(':') }],
  },
  sctp: { maxMessageSize: 16384 },
  proof: '',
};
const unsignedJSON = JSON.stringify(parameters);
const key = createHash('sha256').update('public-preshared-password').digest();
const proof = createHmac('sha256', key)
  .update('pandora/fraw/preshared/v1\0')
  .update(unsignedJSON)
  .digest();
console.log(JSON.stringify({ unsigned_json: unsignedJSON, proof_hex: proof.toString('hex'), proof_base64url: proof.toString('base64url') }, null, 2));
