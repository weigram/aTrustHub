//go:build !android

package tun

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"

	"github.com/mythologyli/zju-connect/internal/zctcpip"
)

// icmpProbe is one ICMP echo request in flight. The stack's read loop matches
// the echo reply back to it by ICMP identifier.
type icmpProbe struct {
	id  uint16
	seq uint16
	ch  chan bool // true = reply received
}

// l3Prober holds the pending ICMP probes of one stack. The stack's L3 read
// loop calls reply() for every inbound packet; a matching echo reply wakes the
// probe. This gives an L3-only resource (which the TCP tunnel cannot dial) a
// real liveness check without owning the L3 read loop.
type l3Prober struct {
	mu      sync.Mutex
	pending map[uint16]*icmpProbe
	nextID  atomic.Uint32
	ready   chan struct{}
}

func newL3Prober() *l3Prober {
	return &l3Prober{pending: map[uint16]*icmpProbe{}, ready: make(chan struct{}, 1)}
}

// reply inspects one inbound IPv4 packet and completes a matching ICMP echo
// probe. It reports whether the packet was consumed (so the read loop does not
// also forward it to the TUN device).
func (p *l3Prober) reply(packet []byte) bool {
	if len(packet) < zctcpip.IPv4HeaderSize+8 || packet[0]>>4 != zctcpip.IPv4Version {
		return false
	}
	if zctcpip.IPv4Packet(packet).Protocol() != zctcpip.ICMP {
		return false
	}
	ip := zctcpip.IPv4Packet(packet)
	icmp := zctcpip.ICMPPacket(ip.Payload())
	if icmp.Type() != zctcpip.ICMPTypePingResponse {
		return false
	}
	id := binary.BigEndian.Uint16(icmp[4:6])
	p.mu.Lock()
	probe := p.pending[id]
	if probe != nil {
		delete(p.pending, id)
	}
	p.mu.Unlock()
	if probe == nil {
		return false
	}
	select {
	case probe.ch <- true:
	default:
	}
	return true
}

// ProbeL3 sends one ICMP echo request to dst through this stack's L3 tunnel and
// waits for the echo reply. It works where the TCP tunnel cannot: resources the
// gateway carries over the L3 stack refuse a TCP-tunnel dial ("not resource"),
// while an ICMP echo travels the L3 path and gets a reply when the tunnel is
// alive.
func (s *Stack) ProbeL3(ctx context.Context, dst net.IP) error {
	v4 := dst.To4()
	if v4 == nil {
		return errors.New("ProbeL3 只支持 IPv4")
	}
	if s.l3Conn == nil {
		return errors.New("L3 隧道未就绪")
	}
	if s.l3Prober == nil {
		return errors.New("L3 探测未初始化")
	}
	// The source address has to be the tunnel's own virtual IP: the gateway
	// drops packets from an unknown source.
	src := s.endpoint.ip
	if src == nil {
		return errors.New("隧道没有虚拟 IP")
	}
	id := uint16(s.l3Prober.nextID.Add(1))
	probe := &icmpProbe{id: id, seq: 1, ch: make(chan bool, 1)}
	s.l3Prober.mu.Lock()
	s.l3Prober.pending[id] = probe
	s.l3Prober.mu.Unlock()
	defer func() {
		s.l3Prober.mu.Lock()
		delete(s.l3Prober.pending, id)
		s.l3Prober.mu.Unlock()
	}()

	packet := buildICMPEcho(src, v4, id, probe.seq)
	if _, err := s.l3Conn.Write(packet); err != nil {
		return fmt.Errorf("写入 ICMP 探测包失败：%w", err)
	}
	select {
	case <-probe.ch:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("等待 ICMP 回包超时：%w", ctx.Err())
	}
}

// buildICMPEcho builds a minimal IPv4 + ICMP echo request packet.
func buildICMPEcho(src, dst net.IP, id uint16, seq uint16) []byte {
	const icmpLen = 8
	pkt := make([]byte, zctcpip.IPv4HeaderSize+icmpLen)
	ip := zctcpip.IPv4Packet(pkt)
	ip[0] = 0x45 // version 4, IHL 5
	ip[1] = 0
	ip.SetTotalLength(uint16(len(pkt)))
	ip.SetIdentification(id)
	ip.SetFlags(0)
	ip.SetTimeToLive(64)
	ip.SetProtocol(zctcpip.ICMP)
	ip.SetSourceIP(src.To4())
	ip.SetDestinationIP(dst.To4())
	ip.ResetChecksum()

	icmp := zctcpip.ICMPPacket(pkt[zctcpip.IPv4HeaderSize:])
	icmp.SetType(zctcpip.ICMPTypePingRequest)
	icmp[1] = 0 // code
	binary.BigEndian.PutUint16(icmp[4:6], id)
	binary.BigEndian.PutUint16(icmp[6:8], seq)
	icmp.ResetChecksum()
	return pkt
}
