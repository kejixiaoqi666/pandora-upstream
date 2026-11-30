package service

// 规则包的签名密钥：第一次用到时生成 Ed25519 密钥对，私钥用主密钥封存后存库，公钥随规则包下发，
// 节点在第一次收到时钉住（之后只认这把，见 pdnd/kernel/defense_rules.go）。
// 主密钥没装配（echSealer 为空）时规则管理仍可用，只是编译与下发返回「不可用」，节点保持原样。

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/nodeapi/defrules"
)

const defenseSigningAAD = "node_defense_signing_key"

var errDefenseSealerMissing = errs.Newf(errs.Unavailable, "节点模块未装配主密钥封存器，不能签发防御规则")

// defenseSigner 是已解封的签名密钥。
type defenseSigner struct {
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	keyID string
}

func (g *defenseSigner) sign(bundle []byte) []byte { return defrules.Sign(g.priv, bundle) }

// defenseSignerCache 是进程里的签名密钥缓存，零值可用。
type defenseSignerCache struct {
	mu sync.Mutex
	s  *defenseSigner
}

// signer 返回签名密钥，库里没有就生成并存下。并发初始化时只有一个赢，输的那边读回赢家的。
func (s *Service) signer(ctx context.Context) (*defenseSigner, error) {
	if s.sealer == nil {
		return nil, errDefenseSealerMissing
	}
	s.defSigner.mu.Lock()
	defer s.defSigner.mu.Unlock()
	if s.defSigner.s != nil {
		return s.defSigner.s, nil
	}
	row, ok, err := s.repo.GetDefenseSigningKey(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		sealed, err := s.sealer.Seal(priv, []byte(defenseSigningAAD))
		clear(priv)
		if err != nil {
			return nil, err
		}
		if err := s.repo.InsertDefenseSigningKeyIfAbsent(ctx, repo.DefenseSigningKeyRow{
			KeyID: defrules.KeyID(pub), PublicKey: pub, PrivateSealed: sealed, CreatedAt: s.clock().UTC().Truncate(time.Microsecond),
		}); err != nil {
			return nil, err
		}
		if row, ok, err = s.repo.GetDefenseSigningKey(ctx); err != nil {
			return nil, err
		} else if !ok {
			return nil, errors.New("node: 创建防御签名密钥后仍读不到行")
		}
	}
	plain, err := s.sealer.Open(row.PrivateSealed, []byte(defenseSigningAAD))
	if err != nil {
		return nil, errors.New("node: 打开防御签名私钥失败（主密钥变了？）")
	}
	if len(plain) != ed25519.PrivateKeySize || len(row.PublicKey) != ed25519.PublicKeySize {
		clear(plain)
		return nil, errors.New("node: 防御签名密钥长度不对")
	}
	priv := ed25519.PrivateKey(plain)
	if !ed25519.PublicKey(priv.Public().(ed25519.PublicKey)).Equal(ed25519.PublicKey(row.PublicKey)) {
		clear(plain)
		return nil, errors.New("node: 防御签名私钥与公钥对不上")
	}
	s.defSigner.s = &defenseSigner{priv: priv, pub: ed25519.PublicKey(row.PublicKey), keyID: row.KeyID}
	return s.defSigner.s, nil
}
