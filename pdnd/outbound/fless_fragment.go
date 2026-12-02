package outbound

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
)

// 只分写首个TLS ClientHello；不改变记录内容，不承诺对应线上TCP分段。
func flessHandshakeConn(conn net.Conn, enabled bool) net.Conn {
	if !enabled {
		return conn
	}
	return &flessFragmentConn{Conn: conn, first: true}
}

type flessFragmentConn struct {
	net.Conn
	mu    sync.Mutex
	first bool
}

func (c *flessFragmentConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.first {
		return c.Conn.Write(b)
	}
	// 此包装仅交给REALITY客户端握手，首写必须包含完整ClientHello记录。
	if len(b) <= 64 || b[0] != 22 || b[1] != 3 || (b[2] != 1 && b[2] != 3) || b[5] != 1 || int(binary.BigEndian.Uint16(b[3:5]))+5 != len(b) {
		return 0, errFlessConnect
	}
	c.first = false
	n, err := c.Conn.Write(b[:64])
	if err != nil {
		return n, err
	}
	if n != 64 {
		return n, io.ErrShortWrite
	}
	m, err := c.Conn.Write(b[64:])
	if err == nil && m != len(b)-64 {
		err = io.ErrShortWrite
	}
	return n + m, err
}

func validateFlessFragmentJSON(wire []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &fields); err != nil {
		return err
	}
	if value, exists := fields["fragment"]; exists {
		value = bytes.TrimSpace(value)
		if !bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false")) {
			return errors.New("fless fragment必须为布尔值")
		}
	}
	if down, exists := fields["downlink"]; exists && !bytes.Equal(bytes.TrimSpace(down), []byte("null")) {
		// 下行对象中的其它字段仍由FlessEndpoint严格解码，不接受递归端点。
		var endpoint map[string]json.RawMessage
		if err := json.Unmarshal(down, &endpoint); err != nil {
			return err
		}
		if value, exists := endpoint["fragment"]; exists {
			value = bytes.TrimSpace(value)
			if !bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false")) {
				return errors.New("fless下行fragment必须为布尔值")
			}
		}
	}
	return nil
}
