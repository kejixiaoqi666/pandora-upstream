package kernel

func NewDefaultAdapterRegistry() *AdapterRegistry {
	r := NewAdapterRegistry()
	_ = r.Register("vless", newVLESSAdapter)
	_ = r.Register("trojan", newTrojanAdapter)
	_ = r.Register("vmess", newVMessAdapter)
	_ = r.Register("shadowsocks", newShadowsocksAdapter)
	_ = r.Register("ss", newShadowsocksAdapter)
	_ = r.Register("hysteria2", newHysteria2Adapter)
	_ = r.Register("hy3", newHY3Adapter)
	_ = r.Register("tuic", newTUICAdapter)
	_ = r.Register("anytls", newAnyTLSAdapter)
	_ = r.Register("socks", newSOCKSAdapter)
	_ = r.Register("http", newHTTPProxyAdapter)
	_ = r.Register("naive", newNaiveAdapter)
	_ = r.Register("shadowtls", newShadowTLSAdapter)
	_ = r.Register("mieru", newMieruAdapter)
	_ = r.Register("juicity", newJuicityAdapter)
	_ = r.Register("fless", newFlessAdapter)
	_ = r.Register("fraw", newFrawAdapter)
	return r
}
