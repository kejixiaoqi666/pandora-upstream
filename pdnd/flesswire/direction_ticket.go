package flesswire

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"time"

	"golang.org/x/crypto/hkdf"
)

const (
	DirectionUp             byte = 1
	DirectionDown           byte = 2
	directionTicketSize          = 114
	directionTicketBodySize      = directionTicketSize - sha256.Size
)

var errDirectionTicket = errors.New("fless 方向认证失败")

// DirectionClaims 绑定逻辑会话及某一条路径，不把持有随机会话ID视为已认证。
// 验证MAC之后，owner仍须原子消费Nonce、检查方向与代次，不能重复接受同一票据。
type DirectionClaims struct {
	Direction  byte
	Scope      [16]byte
	UserID     int64
	SessionID  [16]byte
	Generation uint64
	IssuedAt   int64
	ExpiresAt  int64
	Nonce      [16]byte
}

func newDirectionID() ([16]byte, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil || id == [16]byte{} {
		return [16]byte{}, errDirectionTicket
	}
	return id, nil
}

func validDirectionClaims(c DirectionClaims, now time.Time) bool {
	second := now.Unix()
	return (c.Direction == DirectionUp || c.Direction == DirectionDown) &&
		c.Scope != [16]byte{} && c.SessionID != [16]byte{} && c.Nonce != [16]byte{} &&
		c.UserID > 0 && c.Generation > 0 && (c.Direction != DirectionUp || c.Generation == 1) &&
		c.IssuedAt > 0 && c.ExpiresAt > c.IssuedAt && c.ExpiresAt-c.IssuedAt <= 30 &&
		c.IssuedAt <= second+5 && c.ExpiresAt > second
}

func directionMAC(password string, direction byte, scope [16]byte, body []byte) ([]byte, error) {
	if password == "" {
		return nil, errDirectionTicket
	}
	info := append([]byte("pandora/fless/direction-key/v1\x00"), direction)
	var key [32]byte
	if _, err := io.ReadFull(hkdf.New(sha256.New, []byte(password), scope[:], info), key[:]); err != nil {
		return nil, errDirectionTicket
	}
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write(body)
	return mac.Sum(nil), nil
}

func encodeDirectionTicket(password string, c DirectionClaims, now time.Time) ([]byte, error) {
	if !validDirectionClaims(c, now) {
		return nil, errDirectionTicket
	}
	wire := make([]byte, directionTicketSize)
	wire[0], wire[1] = 1, c.Direction
	copy(wire[2:18], c.Scope[:])
	binary.BigEndian.PutUint64(wire[18:26], uint64(c.UserID))
	copy(wire[26:42], c.SessionID[:])
	binary.BigEndian.PutUint64(wire[42:50], c.Generation)
	binary.BigEndian.PutUint64(wire[50:58], uint64(c.IssuedAt))
	binary.BigEndian.PutUint64(wire[58:66], uint64(c.ExpiresAt))
	copy(wire[66:82], c.Nonce[:])
	mac, err := directionMAC(password, c.Direction, c.Scope, wire[:directionTicketBodySize])
	if err != nil {
		return nil, err
	}
	copy(wire[directionTicketBodySize:], mac)
	return wire, nil
}

func decodeDirectionTicket(wire []byte) (DirectionClaims, error) {
	var c DirectionClaims
	if len(wire) != directionTicketSize || wire[0] != 1 {
		return c, errDirectionTicket
	}
	userID := binary.BigEndian.Uint64(wire[18:26])
	issued, expires := binary.BigEndian.Uint64(wire[50:58]), binary.BigEndian.Uint64(wire[58:66])
	if userID > math.MaxInt64 || issued > math.MaxInt64 || expires > math.MaxInt64 {
		return c, errDirectionTicket
	}
	c.Direction, c.UserID = wire[1], int64(userID)
	copy(c.Scope[:], wire[2:18])
	copy(c.SessionID[:], wire[26:42])
	c.Generation = binary.BigEndian.Uint64(wire[42:50])
	c.IssuedAt, c.ExpiresAt = int64(issued), int64(expires)
	copy(c.Nonce[:], wire[66:82])
	return c, nil
}

func verifyDirectionTicket(wire []byte, password string, scope [16]byte, now time.Time) (DirectionClaims, error) {
	c, err := decodeDirectionTicket(wire)
	if err != nil || c.Scope != scope || !validDirectionClaims(c, now) {
		return DirectionClaims{}, errDirectionTicket
	}
	mac, err := directionMAC(password, c.Direction, c.Scope, wire[:directionTicketBodySize])
	if err != nil || !hmac.Equal(mac, wire[directionTicketBodySize:]) {
		return DirectionClaims{}, errDirectionTicket
	}
	return c, nil
}
