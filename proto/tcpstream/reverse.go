package tcpstream

import (
	"errors"
	"net"
	"net/netip"
	"time"

	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
)

const (
	ReverseCapability    = "tcp-listen-v1"
	ReverseRenewInterval = 5 * time.Second
	ReverseLease         = 15 * time.Second
)

// ReverseAddr never resolves a host name. Keep address families explicit:
// the Agent will use tcp4 or tcp6, including for wildcard listeners.
func ReverseAddr(address string, port int) (*net.TCPAddr, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Is4In6() || ip.Zone() != "" || ip.IsMulticast() || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}) || port < 1 || port > 65535 {
		return nil, errors.New("invalid reverse TCP address")
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, uint16(port))), nil
}

func ReverseClaim(ticket *agentv1.ReverseTicket) *agentv1.ReverseListenRequest {
	return &agentv1.ReverseListenRequest{Payload: &agentv1.ReverseListenRequest_Ticket{Ticket: ticket}}
}

func ReversePeer(addr *net.TCPAddr) *agentv1.ReverseListenRequest {
	return &agentv1.ReverseListenRequest{Payload: &agentv1.ReverseListenRequest_Peer{Peer: reverseEndpoint(addr)}}
}

func ReverseRequest(state agentv1.ReverseListenRequest_Signal) *agentv1.ReverseListenRequest {
	return &agentv1.ReverseListenRequest{Payload: &agentv1.ReverseListenRequest_State{State: state}}
}

func ReverseChild(ticket *agentv1.ReverseTicket) *agentv1.ReverseListenResponse {
	return &agentv1.ReverseListenResponse{Payload: &agentv1.ReverseListenResponse_Child{Child: ticket}}
}

func ReverseBind(addr *net.TCPAddr) *agentv1.ReverseListenResponse {
	return &agentv1.ReverseListenResponse{Payload: &agentv1.ReverseListenResponse_Bind{Bind: reverseEndpoint(addr)}}
}

func ReverseResponse(state agentv1.ReverseListenResponse_Signal) *agentv1.ReverseListenResponse {
	return &agentv1.ReverseListenResponse{Payload: &agentv1.ReverseListenResponse_State{State: state}}
}

func reverseEndpoint(addr *net.TCPAddr) *agentv1.ReverseEndpoint {
	return &agentv1.ReverseEndpoint{Address: addr.IP.String(), Port: uint32(addr.Port)}
}
