// Package routeros is a minimal, read-only client for the MikroTik RouterOS
// API (TCP 8728, or 8729 with TLS). ap-coordinator-lite uses it to mirror the main
// router's DHCP leases (comments and host names) every few minutes.
//
// Protocol: https://help.mikrotik.com/docs/display/ROS/API — sentences of
// length-prefixed words, terminated by an empty word. Login is the
// post-6.43 plain form (/login =name= =password=), with a fallback to the
// old MD5 challenge.
//
// Never written to the router: the only commands sent are /login and
// /ip/dhcp-server/lease/print. The router login should be a dedicated user
// in a group with only the read and api policies (docs/router.md).
package routeros

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

type Client struct {
	conn net.Conn
	r    *bufio.Reader
}

type Config struct {
	Addr     string // host:port
	User     string
	Password string
	TLS      bool
	Insecure bool // skip certificate verification (RouterOS self-signed)
	Timeout  time.Duration
}

func Dial(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	d := &net.Dialer{Timeout: cfg.Timeout}
	var conn net.Conn
	var err error
	if cfg.TLS {
		conn, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{InsecureSkipVerify: cfg.Insecure, MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", cfg.Addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", cfg.Addr)
	}
	if err != nil {
		return nil, err
	}
	conn.SetDeadline(time.Now().Add(cfg.Timeout))
	c := &Client{conn: conn, r: bufio.NewReader(conn)}
	if err := c.login(cfg.User, cfg.Password); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) SetDeadline(t time.Time) { c.conn.SetDeadline(t) }

func (c *Client) login(user, pass string) error {
	reply, err := c.Run("/login", "=name="+user, "=password="+pass)
	if err != nil {
		return fmt.Errorf("routeros: login: %w", err)
	}
	// Pre-6.43 routers answer with a challenge instead of logging in.
	if len(reply) == 1 && reply[0]["ret"] != "" {
		ch, err := hex.DecodeString(reply[0]["ret"])
		if err != nil {
			return fmt.Errorf("routeros: login challenge: %w", err)
		}
		h := md5.New()
		h.Write([]byte{0})
		h.Write([]byte(pass))
		h.Write(ch)
		if _, err := c.Run("/login", "=name="+user, "=response=00"+hex.EncodeToString(h.Sum(nil))); err != nil {
			return fmt.Errorf("routeros: login: %w", err)
		}
	}
	return nil
}

// Error is a !trap or !fatal reply.
type Error struct{ Category, Message string }

func (e *Error) Error() string { return "routeros: " + e.Message }

// Run sends one command and collects its !re replies (and the attributes of
// !done, as a last element, when it has any).
func (c *Client) Run(words ...string) ([]map[string]string, error) {
	if err := c.write(words); err != nil {
		return nil, err
	}
	var out []map[string]string
	var trap *Error
	for {
		s, err := c.read()
		if err != nil {
			return nil, err
		}
		if len(s) == 0 {
			continue
		}
		attrs := map[string]string{}
		for _, w := range s[1:] {
			if k, v, ok := strings.Cut(strings.TrimPrefix(w, "="), "="); ok && strings.HasPrefix(w, "=") {
				attrs[k] = v
			}
		}
		switch s[0] {
		case "!re":
			out = append(out, attrs)
		case "!trap":
			trap = &Error{Category: attrs["category"], Message: attrs["message"]}
		case "!fatal":
			msg := strings.Join(s[1:], " ")
			return nil, &Error{Message: "fatal: " + msg}
		case "!done":
			if trap != nil {
				return nil, trap
			}
			if len(attrs) > 0 {
				out = append(out, attrs)
			}
			return out, nil
		}
	}
}

func encodeLen(n int) []byte {
	switch {
	case n < 0x80:
		return []byte{byte(n)}
	case n < 0x4000:
		return []byte{byte(n>>8) | 0x80, byte(n)}
	case n < 0x200000:
		return []byte{byte(n>>16) | 0xC0, byte(n >> 8), byte(n)}
	case n < 0x10000000:
		return []byte{byte(n>>24) | 0xE0, byte(n >> 16), byte(n >> 8), byte(n)}
	}
	return []byte{0xF0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
}

func (c *Client) write(words []string) error {
	var b []byte
	for _, w := range words {
		b = append(b, encodeLen(len(w))...)
		b = append(b, w...)
	}
	b = append(b, 0)
	_, err := c.conn.Write(b)
	return err
}

func readLen(r *bufio.Reader) (int, error) {
	b, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	var extra int
	n := int(b)
	switch {
	case b&0x80 == 0:
		return n, nil
	case b&0xC0 == 0x80:
		extra, n = 1, n&0x3F
	case b&0xE0 == 0xC0:
		extra, n = 2, n&0x1F
	case b&0xF0 == 0xE0:
		extra, n = 3, n&0x0F
	case b == 0xF0:
		extra, n = 4, 0
	default:
		return 0, errors.New("routeros: bad length prefix")
	}
	for i := 0; i < extra; i++ {
		x, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		n = n<<8 | int(x)
	}
	return n, nil
}

func (c *Client) read() ([]string, error) {
	var s []string
	for {
		n, err := readLen(c.r)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return s, nil
		}
		if n > 1<<20 {
			return nil, errors.New("routeros: word too long")
		}
		w := make([]byte, n)
		if _, err := io.ReadFull(c.r, w); err != nil {
			return nil, err
		}
		s = append(s, string(w))
	}
}

// Lease is one DHCP server lease.
type Lease struct {
	MAC, Address, HostName, Comment, Status string
	Dynamic, Disabled                       bool
}

// Leases lists every DHCP server lease.
func (c *Client) Leases() ([]Lease, error) {
	rows, err := c.Run("/ip/dhcp-server/lease/print",
		"=.proplist=mac-address,address,active-address,host-name,comment,status,dynamic,disabled")
	if err != nil {
		return nil, err
	}
	var out []Lease
	for _, r := range rows {
		mac := strings.ToLower(r["mac-address"])
		if len(mac) != 17 {
			continue
		}
		addr := r["active-address"]
		if addr == "" {
			addr = r["address"]
		}
		out = append(out, Lease{MAC: mac, Address: addr, HostName: r["host-name"], Comment: r["comment"],
			Status: r["status"], Dynamic: r["dynamic"] == "true", Disabled: r["disabled"] == "true"})
	}
	return out, nil
}

// FetchLeases connects, logs in, lists the leases and disconnects.
func FetchLeases(ctx context.Context, cfg Config) ([]Lease, error) {
	c, err := Dial(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Leases()
}
