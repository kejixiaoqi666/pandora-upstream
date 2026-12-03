package httpstream

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestDecodeGunHunk(t *testing.T) {
	multi := append(encodeGunHunk([]byte("ab")), encodeGunHunk([]byte("cde"))...)
	cases := []struct {
		name    string
		message []byte
		want    []byte
		wantErr bool
	}{
		{"single", encodeGunHunk([]byte("hello")), []byte("hello"), false},
		{"empty message", nil, nil, false},
		{"empty hunk", encodeGunHunk(nil), []byte{}, false},
		{"multi hunk", multi, []byte("abcde"), false},
		{"large", encodeGunHunk(bytes.Repeat([]byte{7}, 300)), bytes.Repeat([]byte{7}, 300), false},
		{"raw payload is rejected", []byte{0x00, 0x01, 0x02}, nil, true},
		{"truncated", []byte{GunHunkTag, 0x05, 'a'}, nil, true},
		{"bad varint", []byte{GunHunkTag, 0xff}, nil, true},
	}
	for _, c := range cases {
		got, err := DecodeGunHunk(c.message)
		if (err != nil) != c.wantErr {
			t.Fatalf("%s: err=%v wantErr=%v", c.name, err, c.wantErr)
		}
		if !c.wantErr && !bytes.Equal(got, c.want) {
			t.Fatalf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// encodeGunHunk 按 gun 传输把数据包成一条 Hunk（客户端视角，测试用）。
func encodeGunHunk(payload []byte) []byte {
	var header [1 + binary.MaxVarintLen64]byte
	header[0] = GunHunkTag
	n := 1 + binary.PutUvarint(header[1:], uint64(len(payload)))
	return append(header[:n:n], payload...)
}
