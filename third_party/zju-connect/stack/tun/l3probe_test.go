//go:build !android

package tun

import (
	"encoding/binary"
	"net"
	"sync/atomic"
	"testing"

	"github.com/mythologyli/zju-connect/internal/zctcpip"
)

func TestBuildICMPEcho(t *testing.T) {
	src := net.IP{10, 0, 0, 1}
	dst := net.IP{10, 1, 2, 3}
	pkt := buildICMPEcho(src, dst, 0x1234, 1)

	if len(pkt) < 28 {
		t.Fatalf("包太短: %d", len(pkt))
	}
	ip := zctcpip.IPv4Packet(pkt)
	if ip.Protocol() != zctcpip.ICMP {
		t.Fatalf("protocol = %d, want ICMP", ip.Protocol())
	}
	if !ip.SourceIP().Equal(src) || !ip.DestinationIP().Equal(dst) {
		t.Fatalf("地址不对: %s -> %s", ip.SourceIP(), ip.DestinationIP())
	}
	if ip.Verify() != nil {
		t.Fatalf("IPv4 校验和无效: %v", ip.Verify())
	}
	icmp := zctcpip.ICMPPacket(ip.Payload())
	if icmp.Type() != zctcpip.ICMPTypePingRequest {
		t.Fatalf("type = %d, want ping request", icmp.Type())
	}
	if got := binary.BigEndian.Uint16(icmp[4:6]); got != 0x1234 {
		t.Fatalf("id = %#x, want 0x1234", got)
	}
}

func TestL3ProberMatchesEchoReply(t *testing.T) {
	p := newL3Prober()
	probe := &icmpProbe{id: 0x2222, ch: make(chan bool, 1)}
	p.pending[0x2222] = probe

	// 构造一个来自目标的 echo reply 包。
	src := net.IP{10, 1, 2, 3}
	dst := net.IP{10, 0, 0, 1}
	pkt := buildICMPEcho(src, dst, 0x2222, 1)
	icmp := zctcpip.ICMPPacket(zctcpip.IPv4Packet(pkt).Payload())
	icmp.SetType(zctcpip.ICMPTypePingResponse)
	icmp.ResetChecksum()

	if !p.reply(pkt) {
		t.Fatal("应识别为匹配的回包")
	}
	if len(p.pending) != 0 {
		t.Fatal("匹配后应已移除 pending")
	}
	select {
	case <-probe.ch:
	default:
		t.Fatal("probe 应被唤醒")
	}

	// 不匹配的 id 不消费。
	pkt2 := buildICMPEcho(src, dst, 0x9999, 1)
	icmp2 := zctcpip.ICMPPacket(zctcpip.IPv4Packet(pkt2).Payload())
	icmp2.SetType(zctcpip.ICMPTypePingResponse)
	icmp2.ResetChecksum()
	if p.reply(pkt2) {
		t.Fatal("不匹配的 id 不应被消费")
	}
}

// 非 ICMP / 非 echo reply 的包不应该被 reply 认领。
func TestL3ProberIgnoresOtherPackets(t *testing.T) {
	p := newL3Prober()
	pkt := buildICMPEcho(net.IP{10, 0, 0, 1}, net.IP{10, 1, 2, 3}, 1, 1)
	// 还是 ping request → 不应被消费
	if p.reply(pkt) {
		t.Fatal("echo request 不应被当作回包")
	}
	if p.reply([]byte{0x45, 0}) {
		t.Fatal("短包不应被消费")
	}
	var _ atomic.Uint32
}
