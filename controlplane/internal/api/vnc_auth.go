package api

import (
	"crypto/des"
	"errors"
	"io"
	"math/bits"
	"slices"
)

const (
	rfb33 = "RFB 003.003\n"
	rfb37 = "RFB 003.007\n"
	rfb38 = "RFB 003.008\n"

	rfbSecurityNone = 1
	rfbSecurityVNC  = 2
)

var errVNCAuthentication = errors.New("VNC authentication failed")

func validVNCPassword(password string) bool {
	if len(password) == 0 || len(password) > 8 {
		return false
	}
	for _, c := range []byte(password) {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// authenticateVNC finishes the upstream RFB security handshake. The remote
// server then waits for ClientInit, which the browser will send over the relay.
func authenticateVNC(stream io.ReadWriter, version string, password []byte) error {
	switch version {
	case rfb33, rfb37, rfb38:
	default:
		return errVNCAuthentication
	}
	if _, err := io.WriteString(stream, version); err != nil {
		return err
	}
	if version == rfb33 {
		var security [4]byte
		if _, err := io.ReadFull(stream, security[:]); err != nil {
			return err
		}
		if security != [4]byte{0, 0, 0, rfbSecurityVNC} {
			return errVNCAuthentication
		}
	} else {
		var count [1]byte
		if _, err := io.ReadFull(stream, count[:]); err != nil {
			return err
		}
		types := make([]byte, count[0])
		if _, err := io.ReadFull(stream, types); err != nil {
			return err
		}
		if !slices.Contains(types, rfbSecurityVNC) {
			return errVNCAuthentication
		}
		if _, err := stream.Write([]byte{rfbSecurityVNC}); err != nil {
			return err
		}
	}

	var challenge [16]byte
	if _, err := io.ReadFull(stream, challenge[:]); err != nil {
		return err
	}
	var key [8]byte
	for i, c := range password {
		if i == len(key) {
			break
		}
		key[i] = bits.Reverse8(c)
	}
	block, err := des.NewCipher(key[:])
	clear(key[:])
	if err != nil {
		return err
	}
	block.Encrypt(challenge[:8], challenge[:8])
	block.Encrypt(challenge[8:], challenge[8:])
	if _, err := stream.Write(challenge[:]); err != nil {
		return err
	}

	var result [4]byte
	if _, err := io.ReadFull(stream, result[:]); err != nil {
		return err
	}
	if result != [4]byte{} {
		return errVNCAuthentication
	}
	return nil
}

// The browser has already authenticated to OpsCairn. After the upstream
// handshake succeeds, advertise a separate RFB 3.8 handshake without a secret.
func startAuthenticatedVNCClient(socket io.ReadWriter) error {
	if _, err := io.WriteString(socket, rfb38); err != nil {
		return err
	}
	var version [12]byte
	if _, err := io.ReadFull(socket, version[:]); err != nil {
		return err
	}
	if string(version[:]) != rfb38 {
		return errVNCAuthentication
	}
	if _, err := socket.Write([]byte{1, rfbSecurityNone}); err != nil {
		return err
	}
	var selection [1]byte
	if _, err := io.ReadFull(socket, selection[:]); err != nil {
		return err
	}
	if selection[0] != rfbSecurityNone {
		return errVNCAuthentication
	}
	_, err := socket.Write([]byte{0, 0, 0, 0})
	return err
}
