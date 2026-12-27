package egvm

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/egdaemon/wasinet/wasinet/wnetruntime"
	"github.com/stretchr/testify/require"
)

func TestNftables(t *testing.T) {
	const discovery = "icmpv6 type { nd-router-solicit, nd-neighbor-solicit, nd-neighbor-advert } accept"

	// reach returns the rules of the ruleset's reach chain, in order.
	reach := func(t *testing.T, fw wnetruntime.Firewall) []string {
		var (
			rules []string
		)

		_, chain, ok := strings.Cut(nftables(fw), "chain reach {\n")
		require.True(t, ok)
		chain, _, ok = strings.Cut(chain, "\t}\n")
		require.True(t, ok)
		for _, line := range strings.Split(strings.TrimSpace(chain), "\n") {
			rules = append(rules, strings.TrimSpace(line))
		}
		return rules
	}

	t.Run("accepts neighbor discovery before dropping the blocked prefixes", func(t *testing.T) {
		rules := reach(t, wnetruntime.NewFirewall(wnetruntime.FirewallOptionBlock(wnetruntime.PrivatePrefixes()...)))
		require.Equal(t, "meta l4proto { tcp, udp } th dport 53 accept", rules[0])
		require.Equal(t, discovery, rules[1])
		require.Contains(t, rules[len(rules)-1], "ip6 daddr {")
		require.Contains(t, rules[len(rules)-1], "fe80::/10")
		require.Contains(t, rules[len(rules)-1], "ff00::/8")
		require.True(t, strings.HasSuffix(rules[len(rules)-1], " drop"))
	})

	t.Run("accepts no other icmpv6", func(t *testing.T) {
		for _, rule := range reach(t, wnetruntime.NewFirewall(wnetruntime.FirewallOptionBlock(wnetruntime.PrivatePrefixes()...))) {
			if strings.HasPrefix(rule, "icmpv6") {
				require.Equal(t, discovery, rule)
			}
		}
	})

	t.Run("accepts the allowed prefixes before dropping the blocked ones", func(t *testing.T) {
		rules := reach(t, wnetruntime.NewFirewall(
			wnetruntime.FirewallOptionAllow(netip.MustParsePrefix("10.1.0.0/16")),
			wnetruntime.FirewallOptionBlock(netip.MustParsePrefix("10.0.0.0/8")),
		))
		require.Equal(t, []string{
			"meta l4proto { tcp, udp } th dport 53 accept",
			discovery,
			"ip daddr { 10.1.0.0/16 } accept",
			"ip daddr { 10.0.0.0/8 } drop",
		}, rules)
	})

	t.Run("drops the private ipv4 prefixes as ipv4", func(t *testing.T) {
		rules := reach(t, wnetruntime.PublicFirewall())
		require.Len(t, rules, 4)
		require.True(t, strings.HasPrefix(rules[2], "ip daddr {"))
		require.Contains(t, rules[2], "10.0.0.0/8")
		require.Contains(t, rules[2], "192.168.0.0/16")
		require.True(t, strings.HasSuffix(rules[2], " drop"))
		require.NotContains(t, rules[3], "::ffff:")
	})
}
