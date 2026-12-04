package jdbcworker

import (
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"strings"
)

type socksTarget struct {
	host string
	port int
}

// Oracle's public SOCKS option uses the JDK socket implementation. Require
// per-Open credentials and the exact saved endpoint before invoking the same
// service-owned dialer. The requested address never chooses a destination.
func (b *socketBridge) authenticateSOCKS(conn net.Conn) error {
	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return err
	}
	if greeting[0] != 5 || greeting[1] == 0 || greeting[1] > 8 {
		return ErrProtocol
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	authenticated := false
	for _, method := range methods {
		authenticated = authenticated || method == 2
	}
	if !authenticated {
		_, _ = conn.Write([]byte{5, 255})
		return ErrProtocol
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return err
	}
	var auth [2]byte
	if _, err := io.ReadFull(conn, auth[:]); err != nil {
		return err
	}
	if auth[0] != 1 || auth[1] != byte(len("opscairn")) {
		return ErrProtocol
	}
	var username [8]byte
	var passwordLength [1]byte
	if _, err := io.ReadFull(conn, username[:]); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, passwordLength[:]); err != nil {
		return err
	}
	if passwordLength[0] != 64 {
		return ErrProtocol
	}
	var password [64]byte
	if _, err := io.ReadFull(conn, password[:]); err != nil {
		return err
	}
	token, err := hex.DecodeString(string(password[:]))
	clear(password[:])
	defer clear(token)
	if err != nil || string(username[:]) != "opscairn" || subtle.ConstantTimeCompare(token, b.token[:]) != 1 {
		_, _ = conn.Write([]byte{1, 1})
		return ErrProtocol
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return err
	}
	var request [4]byte
	if _, err := io.ReadFull(conn, request[:]); err != nil {
		return err
	}
	if request[0] != 5 || request[1] != 1 || request[2] != 0 {
		return ErrProtocol
	}
	var host string
	switch request[3] {
	case 1, 4:
		size := net.IPv4len
		if request[3] == 4 {
			size = net.IPv6len
		}
		ip := make(net.IP, size)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return err
		}
		host = ip.String()
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return err
		}
		if length[0] == 0 || length[0] > 253 {
			return ErrProtocol
		}
		name := make([]byte, int(length[0]))
		if _, err := io.ReadFull(conn, name); err != nil {
			return err
		}
		host = string(name)
	default:
		return ErrProtocol
	}
	var port [2]byte
	if _, err := io.ReadFull(conn, port[:]); err != nil {
		return err
	}
	matched := strings.EqualFold(host, b.socks.host)
	if expected := net.ParseIP(b.socks.host); expected != nil {
		matched = expected.Equal(net.ParseIP(host))
	}
	if !matched || int(binary.BigEndian.Uint16(port[:])) != b.socks.port {
		return ErrProtocol
	}
	return nil
}
