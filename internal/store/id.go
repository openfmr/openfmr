package store

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"time"
)

// newID returns a version 7 UUID. It starts with the time, which keeps
// new rows close together in the index, and the rest is random.
func newID() string {
	var b [16]byte
	rand.Read(b[:])
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(time.Now().UnixMilli()))
	copy(b[:6], ms[2:])
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
