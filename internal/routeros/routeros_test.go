package routeros

import (
	"bufio"
	"context"
	"net"
	"testing"
	"time"
)

// fakeRouter answers /login and the lease print like RouterOS 7 does.
func fakeRouter(t *testing.T, ln net.Listener, wantPass string) {
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	c := &Client{conn: conn, r: bufio.NewReader(conn)}
	for {
		s, err := c.read()
		if err != nil {
			return
		}
		switch s[0] {
		case "/login":
			if len(s) < 3 || s[2] != "=password="+wantPass {
				c.write([]string{"!trap", "=message=invalid user name or password (6)"})
				c.write([]string{"!done"})
				continue
			}
			c.write([]string{"!done"})
		case "/ip/dhcp-server/lease/print":
			c.write([]string{"!re", "=.id=*1", "=mac-address=AA:BB:CC:DD:EE:01", "=address=192.168.1.50", "=host-name=printer",
				"=comment=Office printer (static)", "=status=bound", "=dynamic=false", "=disabled=false"})
			long := make([]byte, 300) // exercises the two-byte length prefix
			for i := range long {
				long[i] = 'x'
			}
			c.write([]string{"!re", "=mac-address=aa:bb:cc:dd:ee:02", "=address=192.168.1.51", "=active-address=192.168.1.77",
				"=comment=" + string(long), "=status=bound", "=dynamic=true"})
			c.write([]string{"!done"})
		default:
			c.write([]string{"!trap", "=message=no such command"})
			c.write([]string{"!done"})
		}
	}
}

func TestLeases(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go fakeRouter(t, ln, "s3cret")
	ls, err := FetchLeases(context.Background(), Config{Addr: ln.Addr().String(), User: "ap-coordinator-lite", Password: "s3cret", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) != 2 || ls[0].MAC != "aa:bb:cc:dd:ee:01" || ls[0].Comment != "Office printer (static)" || ls[0].Dynamic ||
		ls[1].Address != "192.168.1.77" || len(ls[1].Comment) != 300 || !ls[1].Dynamic {
		t.Fatalf("got %+v", ls)
	}
}

func TestBadPassword(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go fakeRouter(t, ln, "right")
	_, err := FetchLeases(context.Background(), Config{Addr: ln.Addr().String(), User: "u", Password: "wrong", Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("expected a login error")
	}
}

func TestLengthEncoding(t *testing.T) {
	for _, n := range []int{0, 1, 0x7f, 0x80, 0x3fff, 0x4000, 0x1fffff, 0x200000, 0xfffffff, 0x10000000} {
		b := encodeLen(n)
		got, err := readLen(bufio.NewReader(&byteReader{b: b}))
		if err != nil || got != n {
			t.Fatalf("%d: got %d %v (bytes %x)", n, got, err, b)
		}
	}
}

type byteReader struct{ b []byte }

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, net.ErrClosed
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}
