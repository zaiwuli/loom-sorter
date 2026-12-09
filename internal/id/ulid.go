package id

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	ulidMu   sync.Mutex
	lastMS   uint64
	lastRand [10]byte
)

// NewULID generates a monotonically ordered Crockford Base32 ULID (26 chars).
func NewULID() string {
	return NewULIDAt(time.Now().UTC())
}

// NewULIDAt generates a ULID using the provided timestamp.
func NewULIDAt(t time.Time) string {
	ulidMu.Lock()
	defer ulidMu.Unlock()

	ms := uint64(t.UTC().UnixMilli())
	var rnd [10]byte
	if ms == lastMS {
		rnd = lastRand
		for i := len(rnd) - 1; i >= 0; i-- {
			rnd[i]++
			if rnd[i] != 0 {
				break
			}
		}
	} else {
		_, _ = rand.Read(rnd[:])
		lastMS = ms
	}
	lastRand = rnd

	var out [26]byte
	// 48-bit timestamp -> 10 chars
	out[0] = crockford[(ms>>45)&31]
	out[1] = crockford[(ms>>40)&31]
	out[2] = crockford[(ms>>35)&31]
	out[3] = crockford[(ms>>30)&31]
	out[4] = crockford[(ms>>25)&31]
	out[5] = crockford[(ms>>20)&31]
	out[6] = crockford[(ms>>15)&31]
	out[7] = crockford[(ms>>10)&31]
	out[8] = crockford[(ms>>5)&31]
	out[9] = crockford[ms&31]

	// 80-bit randomness -> 16 chars
	out[10] = crockford[(rnd[0]>>3)&31]
	out[11] = crockford[((rnd[0]<<2)|(rnd[1]>>6))&31]
	out[12] = crockford[(rnd[1]>>1)&31]
	out[13] = crockford[((rnd[1]<<4)|(rnd[2]>>4))&31]
	out[14] = crockford[((rnd[2]<<1)|(rnd[3]>>7))&31]
	out[15] = crockford[(rnd[3]>>2)&31]
	out[16] = crockford[((rnd[3]<<3)|(rnd[4]>>5))&31]
	out[17] = crockford[rnd[4]&31]
	out[18] = crockford[(rnd[5]>>3)&31]
	out[19] = crockford[((rnd[5]<<2)|(rnd[6]>>6))&31]
	out[20] = crockford[(rnd[6]>>1)&31]
	out[21] = crockford[((rnd[6]<<4)|(rnd[7]>>4))&31]
	out[22] = crockford[((rnd[7]<<1)|(rnd[8]>>7))&31]
	out[23] = crockford[(rnd[8]>>2)&31]
	out[24] = crockford[((rnd[8]<<3)|(rnd[9]>>5))&31]
	out[25] = crockford[rnd[9]&31]
	return string(out[:])
}

// NowUTC returns the current time formatted in UTC RFC 3339 millisecond precision.
func NowUTC() string {
	return FormatUTC(time.Now().UTC())
}

// FormatUTC formats a time as UTC RFC 3339 millisecond precision.
func FormatUTC(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// SHA256Hex returns the lowercase hex SHA-256 digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
