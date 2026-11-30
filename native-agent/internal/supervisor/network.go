package supervisor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

func allocations(mappings map[string][]int) ([]netip.AddrPort, error) {
	var out []netip.AddrPort
	for ip, ports := range mappings {
		if len(ports) == 0 {
			continue
		}
		a, e := netip.ParseAddr(ip)
		if e != nil || a.Zone() != "" || a.IsMulticast() {
			return nil, errors.New("allocation must be a local unicast address")
		}
		for _, port := range ports {
			if port < 1024 || port > 65535 {
				return nil, errors.New("allocation port outside unprivileged range")
			}
			out = append(out, netip.AddrPortFrom(a.Unmap(), uint16(port)))
		}
	}
	slices.SortFunc(out, func(a, b netip.AddrPort) int { return a.Compare(b) })
	out = slices.Compact(out)
	if len(out) > 128 {
		return nil, errors.New("too many native allocations")
	}
	return out, nil
}
func (s *Server) anchor() string { return "helium-net-" + s.ID + ".service" }
func (s *Server) portUnit(p netip.AddrPort) string {
	h := sha256.Sum256([]byte(p.String()))
	return fmt.Sprintf("helium-port-%s-%x", s.ID, h[:8])
}
func unitActive(ctx context.Context, unit string) bool {
	out, _ := command(ctx, "/usr/bin/systemctl", "is-active", unit)
	return strings.TrimSpace(out) == "active"
}
func stopUnit(ctx context.Context, unit string) error {
	out, e := command(ctx, "/usr/bin/systemctl", "show", "-p", "LoadState", "--value", unit)
	if e != nil {
		return e
	}
	if strings.TrimSpace(out) == "not-found" {
		return nil
	}
	_, e = command(ctx, "/usr/bin/systemctl", "stop", unit)
	return e
}
func (s *Server) ensureNetwork(ctx context.Context, ports []netip.AddrPort) error {
	if len(ports) == 0 {
		return nil
	}
	if !unitActive(ctx, s.anchor()) {
		_, e := command(ctx, "/usr/bin/systemd-run", "--quiet", "--collect", "--unit="+s.anchor(), "--service-type=exec", "-p", "PrivateNetwork=yes", "-p", "DynamicUser=yes", "-p", "NoNewPrivileges=yes", "-p", "CapabilityBoundingSet=", "--", "/usr/bin/sleep", "infinity")
		if e != nil {
			return e
		}
	}
	for _, p := range ports {
		unit := s.portUnit(p)
		if unitActive(ctx, unit+".socket") {
			continue
		}
		_, e := command(ctx, "/usr/bin/systemd-run", "--quiet", "--collect", "--unit="+unit, "--socket-property=ListenStream="+p.String(), "--socket-property=ListenDatagram="+p.String(), "--socket-property=BindIPv6Only=ipv6-only", "--property=JoinsNamespaceOf="+s.anchor(), "--property=After="+s.anchor(), "--property=BindsTo="+s.anchor(), "--property=DynamicUser=yes", "--property=PrivateNetwork=yes", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=", "--property=ProtectSystem=strict", "--property=ProtectHome=yes", "--property=PrivateDevices=yes", "--property=MemoryMax=96M", "--property=TasksMax=64", "--", "/usr/local/bin/helium-agent", "relay", strconv.Itoa(int(p.Port())))
		if e != nil {
			return e
		}
	}
	return nil
}
func (s *Server) removePorts(ctx context.Context, old, keep []netip.AddrPort) error {
	for _, p := range old {
		if slices.Contains(keep, p) {
			continue
		}
		unit := s.portUnit(p)
		if e := stopUnit(ctx, unit+".socket"); e != nil {
			return e
		}
		if e := stopUnit(ctx, unit+".service"); e != nil {
			return e
		}
	}
	return nil
}
