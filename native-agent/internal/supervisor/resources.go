package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const dataDir = "/var/lib/helium-data"

type build struct {
	Memory  int    `json:"memory"`
	CPU     int    `json:"cpu"`
	Swap    int    `json:"swap,omitempty"`
	Disk    int    `json:"disk,omitempty"`
	IO      int    `json:"io,omitempty"`
	Threads string `json:"threads,omitempty"`
}

var cpuList = regexp.MustCompile(`^[0-9]+(-[0-9]+)?(,[0-9]+(-[0-9]+)?)*$`)

func (b build) normalize(p Profile) (build, error) {
	if b.Memory == 0 {
		b.Memory = p.MemoryMiB
	}
	if b.CPU == 0 {
		b.CPU = p.CPUPercent
	}
	if b.IO == 0 {
		b.IO = 100
	}
	if b.Memory < 1 || b.Memory > p.MemoryMiB || b.CPU < 1 || b.CPU > p.CPUPercent || b.Swap < -1 || b.Swap > 1048576 || b.Disk < 0 || b.Disk > 1<<30 || b.IO < 1 || b.IO > 10000 || len(b.Threads) > 128 || (b.Threads != "" && !cpuList.MatchString(b.Threads)) {
		return b, errors.New("requested resources outside node bounds")
	}
	return b, nil
}
func (b build) properties() []string {
	swap := fmt.Sprintf("%dM", b.Swap)
	if b.Swap == -1 {
		swap = "infinity"
	}
	return []string{fmt.Sprintf("MemoryMax=%dM", b.Memory), "MemorySwapMax=" + swap, fmt.Sprintf("CPUQuota=%d%%", b.CPU), fmt.Sprintf("IOWeight=%d", b.IO), "AllowedCPUs=" + strings.ReplaceAll(b.Threads, ",", " ")}
}
func (s *Server) quota(ctx context.Context, mb int) error {
	// Require the data directory itself to be a quota-enabled mount. Running this
	// against a parent filesystem could change an account's unrelated quota.
	if _, e := command(ctx, "/usr/bin/mountpoint", "-q", dataDir); e != nil {
		return errors.New("positive disk limits require a quota-enabled data mount")
	}
	_, e := command(ctx, "/usr/sbin/setquota", "-u", strconv.Itoa(s.uid), "0", strconv.FormatInt(int64(mb)*1024, 10), "0", "0", dataDir)
	return e
}
func (s *Server) applyBuild(ctx context.Context, old, next build) error {
	if next.Disk != old.Disk {
		if e := s.quota(ctx, next.Disk); e != nil {
			return e
		}
	}
	if unitActive(ctx, s.unit()) && old != next {
		args := append([]string{"set-property", "--runtime", s.unit()}, next.properties()...)
		if _, e := command(ctx, "/usr/bin/systemctl", args...); e != nil {
			command(ctx, "/usr/bin/systemctl", append([]string{"set-property", "--runtime", s.unit()}, old.properties()...)...)
			if old.Disk != next.Disk {
				s.quota(ctx, old.Disk)
			}
			return e
		}
	}
	return nil
}
func (s *Server) reconcile(ctx context.Context, old, next assignment) error {
	if e := s.ensureNetwork(ctx, next.Ports); e != nil {
		s.removePorts(ctx, next.Ports, old.Ports)
		if len(old.Ports) == 0 {
			stopUnit(ctx, s.anchor())
		}
		return e
	}
	if e := s.applyBuild(ctx, old.build, next.build); e != nil {
		s.removePorts(ctx, next.Ports, old.Ports)
		if len(old.Ports) == 0 {
			stopUnit(ctx, s.anchor())
		}
		return e
	}
	if e := s.removePorts(ctx, old.Ports, next.Ports); e != nil {
		return errors.Join(e, s.ensureNetwork(ctx, old.Ports), s.removePorts(ctx, next.Ports, old.Ports), s.applyBuild(ctx, next.build, old.build))
	}
	if len(next.Ports) == 0 && len(old.Ports) > 0 {
		if e := stopUnit(ctx, s.anchor()); e != nil {
			return errors.Join(e, s.ensureNetwork(ctx, old.Ports), s.applyBuild(ctx, next.build, old.build))
		}
	}
	return nil
}
func (s *Server) assign(a assignment) {
	s.resources = a.build
	s.MemoryMiB = a.Memory
	s.CPUPercent = a.CPU
	s.ports = slices.Clone(a.Ports)
	s.suspended = a.Suspended
	s.runtimeImage = a.Runtime
}
func (s *Server) diskUsage(ctx context.Context) (string, error) {
	out, e := commandAsUser(ctx, s, "/usr/bin/du", "--one-file-system", "--summarize", "--apparent-size", "--block-size=1", dataDir+"/"+s.ID)
	if e != nil {
		if _, err := os.Stat(dataDir + "/" + s.ID); os.IsNotExist(err) {
			return "0", nil
		}
		return "", e
	}
	words := strings.Fields(out)
	if len(words) == 0 {
		return "", errors.New("empty disk measurement")
	}
	return words[0], nil
}
func collide(a, b netip.AddrPort) bool {
	return a.Port() == b.Port() && (a.Addr() == b.Addr() || (a.Addr().Is4() == b.Addr().Is4() && (a.Addr().IsUnspecified() || b.Addr().IsUnspecified())))
}
