-- +goose Up
-- 节点自签证书：cert_mode=self 的节点由面板生成一张长期自签证书（ECDSA P-256），私钥经 Sealer 封存
-- （AAD "node_self_cert:<节点 id>"），证书与私钥随配置文档内联下发给节点，指纹（DER 的 SHA-256）写进订阅供客户端钉扎。
-- 属 node 模块，只有 node 的 repo 读写。identifier 是签发时的节点地址，地址变了才重签。
--
-- 锁与耗时：新建空表，瞬间完成；不改现有表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_self_certs (
  node_id     uuid PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
  identifier  text NOT NULL CHECK (char_length(identifier) BETWEEN 1 AND 253),
  cert_pem    text NOT NULL CHECK (char_length(cert_pem) BETWEEN 1 AND 4096),
  key_sealed  bytea NOT NULL CHECK (octet_length(key_sealed) BETWEEN 1 AND 1024),
  fingerprint text NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
  not_after   timestamptz NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);

-- 授权不写在迁移里：安装与升级在 migrate up 之后跑 configure-app-role.sql。

-- +goose Down
-- 自签证书一起丢弃（回滚后的代码不认识 cert_mode=self；这类节点需改回其它证书来源再回滚）。
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS node_self_certs;
