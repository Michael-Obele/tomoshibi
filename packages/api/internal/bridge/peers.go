package bridge

import (
	"log/slog"
	"net"
	"net/netip"
	"strings"
)

// PeerPolicy answers the one question the bridge socket asks of a connection:
// did it come from this machine? Loopback is always trusted; anything else must
// match an entry the operator wrote down.
//
// The policy exists because a containerised API loses the loopback peer: Docker
// rewrites a published port's source address to the bridge gateway, so the guard
// cannot tell a host program from a remote client by IP shape alone. Naming the
// gateway explicitly keeps the trust boundary where it was — programs on this
// machine — instead of widening it to a subnet.
type PeerPolicy struct {
	prefixes []netip.Prefix
	entries  []string // what the operator wrote, for logs and errors
}

// NewPeerPolicy parses entries as IPs, CIDRs, hostnames or the keyword
// host-gateway. A bad entry is dropped with a warning rather than failing
// startup: the bridge is an optional lane and must never take the plain API
// down with it.
//
// Hostnames are resolved once, here, so no DNS lookup ever happens on the
// request path. Prefer the host-gateway keyword in a container: a hostname
// points at the host, while the peer a published port presents is the network's
// gateway, and those are not the same address.
func NewPeerPolicy(entries []string, logger *slog.Logger) *PeerPolicy {
	if logger == nil {
		logger = slog.Default()
	}
	p := &PeerPolicy{}
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if before, ok := p.add(entry); ok {
			p.entries = append(p.entries, before)
			continue
		}
		logger.Warn("bridge: ignoring unusable trusted peer", "entry", entry,
			"hint", "want an IP, a CIDR, a hostname, or host-gateway")
	}
	return p
}

// add resolves one entry into prefixes. It returns the label to log.
func (p *PeerPolicy) add(entry string) (string, bool) {
	if strings.EqualFold(entry, gatewayKeyword) {
		addr, ok := defaultGateway()
		if !ok {
			return "", false
		}
		p.prefixes = append(p.prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		return gatewayKeyword + " (" + addr.String() + ")", true
	}
	if prefix, err := netip.ParsePrefix(entry); err == nil {
		p.prefixes = append(p.prefixes, prefix.Masked())
		return prefix.Masked().String(), true
	}
	if addr, err := netip.ParseAddr(entry); err == nil {
		prefix := netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())
		p.prefixes = append(p.prefixes, prefix)
		return prefix.String(), true
	}
	// A name from /etc/hosts or DNS (host.docker.internal is the common one).
	addrs, err := net.LookupHost(entry)
	if err != nil || len(addrs) == 0 {
		return "", false
	}
	labels := make([]string, 0, len(addrs))
	for _, raw := range addrs {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		p.prefixes = append(p.prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		labels = append(labels, addr.String())
	}
	if len(labels) == 0 {
		return "", false
	}
	return entry + " (" + strings.Join(labels, ",") + ")", true
}

// Allows reports whether a non-loopback peer matches the configured entries.
// Loopback is the caller's business; this only answers the "extra peers" part.
func (p *PeerPolicy) Allows(addr netip.Addr) bool {
	if p == nil || !addr.IsValid() {
		return false
	}
	for _, prefix := range p.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Entries returns the resolved prefixes, for the startup log. An empty result
// means "loopback only".
func (p *PeerPolicy) Entries() []string {
	if p == nil {
		return nil
	}
	return p.entries
}
