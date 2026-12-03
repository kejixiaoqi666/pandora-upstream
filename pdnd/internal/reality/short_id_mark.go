package reality

// 专属 short_id（本仓库加，上游没有）：面板开了订阅水印后，给每份凭据下发
// 「节点原 short_id 的前 4 字节 + 凭据派生的 4 字节码」，节点据此在日志里认出这份配置是谁的。
// 原 short_id 必须不超过 4 字节（8 位十六进制）才能这样拼；更长的照旧只认原值。

// ShortIdAccepted 报告客户端 short_id 是否放行：先按 ShortIds 精确匹配；ShortIdMark 为真时，
// 再看后 4 字节非零、且前 4 字节加 4 个零字节是 ShortIds 里的一项。
func (c *Config) ShortIdAccepted(id [8]byte) bool {
	if c.ShortIds[id] {
		return true
	}
	return c.ShortIdMark && ShortIdMarked(id) && c.ShortIds[ShortIdBase(id)]
}

// ShortIdMarked 报告 short_id 的后 4 字节是否非零（即带了专属码）。
func ShortIdMarked(id [8]byte) bool {
	return id[4]|id[5]|id[6]|id[7] != 0
}

// ShortIdBase 是专属 short_id 去掉后 4 字节码后的原 short_id（补零到 8 字节）。
func ShortIdBase(id [8]byte) [8]byte {
	var base [8]byte
	copy(base[:4], id[:4])
	return base
}
