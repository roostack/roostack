package labnet

import (
	"encoding/hex"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// HomeAddress is one of this server's private IPv4 addresses, and the
// network interface it's on.
type HomeAddress struct{ Iface, IP string }

// HomeAddresses are this server's private IPv4 addresses, on its real
// network interfaces (not WireGuard, Podman's or other virtual ones): where
// another server on the same network reaches it (join codes, direct links).
func HomeAddresses() []HomeAddress {
	ifaces, _ := net.Interfaces()
	var out []HomeAddress
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || virtualIface(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && ipn.IP.IsPrivate() {
				out = append(out, HomeAddress{Iface: ifc.Name, IP: ipn.IP.String()})
			}
		}
	}
	return out
}

// virtualIface reports interfaces that aren't a way onto the network:
// Roostack's WireGuard links, and container and VM bridges.
func virtualIface(name string) bool {
	for _, p := range []string{"roostack", "wg", "podman", "veth", "docker", "br-", "cni", "virbr", "tun", "tap"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// HomeNetworks are the networks this server's home addresses are on
// (HomeAddresses), such as 192.168.1.0/24: what a device on the lab's VPN
// reaches when it's allowed the home network (SPEC.md §10.11).
func HomeNetworks() []netip.Prefix {
	ifaces, _ := net.Interfaces()
	var out []netip.Prefix
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || virtualIface(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || !ipn.IP.IsPrivate() {
				continue
			}
			if p, err := netip.ParsePrefix(ipn.String()); err == nil && !slices.Contains(out, p.Masked()) {
				out = append(out, p.Masked())
			}
		}
	}
	return out
}

// HomeAddresses6 are this server's IPv6 addresses on its home networks:
// unique local addresses (fc00::/7), which a router's IPv6 DNS setting
// can name and the firewall counts as home (trust.HomeRanges), for
// Roostack's own DNS server (SPEC.md §6.5.3).
func HomeAddresses6() []string {
	ifaces, _ := net.Interfaces()
	var out []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || virtualIface(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() == nil && ipn.IP.IsPrivate() {
				out = append(out, ipn.IP.String())
			}
		}
	}
	return out
}

// HasPublicIPv4 reports whether one of this server's real network
// interfaces has a public IPv4 address: a cloud server, which never
// serves its private routes at home whatever the Owner says (SPEC.md
// §10.5, "Serving directly"), since its provider's private network may be
// shared with other customers. As public.DetectNetwork, IPv6 isn't
// counted.
func HasPublicIPv4() bool {
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || virtualIface(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(ipn.IP); ok && isPublic4(ip.Unmap()) {
					return true
				}
			}
		}
	}
	return false
}

// isPublic4 reports whether a is a public IPv4 address: not a home,
// loopback, link-local or carrier-grade NAT one.
func isPublic4(a netip.Addr) bool {
	return a.Is4() && a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// RouteFile is the kernel's IPv4 routing table (tests replace it).
var RouteFile = "/proc/net/route"

// Gateways are the home addresses of the routers this server's IPv4
// default routes go through, on its real network interfaces: the home
// server's private sites count them as outside (SPEC.md §10.5, "Serving
// directly"), since some routers pass port-forwarded visitors on from
// their own address.
func Gateways() []string {
	data, err := os.ReadFile(RouteFile)
	if err != nil {
		return nil
	}
	return gatewaysIn(string(data))
}

// gatewaysIn reads /proc/net/route's default routes' gateways (in hex,
// in the machine's byte order, which is little-endian on every
// architecture Roostack runs on).
func gatewaysIn(table string) []string {
	var out []string
	for _, line := range strings.Split(table, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "00000000" || virtualIface(f[0]) {
			continue
		}
		b, err := hex.DecodeString(f[2])
		if err != nil || len(b) != 4 {
			continue
		}
		a := netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]})
		if a.IsPrivate() && !slices.Contains(out, a.String()) {
			out = append(out, a.String())
		}
	}
	return out
}
