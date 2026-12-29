package srt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/subtle"
	"errors"
)

// The sender chooses the key of the stream and sends it encrypted ("wrapped")
// with a key that both sides make from the passphrase.

var errSecret = errors.New("wrong passphrase")

// MinPassphrase and MaxPassphrase are the limits that all programs share.
const (
	MinPassphrase = 10
	MaxPassphrase = 79
)

type keys struct {
	salt [16]byte
	even cipher.Block
	odd  cipher.Block
}

// readKeys opens a key message.
func readKeys(b []byte, passphrase string) (*keys, error) {
	if len(b) < 16+16+8+16 || be.Uint32(b)&^3 != 0x12<<24|0x2029<<8 {
		return nil, errPacket
	}
	which, slen, klen := int(b[3]&3), int(b[14])*4, int(b[15])*4
	if b[8] != 2 || b[9] != 0 || slen != 16 || klen != 16 && klen != 24 && klen != 32 || which == 0 { // AES in counter mode
		return nil, errPacket
	}
	n := klen
	if which == 3 {
		n *= 2
	}
	if len(b) < 32+8+n {
		return nil, errPacket
	}
	k := &keys{salt: [16]byte(b[16:32])}
	kek, err := pbkdf2.Key(sha1.New, passphrase, k.salt[8:], 2048, klen)
	if err != nil {
		return nil, err
	}
	raw, err := unwrap(kek, b[32:40+n])
	if err != nil {
		return nil, err
	}
	if which&1 != 0 {
		if k.even, err = aes.NewCipher(raw[:klen]); err != nil {
			return nil, err
		}
		raw = raw[klen:]
	}
	if which&2 != 0 {
		if k.odd, err = aes.NewCipher(raw[:klen]); err != nil {
			return nil, err
		}
	}
	return k, nil
}

// unwrap is the key unwrapping of RFC 3394.
func unwrap(kek, b []byte) ([]byte, error) {
	c, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	n := len(b)/8 - 1
	var x [16]byte
	copy(x[:8], b)
	r := append([]byte{}, b[8:]...)
	for j := 5; j >= 0; j-- {
		for i := n; i >= 1; i-- {
			be.PutUint64(x[:], be.Uint64(x[:])^uint64(n*j+i))
			copy(x[8:], r[8*i-8:8*i])
			c.Decrypt(x[:], x[:])
			copy(r[8*i-8:], x[8:])
		}
	}
	if subtle.ConstantTimeCompare(x[:8], []byte{0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6}) != 1 {
		return nil, errSecret
	}
	return r, nil
}

// decrypt changes the payload of a packet in place; which is 1 for the even
// and 2 for the odd key.
func (k *keys) decrypt(b []byte, which int, seq uint32) bool {
	c := k.even
	if which == 2 {
		c = k.odd
	}
	if c == nil || which == 3 {
		return false
	}
	var iv [16]byte
	copy(iv[:14], k.salt[:14])
	be.PutUint32(iv[10:], be.Uint32(iv[10:])^seq)
	cipher.NewCTR(c, iv[:]).XORKeyStream(b, b)
	return true
}
