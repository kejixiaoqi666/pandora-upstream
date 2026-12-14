//go:build !linux

package handoff

import (
	"errors"
	"net"
	"os"
)

type Transfer struct {
	Files    []*os.File
	Manifest string
}

var unsupported = errors.New("handoff: 只有 Linux 支持监听继承")

func Listen(network, address string) (net.Listener, error) { return net.Listen(network, address) }
func ListenPacket(network, address string) (net.PacketConn, error) {
	return net.ListenPacket(network, address)
}
func Export() (*Transfer, error)            { return nil, unsupported }
func Import(string) error                   { return unsupported }
func Ready() error                          { return nil }
func Activate() error                       { return nil }
func (*Transfer) Commit(func() error) error { return unsupported }
func (*Transfer) Abort()                    {}
func (*Transfer) Finish() error             { return unsupported }
