//go:build !wasip1 && !windows

package wnetruntime

import (
	"net/netip"

	"github.com/egdaemon/wasinet/wasinet/internal/langx"
	"golang.org/x/sys/unix"
)

// prefix6 represents ipv4 prefixes as ipv4 mapped ipv6 (10.0.0.0/8 -> ::ffff:10.0.0.0/104).
func prefix6(p netip.Prefix) netip.Prefix {
	if !p.IsValid() || !p.Addr().Is4() {
		return p
	}

	return netip.PrefixFrom(netip.AddrFrom16(p.Addr().As16()), p.Bits()+96)
}

// Rule matches the addresses within a prefix on a single port, or on every port when Port is 0.
type Rule struct {
	netip.Prefix
	Port uint16
}

func (t Rule) matches(addr netip.Addr, port uint16) bool {
	return t.Contains(addr) && (t.Port == 0 || t.Port == port)
}

// Firewall enforces allow-then-block restriction shared by every
// Socket implementation in this package: an address matching Allow is always
// permitted; otherwise an address matching Block is rejected.
//
// Every address is matched as ipv6, ipv4 being its mapped range
// (::ffff:0.0.0.0/96), so an address has a single representation. Build one with
// NewFirewall: its options convert the prefixes, an ipv4 prefix never matches.
type Firewall struct {
	Allow []Rule
	Block []Rule
}

// FirewallOption configures a Firewall via NewFirewall.
type FirewallOption func(*Firewall)

// FirewallOptionAllow appends cidrs to the firewall's allow list.
func FirewallOptionAllow(cidrs ...netip.Prefix) FirewallOption {
	return func(f *Firewall) {
		for _, cidr := range cidrs {
			f.Allow = append(f.Allow, Rule{Prefix: prefix6(cidr)})
		}
	}
}

// FirewallOptionBlock appends cidrs to the firewall's block list.
func FirewallOptionBlock(cidrs ...netip.Prefix) FirewallOption {
	return func(f *Firewall) {
		for _, cidr := range cidrs {
			f.Block = append(f.Block, Rule{Prefix: prefix6(cidr)})
		}
	}
}

// OptionFirewallPunch permits a single address and port regardless of the
// firewall's block list. every other port of the address remains restricted,
// unless the port is 0, which permits all of them.
func OptionFirewallPunch(addr netip.AddrPort) FirewallOption {
	return func(f *Firewall) {
		f.Allow = append(f.Allow, Rule{
			Prefix: prefix6(netip.PrefixFrom(addr.Addr(), addr.Addr().BitLen())),
			Port:   addr.Port(),
		})
	}
}

// NewFirewall builds a Firewall from opts, applied in order. With no opts
// the result is unrestricted: every address is permitted.
func NewFirewall(opts ...FirewallOption) Firewall {
	return langx.Clone(Firewall{}, opts...)
}

// UnrestrictedFirewall permits every address unless narrowed via opts.
func UnrestrictedFirewall(opts ...FirewallOption) Firewall {
	return NewFirewall(opts...)
}

// PublicFirewall restricts to public IP address space, blocking private,
// loopback, link-local, and multicast ranges by default. opts are applied
// afterwards and can widen or narrow the defaults.
func PublicFirewall(opts ...FirewallOption) Firewall {
	return NewFirewall(append([]FirewallOption{FirewallOptionBlock(PrivatePrefixes()...)}, opts...)...)
}

func (t Firewall) restricted(sa unix.Sockaddr) error {
	addr, ok := sockaddrAddr(sa)
	if !ok {
		return nil
	}

	port, err := sockaddrPort(sa)
	if err != nil {
		return err
	}

	addr = netip.AddrFrom16(addr.As16())

	for _, r := range t.Allow {
		if r.matches(addr, uint16(port)) {
			return nil
		}
	}

	for _, r := range t.Block {
		if r.matches(addr, uint16(port)) {
			return unix.EACCES
		}
	}

	return nil
}
