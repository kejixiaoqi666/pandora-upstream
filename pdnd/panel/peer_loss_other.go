//go:build !linux

package panel

// collectPeerSamples 在非 Linux 上没有数据源，返回空（心跳不带 peer_loss）。
func collectPeerSamples() ([]connSample, error) { return nil, nil }
