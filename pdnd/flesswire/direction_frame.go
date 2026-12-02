package flesswire

import (
	"encoding/binary"
	"io"
	"math"

	"github.com/aegispanel/nodeagent/internal/streamframe"
)

const (
	directionData       byte = 1
	directionACK        byte = 2
	directionFIN        byte = 3
	directionFINACK     byte = 4
	directionPayloadMax      = 16384
)

type directionFrame struct {
	kind    byte
	offset  uint64
	payload []byte
}

func (f directionFrame) valid() bool {
	switch f.kind {
	case directionData:
		return len(f.payload) > 0 && len(f.payload) <= directionPayloadMax && f.offset <= math.MaxUint64-uint64(len(f.payload))
	case directionACK, directionFIN, directionFINACK:
		return len(f.payload) == 0
	default:
		return false
	}
}

func writeDirectionFrame(w io.Writer, f directionFrame) error {
	if !f.valid() {
		return errDirectionTicket
	}
	var header [11]byte
	header[0] = f.kind
	binary.BigEndian.PutUint64(header[1:9], f.offset)
	binary.BigEndian.PutUint16(header[9:], uint16(len(f.payload)))
	if err := streamframe.WriteAll(w, header[:]); err != nil {
		return err
	}
	return streamframe.WriteAll(w, f.payload)
}

func readDirectionFrame(r io.Reader) (directionFrame, error) {
	var f directionFrame
	var header [11]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return f, err
	}
	f.kind, f.offset = header[0], binary.BigEndian.Uint64(header[1:9])
	size := int(binary.BigEndian.Uint16(header[9:]))
	if size > directionPayloadMax || (f.kind != directionData && size != 0) || (f.kind == directionData && size == 0) {
		return directionFrame{}, errDirectionTicket
	}
	// 验证帧头之后才分配；未知kind不能用来分配任意负载。
	if f.kind != directionData && f.kind != directionACK && f.kind != directionFIN && f.kind != directionFINACK {
		return directionFrame{}, errDirectionTicket
	}
	if size > 0 {
		if f.offset > math.MaxUint64-uint64(size) {
			return directionFrame{}, errDirectionTicket
		}
		f.payload = make([]byte, size)
		if _, err := io.ReadFull(r, f.payload); err != nil {
			return directionFrame{}, err
		}
	}
	return f, nil
}
