package inform

import (
	"bytes"
	"net"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	key, _ := ParseKey(DefaultAuthKey)
	mac, _ := net.ParseMAC("94:2a:6f:00:00:01")
	payload := []byte(`{"_type":"noop","interval":10}`)
	for _, flags := range []uint16{
		0,
		FlagEncrypted,
		FlagEncrypted | FlagZlibCompressed,
		FlagEncrypted | FlagSnappy,
		FlagEncrypted | FlagAESGCM,
		FlagEncrypted | FlagAESGCM | FlagSnappy,
		FlagEncrypted | FlagAESGCM | FlagZlibCompressed,
	} {
		wire, err := Encode(&Packet{MAC: mac, Flags: flags, Payload: payload}, key)
		if err != nil {
			t.Fatalf("flags %#x: encode: %v", flags, err)
		}
		p, err := Decode(wire, key)
		if err != nil {
			t.Fatalf("flags %#x: decode: %v", flags, err)
		}
		if !bytes.Equal(p.Payload, payload) || p.MAC.String() != mac.String() || p.Flags != flags {
			t.Fatalf("flags %#x: round trip mismatch: %+v", flags, p)
		}
	}
}

func TestWrongKeyGCM(t *testing.T) {
	key, _ := ParseKey(DefaultAuthKey)
	other, _ := ParseKey("00112233445566778899aabbccddeeff")
	mac, _ := net.ParseMAC("94:2a:6f:00:00:01")
	wire, _ := Encode(&Packet{MAC: mac, Flags: FlagEncrypted | FlagAESGCM, Payload: []byte("{}")}, key)
	if _, err := Decode(wire, other); err == nil {
		t.Fatal("expected failure with wrong key")
	}
}

func TestTamperedHeaderGCM(t *testing.T) {
	key, _ := ParseKey(DefaultAuthKey)
	mac, _ := net.ParseMAC("94:2a:6f:00:00:01")
	wire, _ := Encode(&Packet{MAC: mac, Flags: FlagEncrypted | FlagAESGCM, Payload: []byte("{}")}, key)
	wire[13] ^= 1 // flip a MAC bit: header is AAD, so this must fail
	if _, err := Decode(wire, key); err == nil {
		t.Fatal("expected AAD failure")
	}
}
