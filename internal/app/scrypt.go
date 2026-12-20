package app

import (
	"encoding/binary"
	"errors"
	"math/bits"
)

// scryptKey derives a key of length keyLen using RFC 7914 scrypt.
func scryptKey(password, salt []byte, costN, r, p, keyLen int) ([]byte, error) {
	if costN <= 1 || costN&(costN-1) != 0 {
		return nil, errors.New("scrypt: N must be > 1 and a power of 2")
	}
	if r <= 0 || p <= 0 {
		return nil, errors.New("scrypt: r and p must be > 0")
	}
	b := pbkdf2SHA256(password, salt, 1, p*128*r)
	xy := make([]uint32, 64*r)
	v := make([]uint32, 32*costN*r)
	for i := 0; i < p; i++ {
		smix(b[i*128*r:], r, costN, v, xy)
	}
	return pbkdf2SHA256(password, b, 1, keyLen), nil
}

func smix(b []byte, r, costN int, v, xy []uint32) {
	x := xy[:32*r]
	y := xy[32*r:]
	for i := range x {
		x[i] = binary.LittleEndian.Uint32(b[i*4:])
	}
	for i := 0; i < costN; i++ {
		copy(v[i*32*r:], x)
		blockMix(x, y, r)
	}
	var tmp [16]uint32
	for i := 0; i < costN; i++ {
		j := int(x[32*r-16]) & (costN - 1)
		for k := range x {
			x[k] ^= v[j*32*r+k]
		}
		blockMix(x, y, r)
		_ = tmp
	}
	for i := range x {
		binary.LittleEndian.PutUint32(b[i*4:], x[i])
	}
}

func blockMix(in, out []uint32, r int) {
	var tmp [16]uint32
	copy(tmp[:], in[(2*r-1)*16:])
	for i := 0; i < 2*r; i += 2 {
		salsaXOR(&tmp, in[i*16:], out[i*8:])
		salsaXOR(&tmp, in[(i+1)*16:], out[(i/2+r)*16:])
	}
	copy(in, out)
}

func salsaXOR(tmp *[16]uint32, in, out []uint32) {
	var x [16]uint32
	for i := 0; i < 16; i++ {
		tmp[i] ^= in[i]
		x[i] = tmp[i]
	}
	for i := 0; i < 8; i += 2 {
		x[4] ^= bits.RotateLeft32(x[0]+x[12], 7)
		x[8] ^= bits.RotateLeft32(x[4]+x[0], 9)
		x[12] ^= bits.RotateLeft32(x[8]+x[4], 13)
		x[0] ^= bits.RotateLeft32(x[12]+x[8], 18)

		x[9] ^= bits.RotateLeft32(x[5]+x[1], 7)
		x[13] ^= bits.RotateLeft32(x[9]+x[5], 9)
		x[1] ^= bits.RotateLeft32(x[13]+x[9], 13)
		x[5] ^= bits.RotateLeft32(x[1]+x[13], 18)

		x[14] ^= bits.RotateLeft32(x[10]+x[6], 7)
		x[2] ^= bits.RotateLeft32(x[14]+x[10], 9)
		x[6] ^= bits.RotateLeft32(x[2]+x[14], 13)
		x[10] ^= bits.RotateLeft32(x[6]+x[2], 18)

		x[3] ^= bits.RotateLeft32(x[15]+x[11], 7)
		x[7] ^= bits.RotateLeft32(x[3]+x[15], 9)
		x[11] ^= bits.RotateLeft32(x[7]+x[3], 13)
		x[15] ^= bits.RotateLeft32(x[11]+x[7], 18)

		x[1] ^= bits.RotateLeft32(x[0]+x[3], 7)
		x[2] ^= bits.RotateLeft32(x[1]+x[0], 9)
		x[3] ^= bits.RotateLeft32(x[2]+x[1], 13)
		x[0] ^= bits.RotateLeft32(x[3]+x[2], 18)

		x[6] ^= bits.RotateLeft32(x[5]+x[4], 7)
		x[7] ^= bits.RotateLeft32(x[6]+x[5], 9)
		x[4] ^= bits.RotateLeft32(x[7]+x[6], 13)
		x[5] ^= bits.RotateLeft32(x[4]+x[7], 18)

		x[11] ^= bits.RotateLeft32(x[10]+x[9], 7)
		x[8] ^= bits.RotateLeft32(x[11]+x[10], 9)
		x[9] ^= bits.RotateLeft32(x[8]+x[11], 13)
		x[10] ^= bits.RotateLeft32(x[9]+x[8], 18)

		x[12] ^= bits.RotateLeft32(x[15]+x[14], 7)
		x[13] ^= bits.RotateLeft32(x[12]+x[15], 9)
		x[14] ^= bits.RotateLeft32(x[13]+x[12], 13)
		x[15] ^= bits.RotateLeft32(x[14]+x[13], 18)
	}
	for i := 0; i < 16; i++ {
		tmp[i] += x[i]
		out[i] = tmp[i]
	}
}
