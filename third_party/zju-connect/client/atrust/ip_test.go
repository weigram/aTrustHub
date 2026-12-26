package atrust

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/mythologyli/zju-connect/client"
)

// fakeDialer dials a fixed map of address->net.Listener (local TLS servers),
// pretending they are the node addresses.
type fakeDialer struct {
	addrs map[string]string // node addr -> real local addr
}

func (d *fakeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if real, ok := d.addrs[address]; ok {
		var nd net.Dialer
		return nd.DialContext(ctx, "tcp", real)
	}
	return nil, errors.New("no route to " + address)
}
func (d *fakeDialer) ExcludeIP(net.IP) {}

// startTunnelNode starts a local TLS server. bad=true makes it answer HTTP
// text ("HT...") instead of the binary tunnel protocol; otherwise it answers
// the full auth + VIP sequence with the given IP.
func startTunnelNode(t *testing.T, ip net.IP, bad bool) (addr string, stop func()) {
	t.Helper()
	cert := selfSignedCert(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				_, _ = c.Read(buf)
				if bad {
					_, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
					return
				}
				payload, _ := json.Marshal(map[string]any{"code": 0, "message": ""})
				out := []byte{0x05, 0xD0}
				hdr := []byte{0x53, 0x00, 0, 0}
				binary.BigEndian.PutUint16(hdr[2:], uint16(len(payload)))
				out = append(out, hdr...)
				out = append(out, payload...)
				out = append(out, 0x05, 0x00, 0x00, 0x01)
				out = append(out, ip.To4()...)
				out = append(out, 0x00, 0x00)
				_, _ = c.Write(out)
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"node.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

var _ client.UnderlayDialer = (*fakeDialer)(nil)

// 最佳节点是 HTTP 门户时（回 "HT..." = 4854），getIP 应自动换同组的其它节点，
// 并把 BestNodes 更新到那个真正能出 IP 的节点。
func TestGetIPFallsBackWhenBestNodeIsHTTP(t *testing.T) {
	badAddr, stopBad := startTunnelNode(t, nil, true)
	defer stopBad()
	goodAddr, stopGood := startTunnelNode(t, net.IPv4(20, 0, 0, 1), false)
	defer stopGood()

	const group = "g1"
	c := &Client{
		SID:          "s",
		MajorNodeGroup: group,
		NodeGroups: map[string]NodeGroup{
			group: {WAN: []string{badAddr, goodAddr}},
		},
		BestNodes: map[string]string{group: badAddr},
	}
	c.underlayDialer = &fakeDialer{addrs: map[string]string{
		badAddr:  badAddr,
		goodAddr: goodAddr,
	}}
	if err := c.getIP(); err != nil {
		t.Fatalf("getIP 失败: %v", err)
	}
	if got := c.ip.String(); got != "20.0.0.1" {
		t.Fatalf("ip = %s, 想要 20.0.0.1", got)
	}
	if got := c.BestNodes[group]; got != goodAddr {
		t.Fatalf("BestNodes 应更新为可用节点 %s，得到 %s", goodAddr, got)
	}
	if !c.badNodes[badAddr] {
		t.Fatal("HTTP 节点应被记为 badNodes")
	}
	// 之后的节点选择应跳过它
	ng := c.filteredNodeGroups()[group]
	for _, n := range ng.WAN {
		if n == badAddr {
			t.Fatal("filteredNodeGroups 不应包含 HTTP 节点")
		}
	}
}

func TestIsTunnelProtocolMismatch(t *testing.T) {
	if !isTunnelProtocolMismatch(errors.New("unexpected IP tunnel auth method response: 4854")) {
		t.Fatal("4854 应判为协议不匹配")
	}
	if isTunnelProtocolMismatch(errors.New("i/o timeout")) {
		t.Fatal("超时不算协议不匹配")
	}
	if isTunnelProtocolMismatch(nil) {
		t.Fatal("nil 不算")
	}
}
