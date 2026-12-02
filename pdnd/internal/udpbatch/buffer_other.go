//go:build !linux

package udpbatch

// raiseBuffers 在非 Linux 平台什么也不做：没有 SO_RCVBUFFORCE，也不报告实际大小。
func raiseBuffers(any, int) (rcv, snd int) { return 0, 0 }
