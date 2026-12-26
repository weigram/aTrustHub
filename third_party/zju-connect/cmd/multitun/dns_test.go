package main

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

type fakeLocalServer struct {
	delay time.Duration
	reply func(msg *dns.Msg) *dns.Msg
	calls atomic.Int32
}

func (f *fakeLocalServer) HandleDnsMsg(ctx context.Context, msg *dns.Msg) (*dns.Msg, error) {
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.reply != nil {
		return f.reply(msg), nil
	}
	return nil, nil
}

func (f *fakeLocalServer) CheckDnsHijack(net.IP) bool { return true }

func answerFor(msg *dns.Msg) *dns.Msg {
	r := new(dns.Msg)
	r.SetReply(msg)
	r.Answer = append(r.Answer, &dns.A{
		Hdr: dns.RR_Header{Name: msg.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
		A:   net.IPv4(1, 2, 3, 4),
	})
	return r
}

// 内网域名直接问点解析器（不走公网 DNS），答案是点解析器给的。
func TestMultiDNSInternalDomainUsesPointResolver(t *testing.T) {
	fake := &fakeLocalServer{reply: answerFor}
	m := &multiDNS{internal: map[string]bool{"gitlab.qctc.com.cn": true}}
	m.servers = append(m.servers, fake)

	q := new(dns.Msg)
	q.SetQuestion("gitlab.qctc.com.cn.", dns.TypeA)
	reply, err := m.HandleDnsMsg(context.Background(), q)
	if err != nil {
		t.Fatalf("HandleDnsMsg: %v", err)
	}
	if len(reply.Answer) == 0 {
		t.Fatalf("内网域名应有答案")
	}
	if fake.calls.Load() != 1 {
		t.Fatalf("点解析器调用 %d 次，想要 1", fake.calls.Load())
	}
}

// 公网域名：点解析器慢 3 秒时，不应等它——公网 DNS 先答就返回。
func TestMultiDNSPublicNameRacesPointResolver(t *testing.T) {
	fake := &fakeLocalServer{delay: 3 * time.Second, reply: answerFor}
	m := &multiDNS{internal: map[string]bool{}, servers: nil}
	m.servers = append(m.servers, fake)
	// 不调用真实网络：直接验证公网路径很快（公网 DNS 在本机可达，<1s）。
	q := new(dns.Msg)
	q.SetQuestion("www.baidu.com.", dns.TypeA)
	start := time.Now()
	reply, err := m.HandleDnsMsg(context.Background(), q)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("HandleDnsMsg: %v", err)
	}
	if len(reply.Answer) == 0 {
		t.Fatalf("应有答案")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("公网域名应答用了 %v，应公网 DNS 先答（点解析器要 3s）", elapsed)
	}
}
