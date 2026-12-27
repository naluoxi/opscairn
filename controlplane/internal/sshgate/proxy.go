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
	"strconv"
	"strings"
	"time"
)

const (
	proxyHeaderTimeout = 3 * time.Second
	maxProxyV1         = 107 // including CRLF
	maxProxyV2         = 4096
	proxyV2Signature   = "\r\n\r\n\x00\r\nQUIT\n"
)

var errProxyHeader = errors.New("invalid SSH gateway proxy header")

// x/crypto/ssh skips lines before the identification string. Enforce an SSH
// client identification on the first read, after sending the server banner.
// A second proxy header or one from a direct peer must never be skipped.
type sshWire struct {
	net.Conn
	reader  *bufio.Reader
	checked bool
}

func (w *sshWire) Read(p []byte) (int, error) {
	if !w.checked {
		prefix, err := w.reader.Peek(4)
		if err != nil {
			return 0, err
		}
		if string(prefix) != "SSH-" {
			return 0, errProxyHeader
		}
		w.checked = true
	}
	return w.reader.Read(p)
}

func (s *Service) clientSource(conn net.Conn, peer netip.Addr) (*sshWire, netip.Addr, bool) {
	enabled, trusted, ready := s.proxyPolicy(peer)
	if !ready {
		return nil, netip.Addr{}, false
	}
	wire := &sshWire{Conn: conn, reader: bufio.NewReaderSize(conn, 128)}
	if !enabled || !trusted {
		return wire, peer, true
	}
	// Limit incomplete headers independently of per-client admission: a
	// trusted proxy can be serving many unrelated clients on this address.
	select {
	case s.runtime.headers <- struct{}{}:
		defer func() { <-s.runtime.headers }()
	default:
		return nil, netip.Addr{}, false
	}
	if conn.SetReadDeadline(time.Now().Add(proxyHeaderTimeout)) != nil {
		return nil, netip.Addr{}, false
	}
	ip, err := readProxyHeader(wire.reader)
	if err != nil {
		return nil, netip.Addr{}, false
	}
	// Trust can be revoked while the peer is still sending its header.
	_, trusted, ready = s.proxyPolicy(peer)
	return wire, ip, trusted && ready
}

// Only called for a peer configured to send PROXY. Never fall back to the
// peer's own address if it fails to provide a complete TCP source.
func readProxyHeader(r *bufio.Reader) (netip.Addr, error) {
	first, err := r.Peek(1)
	if err != nil {
		return netip.Addr{}, err
	}
	var src netip.Addr
	switch first[0] {
	case 'P':
		src, err = readProxyV1(r)
	case '\r':
		src, err = readProxyV2(r)
	default:
		return netip.Addr{}, errProxyHeader
	}
	if err != nil {
		return netip.Addr{}, err
	}
	src = src.Unmap()
	if !validSourceIP(src) {
		return netip.Addr{}, errProxyHeader
	}
	return src, nil
}

func readProxyV1(r *bufio.Reader) (netip.Addr, error) {
	line, err := r.ReadSlice('\n')
	if err != nil || len(line) > maxProxyV1 || !bytes.HasSuffix(line, []byte("\r\n")) {
		return netip.Addr{}, errProxyHeader
	}
	fields := strings.Split(string(line[:len(line)-2]), " ")
	if len(fields) != 6 || fields[0] != "PROXY" || fields[1] != "TCP4" && fields[1] != "TCP6" {
		return netip.Addr{}, errProxyHeader
	}
	src, err := netip.ParseAddr(fields[2])
	if err != nil || src.Zone() != "" || src.Is4() != (fields[1] == "TCP4") {
		return netip.Addr{}, errProxyHeader
	}
	dst, err := netip.ParseAddr(fields[3])
	if err != nil || dst.Zone() != "" || src.Is4() != dst.Is4() {
		return netip.Addr{}, errProxyHeader
	}
	for _, port := range fields[4:] {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil || len(port) > 1 && port[0] == '0' {
			return netip.Addr{}, errProxyHeader
		}
	}
	return src, nil
}

func readProxyV2(r *bufio.Reader) (netip.Addr, error) {
	const prefixLen = 16
	header, err := r.Peek(prefixLen)
	if err != nil || string(header[:12]) != proxyV2Signature || header[12] != 0x21 {
		return netip.Addr{}, errProxyHeader
	}
	var addrLen int
	switch header[13] {
	case 0x11: // INET / STREAM
		addrLen = 4
	case 0x21: // INET6 / STREAM
		addrLen = 16
	default:
		return netip.Addr{}, errProxyHeader
	}
	length := prefixLen + int(binary.BigEndian.Uint16(header[14:]))
	tlvStart := prefixLen + 2*addrLen + 4
	if length < tlvStart || length > maxProxyV2 {
		return netip.Addr{}, errProxyHeader
	}
	packet := make([]byte, length)
	if _, err := io.ReadFull(r, packet); err != nil {
		return netip.Addr{}, err
	}
	// Validate TLV framing and any provided CRC32C, but never use optional
	// metadata to override the source address or grant any permissions.
	checksum := false
	for rest := packet[tlvStart:]; len(rest) > 0; {
		if len(rest) < 3 {
			return netip.Addr{}, errProxyHeader
		}
		end := 3 + int(binary.BigEndian.Uint16(rest[1:]))
		if end > len(rest) {
			return netip.Addr{}, errProxyHeader
		}
		if rest[0] == 0x03 {
			if checksum || end != 7 {
				return netip.Addr{}, errProxyHeader
			}
			checksum = true
			want := binary.BigEndian.Uint32(rest[3:end])
			clear(rest[3:end])
			if crc32.Checksum(packet, crc32.MakeTable(crc32.Castagnoli)) != want {
				return netip.Addr{}, errProxyHeader
			}
		}
		rest = rest[end:]
	}
	src, _ := netip.AddrFromSlice(packet[prefixLen : prefixLen+addrLen])
	return src, nil
}
