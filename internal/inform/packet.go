// Package inform implements the UniFi device "inform" wire format: the
// binary envelope that APs POST to http://<controller>:8080/inform and that
// the controller answers with.
//
// Layout (all integers big-endian), 40-byte header followed by the payload:
//
//	0   4  magic "TNBU"
//	4   4  packet version (0)
//	8   6  device MAC
//	14  2  flags (see Flag*)
//	16  16 IV / nonce
//	32  4  payload version (1)
//	36  4  payload length
//	40  n  payload
//
// The payload is JSON, optionally compressed (zlib or snappy) and then
// encrypted with the device's 16-byte authkey: AES-128-CBC with PKCS#7
// padding, or AES-128-GCM with a 16-byte nonce, a 16-byte tag appended to
// the ciphertext and the whole 40-byte header as additional authenticated
// data. See docs/protocol.md.
package inform

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/golang/snappy"
)

const (
	Magic         = "TNBU"
	HeaderLen     = 40
	PacketVersion = 0
	DataVersion   = 1

	FlagEncrypted      uint16 = 0x01
	FlagZlibCompressed uint16 = 0x02
	FlagSnappy         uint16 = 0x04
	FlagAESGCM         uint16 = 0x08

	// DefaultAuthKey is the well-known key an unadopted (factory default)
	// device uses until the controller hands it its own key during adoption.
	DefaultAuthKey = "ba86f2bbe107c7c57eb5f2690775c712"

	// maxPayload guards against absurd lengths in a hostile/corrupt header.
	maxPayload = 16 << 20
)

// Packet is a decoded inform envelope.
type Packet struct {
	PacketVersion uint32
	MAC           net.HardwareAddr
	Flags         uint16
	IV            []byte
	DataVersion   uint32
	Payload       []byte // plaintext, uncompressed JSON
}

func (p *Packet) Encrypted() bool { return p.Flags&FlagEncrypted != 0 }
func (p *Packet) GCM() bool       { return p.Flags&FlagAESGCM != 0 }

// Header is the parsed 40-byte header plus the raw (still encrypted and
// compressed) body, so callers can look up the key by MAC before decrypting.
type Header struct {
	Raw           []byte // the 40 header bytes, needed as GCM AAD
	PacketVersion uint32
	MAC           net.HardwareAddr
	Flags         uint16
	IV            []byte
	DataVersion   uint32
	Body          []byte
}

var (
	ErrBadMagic   = errors.New("inform: bad magic")
	ErrShort      = errors.New("inform: packet too short")
	ErrBadPadding = errors.New("inform: bad CBC padding (wrong key?)")
)

// ParseHeader splits a raw inform body into header fields and payload
// without decrypting it.
func ParseHeader(b []byte) (*Header, error) {
	if len(b) < HeaderLen {
		return nil, ErrShort
	}
	if string(b[0:4]) != Magic {
		return nil, ErrBadMagic
	}
	h := &Header{
		Raw:           append([]byte(nil), b[:HeaderLen]...),
		PacketVersion: binary.BigEndian.Uint32(b[4:8]),
		MAC:           net.HardwareAddr(append([]byte(nil), b[8:14]...)),
		Flags:         binary.BigEndian.Uint16(b[14:16]),
		IV:            append([]byte(nil), b[16:32]...),
		DataVersion:   binary.BigEndian.Uint32(b[32:36]),
	}
	n := binary.BigEndian.Uint32(b[36:40])
	if n > maxPayload || int(n) > len(b)-HeaderLen {
		return nil, fmt.Errorf("%w: header says %d payload bytes, have %d", ErrShort, n, len(b)-HeaderLen)
	}
	h.Body = b[HeaderLen : HeaderLen+int(n)]
	return h, nil
}

// ParseKey decodes a 32-hex-digit authkey (either case).
func ParseKey(hexKey string) ([]byte, error) {
	k, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("inform: authkey: %w", err)
	}
	if len(k) != 16 {
		return nil, fmt.Errorf("inform: authkey must be 16 bytes, got %d", len(k))
	}
	return k, nil
}

// Decrypt decrypts and decompresses the header's body with key.
func (h *Header) Decrypt(key []byte) (*Packet, error) {
	p := &Packet{
		PacketVersion: h.PacketVersion,
		MAC:           h.MAC,
		Flags:         h.Flags,
		IV:            h.IV,
		DataVersion:   h.DataVersion,
	}
	data := h.Body
	if h.Flags&FlagEncrypted != 0 {
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		if h.Flags&FlagAESGCM != 0 {
			gcm, err := cipher.NewGCMWithNonceSize(block, len(h.IV))
			if err != nil {
				return nil, err
			}
			data, err = gcm.Open(nil, h.IV, data, h.Raw)
			if err != nil {
				return nil, fmt.Errorf("inform: GCM open (wrong key?): %w", err)
			}
		} else {
			if len(data) == 0 || len(data)%aes.BlockSize != 0 {
				return nil, fmt.Errorf("inform: CBC body length %d not a block multiple", len(data))
			}
			out := make([]byte, len(data))
			cipher.NewCBCDecrypter(block, h.IV).CryptBlocks(out, data)
			if data, err = unpad(out); err != nil {
				return nil, err
			}
		}
	}
	var err error
	switch {
	case h.Flags&FlagZlibCompressed != 0:
		r, zerr := zlib.NewReader(bytes.NewReader(data))
		if zerr != nil {
			return nil, fmt.Errorf("inform: zlib: %w", zerr)
		}
		data, err = io.ReadAll(io.LimitReader(r, maxPayload))
		r.Close()
	case h.Flags&FlagSnappy != 0:
		data, err = snappy.Decode(nil, data)
	}
	if err != nil {
		return nil, fmt.Errorf("inform: decompress: %w", err)
	}
	p.Payload = data
	return p, nil
}

// Decode is ParseHeader followed by Decrypt.
func Decode(b []byte, key []byte) (*Packet, error) {
	h, err := ParseHeader(b)
	if err != nil {
		return nil, err
	}
	return h.Decrypt(key)
}

// Encode builds a wire packet. flags selects encryption/compression; a fresh
// random IV is generated when p.IV is nil.
func Encode(p *Packet, key []byte) ([]byte, error) {
	iv := p.IV
	if iv == nil {
		iv = make([]byte, 16)
		if _, err := rand.Read(iv); err != nil {
			return nil, err
		}
	}
	if len(iv) != 16 {
		return nil, fmt.Errorf("inform: IV must be 16 bytes")
	}
	if len(p.MAC) != 6 {
		return nil, fmt.Errorf("inform: MAC must be 6 bytes")
	}
	data := p.Payload
	switch {
	case p.Flags&FlagZlibCompressed != 0:
		var buf bytes.Buffer
		w := zlib.NewWriter(&buf)
		w.Write(data)
		w.Close()
		data = buf.Bytes()
	case p.Flags&FlagSnappy != 0:
		data = snappy.Encode(nil, data)
	}

	hdr := make([]byte, HeaderLen)
	copy(hdr[0:4], Magic)
	binary.BigEndian.PutUint32(hdr[4:8], p.PacketVersion)
	copy(hdr[8:14], p.MAC)
	binary.BigEndian.PutUint16(hdr[14:16], p.Flags)
	copy(hdr[16:32], iv)
	dv := p.DataVersion
	if dv == 0 {
		dv = DataVersion
	}
	binary.BigEndian.PutUint32(hdr[32:36], dv)

	if p.Flags&FlagEncrypted != 0 {
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		if p.Flags&FlagAESGCM != 0 {
			gcm, err := cipher.NewGCMWithNonceSize(block, 16)
			if err != nil {
				return nil, err
			}
			// The length field covers ciphertext+tag and is part of the AAD,
			// so it must be set before sealing.
			binary.BigEndian.PutUint32(hdr[36:40], uint32(len(data)+gcm.Overhead()))
			data = gcm.Seal(nil, iv, data, hdr)
		} else {
			padded := pad(data)
			out := make([]byte, len(padded))
			cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
			data = out
		}
	}
	binary.BigEndian.PutUint32(hdr[36:40], uint32(len(data)))
	return append(hdr, data...), nil
}

func pad(b []byte) []byte {
	n := aes.BlockSize - len(b)%aes.BlockSize
	out := make([]byte, len(b)+n)
	copy(out, b)
	for i := len(b); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func unpad(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, ErrBadPadding
	}
	n := int(b[len(b)-1])
	if n == 0 || n > aes.BlockSize || n > len(b) {
		return nil, ErrBadPadding
	}
	for _, c := range b[len(b)-n:] {
		if int(c) != n {
			return nil, ErrBadPadding
		}
	}
	return b[:len(b)-n], nil
}
