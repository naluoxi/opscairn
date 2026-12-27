package sshgate

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func v2Fixture(src, dst string, tlv ...byte) []byte {
	from, to := netip.MustParseAddr(src), netip.MustParseAddr(dst)
	family := byte(0x11)
	if from.Is6() {
		family = 0x21
	}
	b := append([]byte(proxyV2Signature), 0x21, family, 0, 0)
	b = append(b, from.AsSlice()...)
	b = append(b, to.AsSlice()...)
	b = binary.BigEndian.AppendUint16(b, 12345)
	b = binary.BigEndian.AppendUint16(b, 2222)
	b = append(b, tlv...)
	binary.BigEndian.PutUint16(b[14:], uint16(len(b)-16))
	return b
}

func TestProxyHeaderAndCoalescedSSH(t *testing.T) {
	crc := v2Fixture("192.0.2.2", "192.0.2.3", 3, 0, 4, 0, 0, 0, 0)
	binary.BigEndian.PutUint32(crc[len(crc)-4:], crc32.Checksum(crc, crc32.MakeTable(crc32.Castagnoli)))
	for _, tc := range []struct {
		header []byte
		src    string
	}{
		{[]byte("PROXY TCP4 192.0.2.2 192.0.2.3 12345 2222\r\n"), "192.0.2.2"},
		{[]byte("PROXY TCP6 2001:db8::2 2001:db8::3 0 65535\r\n"), "2001:db8::2"},
		{[]byte("PROXY TCP6 ::ffff:192.0.2.2 ::ffff:192.0.2.3 10 22\r\n"), "192.0.2.2"},
		{v2Fixture("192.0.2.2", "192.0.2.3"), "192.0.2.2"},
		{v2Fixture("2001:db8::2", "2001:db8::3", 0x04, 0, 1, 7), "2001:db8::2"},
		{v2Fixture("::ffff:192.0.2.2", "::ffff:192.0.2.3"), "192.0.2.2"},
		{crc, "192.0.2.2"},
	} {
		const banner = "SSH-2.0-test\r\n"
		data := string(tc.header) + banner
		for _, input := range []io.Reader{strings.NewReader(data), iotest.OneByteReader(strings.NewReader(data))} {
			wire := &sshWire{reader: bufio.NewReaderSize(input, 128)}
			got, err := readProxyHeader(wire.reader)
			if err != nil || got.String() != tc.src {
				t.Fatalf("want %s, got %s, %v", tc.src, got, err)
			}
			payload, err := io.ReadAll(wire)
			if err != nil || string(payload) != banner {
				t.Fatalf("SSH stream changed: %q, %v", payload, err)
			}
		}
	}
}

func TestProxyHeaderInvalid(t *testing.T) {
	binaryHeader := v2Fixture("192.0.2.2", "192.0.2.3")
	check := func(name string, header []byte) {
		t.Helper()
		if got, err := readProxyHeader(bufio.NewReaderSize(bytes.NewReader(header), 128)); err == nil || got.IsValid() {
			t.Errorf("accepted %s header %q", name, header)
		}
	}
	for _, line := range []string{
		"", "SSH-2.0-client\r\n", "PROXY UNKNOWN\r\n", "PROXY UDP4 192.0.2.2 192.0.2.3 12345 22\r\n",
		"PROXY TCP4 192.0.2.2 192.0.2.3 12345 22\n", "PROXY TCP4 192.0.2.2 192.0.2.3 12345 22\r",
		"PROXY TCP6 ::1 192.0.2.3 1 22\r\n", "PROXY TCP6 ::1%zone ::1 1 22\r\n",
		"PROXY TCP4 ::1 ::1 1 22\r\n", "PROXY TCP4 0.0.0.0 192.0.2.2 1 22\r\n",
		"PROXY TCP4 192.0.2.2 192.0.2.3 65536 22\r\n", "PROXY TCP4 192.0.2.2 192.0.2.3 22 022\r\n",
		"PROXY TCP4 192.0.2.2 192.0.2.3  12345 22\r\n", "PROXY " + strings.Repeat("a", 256) + "\r\n",
	} {
		check("v1", []byte(line))
	}
	for i := range binaryHeader {
		check("truncated v2", binaryHeader[:i])
	}
	for _, mutation := range []struct{ index, value byte }{
		{1, 0}, {12, 0x20}, {12, 0x11}, {13, 0}, {13, 0x12}, {13, 0x21}, {14, 0xff}, {15, 11},
	} {
		b := bytes.Clone(binaryHeader)
		b[mutation.index] = mutation.value
		check("v2", b)
	}
	for _, tlv := range [][]byte{{3}, {4, 0, 1}, {3, 0, 1, 0}, {3, 0, 4, 0, 0, 0, 0}} {
		check("bad TLV", v2Fixture("192.0.2.2", "192.0.2.3", tlv...))
	}
}

func TestProxySourceSelection(t *testing.T) {
	const header = "PROXY TCP4 192.0.2.2 192.0.2.3 1 2222\r\n"
	v2 := string(v2Fixture("192.0.2.2", "192.0.2.3"))
	const banner = "SSH-2.0-client\r\n"
	direct := netip.MustParseAddr("192.0.2.1")
	proxy := netip.MustParseAddr("192.0.2.100")
	for _, tc := range []struct {
		name         string
		peer         netip.Addr
		prefix, want string
	}{
		{"direct", direct, "", "192.0.2.1"},
		{"trusted-v1", proxy, header, "192.0.2.2"},
		{"trusted-v2", proxy, v2, "192.0.2.2"},
		{"missing", proxy, "", ""},
		{"untrusted-v1", direct, header, ""},
		{"untrusted-v2", direct, v2, ""},
		{"double-v1", proxy, header + header, ""},
		{"double-v2", proxy, v2 + v2, ""},
		{"both", proxy, v2 + header, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Service{runtime: &runtime{headers: make(chan struct{}, 1)}}
			s.protection.policy = &sourcePolicy{ProtectionConfig: ProtectionConfig{ProxyEnabled: true}, trusted: []netip.Prefix{netip.PrefixFrom(proxy, 32)}}
			client, server := net.Pipe()
			defer server.Close()
			if err := server.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			go func() {
				defer client.Close()
				if tc.peer == direct && tc.prefix == "" {
					// A normal client can wait for the server to write first.
					_, _ = io.CopyN(io.Discard, client, int64(len(banner)))
				}
				_, _ = io.WriteString(client, tc.prefix+banner)
			}()
			wire, ip, ok := s.clientSource(server, tc.peer)
			if len(s.runtime.headers) != 0 {
				t.Fatal("leaked proxy admission")
			}
			if tc.name == "missing" {
				if ok {
					t.Fatal("trusted peer fell back to plain SSH")
				}
				return
			}
			if !ok {
				t.Fatal("unexpected failure reading valid proxy header or direct connection")
			}
			if tc.name == "direct" {
				if _, err := io.WriteString(wire, banner); err != nil {
					t.Fatal(err)
				}
			}
			buf := make([]byte, len(banner))
			_, err := io.ReadFull(wire, buf)
			if tc.want == "" {
				if !errors.Is(err, errProxyHeader) {
					t.Fatalf("unexpected error for unexpected header: %v", err)
				}
				return
			}
			if ip.String() != tc.want || string(buf) != banner || err != nil {
				t.Fatalf("ip=%s, banner=%q, err=%v", ip, buf, err)
			}
		})
	}
}

func TestProxyHeaderLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		proxy := netip.MustParseAddr("192.0.2.100")
		s := &Service{runtime: &runtime{headers: make(chan struct{}, 1)}}
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		if _, _, ok := s.clientSource(server, proxy); ok {
			t.Fatal("connection accepted before loading protection policy")
		}
		s.protection.policy = &sourcePolicy{ProtectionConfig: ProtectionConfig{ProxyEnabled: true}, trusted: []netip.Prefix{netip.PrefixFrom(proxy, 32)}}
		start := time.Now()
		if _, _, ok := s.clientSource(server, proxy); ok || time.Since(start) != proxyHeaderTimeout || len(s.runtime.headers) != 0 {
			t.Fatal("missing PROXY header did not release its slot at the deadline")
		}

		result := make(chan bool, 1)
		go func() {
			_, _, ok := s.clientSource(server, proxy)
			result <- ok
		}()
		synctest.Wait()
		if len(s.runtime.headers) != 1 {
			t.Fatal("slow header did not reserve the only slot")
		}
		other, spare := net.Pipe()
		defer other.Close()
		defer spare.Close()
		if _, _, ok := s.clientSource(spare, proxy); ok {
			t.Fatal("second header admitted at capacity")
		}
		if _, _, ok := s.clientSource(spare, netip.MustParseAddr("192.0.2.1")); !ok {
			t.Fatal("PROXY header capacity affected direct clients")
		}
		s.protection.mu.Lock()
		s.protection.policy = &sourcePolicy{}
		s.protection.mu.Unlock()
		if _, err := io.WriteString(client, "PROXY TCP4 192.0.2.2 192.0.2.3 1 2222\r\n"); err != nil {
			t.Fatal(err)
		}
		if <-result || len(s.runtime.headers) != 0 {
			t.Fatal("accepted source after trust was revoked during PROXY read")
		}
	})
}
