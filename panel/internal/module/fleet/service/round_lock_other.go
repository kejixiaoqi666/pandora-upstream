//go:build !linux

package service

// 节点轮次脚本只在 Linux 面板机运行。
func (s *Service) lockJobCreation() (func(), error) { return func() {}, nil }
