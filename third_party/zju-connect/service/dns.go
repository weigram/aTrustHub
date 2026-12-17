package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/miekg/dns"
	"github.com/mythologyli/zju-connect/internal/hook_func"
	"github.com/mythologyli/zju-connect/log"
	"github.com/mythologyli/zju-connect/resolve"
)

type DNSServer struct {
	resolver *resolve.Resolver
	localDNS []net.IP
}

func (d DNSServer) serveDNSRequest(w dns.ResponseWriter, r *dns.Msg) {
	m := new(dns.Msg)
	m.SetReply(r)
	m.Compress = false

	_ = d.handleSingleDNSResolve(context.Background(), r, m)

	_ = w.WriteMsg(m)
}

func (d DNSServer) HandleDnsMsg(ctx context.Context, requestMsg *dns.Msg) (*dns.Msg, error) {
	resMsg := new(dns.Msg)
	resMsg.SetReply(requestMsg)
	resMsg.Compress = false

	err := d.handleSingleDNSResolve(ctx, requestMsg, resMsg)
	return resMsg, err
}

func (d DNSServer) CheckDnsHijack(dstIP net.IP) bool {
	for _, ip := range d.localDNS {
		if ip.Equal(dstIP) {
			return false
		}
	}
	return true
}

func (d DNSServer) handleSingleDNSResolve(ctx context.Context, requestMsg *dns.Msg, resMsg *dns.Msg) error {
	switch requestMsg.Opcode {
	case dns.OpcodeQuery:
		for _, q := range requestMsg.Question {
			name := q.Name
			if len(name) > 1 && name[len(name)-1] == '.' {
				name = name[:len(name)-1]
			}

			switch q.Qtype {
			case dns.TypeA:
				if _, ip, err := d.resolver.Resolve(ctx, name); err == nil {
					if ip.To4() != nil {
						rr, err := dns.NewRR(fmt.Sprintf("%s A %s", q.Name, ip))
						if err == nil {
							resMsg.Answer = append(resMsg.Answer, rr)
						}
					}
				}
			case dns.TypeAAAA:
				if _, ip, err := d.resolver.Resolve(ctx, name); err == nil {
					if ip.To4() == nil {
						rr, err := dns.NewRR(fmt.Sprintf("%s AAAA %s", q.Name, ip))
						if err == nil {
							resMsg.Answer = append(resMsg.Answer, rr)
						}
					}
				}
			}
		}
	}
	return nil
}

func NewDnsServer(resolver *resolve.Resolver, dnsServers []string) DNSServer {
	netIPs := make([]net.IP, len(dnsServers))
	for _, dnsServer := range dnsServers {
		if net.ParseIP(dnsServer) != nil {
			netIPs = append(netIPs, net.ParseIP(dnsServer))
		}
	}
	return DNSServer{resolver: resolver, localDNS: netIPs}
}

func ServeDNS(bindAddr string, dnsServer DNSServer) {
	dns.HandleFunc(".", dnsServer.serveDNSRequest)

	server := &dns.Server{Addr: bindAddr, Net: "udp"}
	log.Printf("Starting DNS server at %s", server.Addr)

	hook_func.RegisterTerminalFunc("CloseDNSListener", func(ctx context.Context) error {
		log.Println("Closing DNS listener...")
		if err := server.Shutdown(); err != nil {
			return fmt.Errorf("close DNS listener failed: %w", err)
		}
		return nil
	})

	err := server.ListenAndServe()
	if err != nil {
		log.Println("DNS server listen failed: " + err.Error())
	} else {
		log.Println("DNS server closed")
	}
}

// Probe asks this point's resolver for a public name through its own DNS path.
// It is the fallback health check for resources the TCP tunnel cannot dial
// (L3-only entries): a real answer proves the tunnel can still carry traffic,
// while a TCP dial would be refused as "not a TCP resource".
func (d DNSServer) Probe(ctx context.Context) error {
	if d.resolver == nil {
		return errors.New("DNS 解析器未就绪")
	}
	var firstErr error
	try := func(r *net.Resolver) bool {
		if r == nil {
			return false
		}
		lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := r.LookupIP(lookupCtx, "ip4", "www.baidu.com"); err == nil {
			return true
		} else if firstErr == nil {
			firstErr = err
		}
		return false
	}
	// Through the tunnel: try the remote UDP resolver, then TCP.
	if udp, err := d.resolver.RemoteUDPResolver(); err == nil && try(udp) {
		return nil
	}
	if tcp, err := d.resolver.RemoteTCPResolver(); err == nil && try(tcp) {
		return nil
	}
	if firstErr == nil {
		firstErr = errors.New("远程 DNS 不可用")
	}
	return firstErr
}
