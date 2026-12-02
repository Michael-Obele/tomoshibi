package bridge

import (
	"bufio"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// gatewayKeyword selects "whatever this machine's default route points at".
// It exists because a container cannot name its own gateway: the address is
// different on every network, and Docker's host.docker.internal is a *route to*
// the host, not the gateway a published port is rewritten to.
const gatewayKeyword = "host-gateway"

// defaultGateway reads the IPv4 default route's gateway. Inside a container
// this is the address host-originated traffic arrives from, which is exactly
// the peer a published port presents.
func defaultGateway() (netip.Addr, bool) {
	const routeFile = "/proc/net/route"
	f, err := os.Open(routeFile)
	if err != nil {
		return netip.Addr{}, false
	}
	defer f.Close()
	return parseDefaultGateway(f)
}

// parseDefaultGateway is the /proc/net/route reader, split out so it can be
// tested without a container. Columns: Iface Destination Gateway Flags …
// addresses are little-endian hex, so 010012AC is 172.18.0.1.
func parseDefaultGateway(r io.Reader) (netip.Addr, bool) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 || fields[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 32)
		if err != nil || flags&0x2 == 0 { // RTF_GATEWAY
			continue
		}
		raw, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil || raw == 0 {
			continue
		}
		addr := netip.AddrFrom4([4]byte{byte(raw), byte(raw >> 8), byte(raw >> 16), byte(raw >> 24)})
		if !addr.IsValid() || addr.IsUnspecified() {
			continue
		}
		return addr, true
	}
	return netip.Addr{}, false
}
