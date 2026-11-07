// Command informdump decodes UniFi inform traffic from a pcap file.
//
// It reassembles TCP streams to/from the inform port, parses the HTTP
// requests (device -> controller) and responses (controller -> device),
// and decrypts each body with the authkey for the MAC in its header.
//
//	informdump -keys keys.json -out dir capture.pcap
//
// keys.json maps MAC ("aa:bb:..") to the 32-hex authkey. Each decoded
// message is written to dir as NNNN-<dir>-<mac>.json, and a one-line summary
// is printed per message.
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/google/gopacket/pcapgo"
	"github.com/google/gopacket/tcpassembly"
	"github.com/google/gopacket/tcpassembly/tcpreader"

	"github.com/aquarat/ap-coordinator-lite/internal/inform"
)

var (
	keysFile = flag.String("keys", "", "JSON file mapping MAC -> authkey")
	outDir   = flag.String("out", "", "directory to write decoded messages (optional)")
	port     = flag.Int("port", 8080, "inform TCP port")
	rawDir   = flag.String("raw", "", "directory to write raw (still encrypted) request bodies, for replay")
	host     = flag.String("host", "", "only use packets to/from this IP (de-duplicates -i any captures)")
)

type msg struct {
	ts      time.Time
	dir     string // "req" (device->controller) or "resp"
	flow    string
	headers http.Header
	body    []byte
}

var (
	mu   sync.Mutex
	msgs []msg
)

type factory struct{ wg *sync.WaitGroup }

func (f factory) New(net, transport gopacket.Flow) tcpassembly.Stream {
	r := tcpreader.NewReaderStream()
	dir := "req"
	if transport.Src().String() == fmt.Sprint(*port) {
		dir = "resp"
	}
	flow := net.String() + ":" + transport.String()
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		br := bufio.NewReader(&r)
		for {
			var h http.Header
			var body []byte
			var err error
			if dir == "req" {
				var req *http.Request
				req, err = http.ReadRequest(br)
				if err == nil {
					h = req.Header
					body, _ = io.ReadAll(req.Body)
					req.Body.Close()
				}
			} else {
				var resp *http.Response
				resp, err = http.ReadResponse(br, nil)
				if err == nil {
					h = resp.Header
					body, _ = io.ReadAll(resp.Body)
					resp.Body.Close()
				}
			}
			if err != nil {
				io.Copy(io.Discard, br)
				return
			}
			mu.Lock()
			msgs = append(msgs, msg{ts: lastTS, dir: dir, flow: flow, headers: h, body: body})
			mu.Unlock()
		}
	}()
	return &r
}

var lastTS time.Time

func main() {
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal("usage: informdump -keys keys.json [-out dir] capture.pcap")
	}
	keys := map[string][]byte{}
	if *keysFile != "" {
		raw, err := os.ReadFile(*keysFile)
		if err != nil {
			log.Fatal(err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			log.Fatal(err)
		}
		for mac, k := range m {
			kb, err := inform.ParseKey(k)
			if err != nil {
				log.Fatalf("%s: %v", mac, err)
			}
			keys[strings.ToLower(mac)] = kb
		}
	}
	def, _ := inform.ParseKey(inform.DefaultAuthKey)

	f, err := os.Open(flag.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	r, err := pcapgo.NewReader(f)
	if err != nil {
		log.Fatal(err)
	}
	var wg sync.WaitGroup
	asm := tcpassembly.NewAssembler(tcpassembly.NewStreamPool(factory{&wg}))
	// LINKTYPE_LINUX_SLL2 (276, what `tcpdump -i any` writes) is not known
	// to this gopacket version: strip its fixed 20-byte header by hand.
	const linkTypeSLL2 = 276
	// gopacket's LinkType is a uint8 and wraps 276, so read the pcap global
	// header's 32-bit link type ourselves.
	var gh [24]byte
	if _, err := f.ReadAt(gh[:], 0); err != nil {
		log.Fatal(err)
	}
	lt := binary.LittleEndian.Uint32(gh[20:24])
	if gh[0] == 0xa1 { // big-endian pcap
		lt = binary.BigEndian.Uint32(gh[20:24])
	}
	sll2 := lt == linkTypeSLL2
	for {
		data, ci, err := r.ReadPacketData()
		if err != nil {
			break
		}
		var pkt gopacket.Packet
		if sll2 {
			if len(data) < 20 || data[0] != 0x08 || data[1] != 0x00 {
				continue // not IPv4
			}
			pkt = gopacket.NewPacket(data[20:], layers.LayerTypeIPv4, gopacket.Default)
		} else {
			pkt = gopacket.NewPacket(data, r.LinkType(), gopacket.Default)
		}
		lastTS = ci.Timestamp
		nl := pkt.NetworkLayer()
		tcp, ok := pkt.TransportLayer().(*layers.TCP)
		if !ok || nl == nil {
			continue
		}
		if *host != "" && nl.NetworkFlow().Src().String() != *host && nl.NetworkFlow().Dst().String() != *host {
			continue
		}
		asm.AssembleWithTimestamp(nl.NetworkFlow(), tcp, lastTS)
	}
	asm.FlushAll()
	wg.Wait()

	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].ts.Before(msgs[j].ts) })
	if *outDir != "" {
		os.MkdirAll(*outDir, 0o700)
	}
	if *rawDir != "" {
		os.MkdirAll(*rawDir, 0o700)
	}
	for i, m := range msgs {
		if *rawDir != "" && m.dir == "req" {
			os.WriteFile(filepath.Join(*rawDir, fmt.Sprintf("%04d.bin", i)), m.body, 0o600)
		}
		h, err := inform.ParseHeader(m.body)
		if err != nil {
			fmt.Printf("%04d %s %s %-4s undecodable (%v), %d bytes\n", i, m.ts.Format("15:04:05.000"), m.flow, m.dir, err, len(m.body))
			continue
		}
		mac := h.MAC.String()
		key := keys[mac]
		if key == nil {
			key = def
		}
		p, err := h.Decrypt(key)
		if err != nil && !bytes.Equal(key, def) {
			if p2, err2 := h.Decrypt(def); err2 == nil {
				p, err = p2, nil
				mac += "(default-key)"
			}
		}
		if err != nil {
			fmt.Printf("%04d %s %-4s %s flags=%#x decrypt failed: %v\n", i, m.ts.Format("15:04:05.000"), m.dir, mac, h.Flags, err)
			continue
		}
		summary := summarise(p.Payload)
		fmt.Printf("%04d %s %-4s %s flags=%#x pv=%d dv=%d wire=%d plain=%d ct=%q %s\n",
			i, m.ts.Format("15:04:05.000"), m.dir, mac, h.Flags, h.PacketVersion, h.DataVersion,
			len(m.body), len(p.Payload), m.headers.Get("Content-Type"), summary)
		if *outDir != "" {
			name := filepath.Join(*outDir, fmt.Sprintf("%04d-%s-%s.json", i, m.dir, strings.ReplaceAll(h.MAC.String(), ":", "")))
			var pretty bytes.Buffer
			if json.Indent(&pretty, p.Payload, "", "  ") != nil {
				pretty.Reset()
				pretty.Write(p.Payload)
			}
			hdrs, _ := json.Marshal(m.headers)
			os.WriteFile(name+".headers", hdrs, 0o600)
			os.WriteFile(name, pretty.Bytes(), 0o600)
		}
	}
}

func summarise(b []byte) string {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return "(non-JSON)"
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	t, _ := m["_type"].(string)
	if t != "" {
		return fmt.Sprintf("_type=%s keys=%s", t, strings.Join(keys, ","))
	}
	return fmt.Sprintf("keys=%d cfgversion=%v", len(keys), m["cfgversion"])
}
