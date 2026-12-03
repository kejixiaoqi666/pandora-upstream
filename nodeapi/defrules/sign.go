package defrules

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// signDomain 是签名的域前缀：同一把钥匙签别的东西时，签名不能被拿来冒充规则包。
const signDomain = "pandora-defense-rules-v1\x00"

// ErrBadSignature 表示签名、公钥或钥匙 id 对不上。
var ErrBadSignature = errors.New("defrules: 规则包签名无效")

// Sign 用面板的 Ed25519 私钥对整个规则包签名。
func Sign(priv ed25519.PrivateKey, bundle []byte) []byte {
	return ed25519.Sign(priv, signedMessage(bundle))
}

// Verify 用钉住的公钥验签；公钥长度不对、签名长度不对都按无效处理，不会 panic。
func Verify(pub ed25519.PublicKey, bundle, sig []byte) error {
	if len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize {
		return ErrBadSignature
	}
	if !ed25519.Verify(pub, signedMessage(bundle), sig) {
		return ErrBadSignature
	}
	return nil
}

func signedMessage(bundle []byte) []byte {
	msg := make([]byte, 0, len(signDomain)+len(bundle))
	msg = append(msg, signDomain...)
	return append(msg, bundle...)
}

// KeyID 是公钥的短标识（SHA-256 前 8 字节的十六进制），写进 DefenseRules.key_id，便于日志与轮换时对照。
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}
