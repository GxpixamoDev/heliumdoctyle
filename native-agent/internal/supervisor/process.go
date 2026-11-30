package supervisor

import (
	"context"
	"errors"
	"fmt"

	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func command(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "SYSTEMD_COLORS=0"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w", filepath.Base(name), strings.TrimSpace(string(out)), err)
	}
	return string(out), nil
}
func commandAsUser(ctx context.Context, s *Server, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(s.uid), Gid: uint32(s.gid)}}
	cmd.Env = []string{"LC_ALL=C"}
	out, e := cmd.Output()
	return string(out), e
}
func (s *Server) unit() string { return "helium-" + s.ID + ".service" }
func (s *Server) fifo() string { return filepath.Join(RunDir, s.ID+".stdin") }
func (s *Server) prepare() error {
	path := s.fifo()
	err := syscall.Mkfifo(path, 0600)
	if err != nil && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeNamedPipe == 0 || st.Mode().Perm() != 0600 {
		return errors.New("unexpected stdin path")
	}
	return os.Chown(path, s.uid, s.gid)
}

func (s *Server) Status(ctx context.Context) (map[string]string, error) {
	properties := "LoadState,ActiveState,SubState,MainPID,NRestarts,Result,MemoryCurrent,CPUUsageNSec,TasksCurrent,ControlGroup,MemoryMax,ActiveEnterTimestampMonotonic,IOReadBytes,IOWriteBytes,IPIngressBytes,IPEgressBytes"
	out, err := command(ctx, "/usr/bin/systemctl", "show", "--property="+properties, s.unit())
	// systemctl show can return an error for a collected unit.
	if err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			result[k] = v
		}
	}
	if s.managed {
		result["Suspended"] = strconv.FormatBool(s.suspended)
		if usage, e := s.diskUsage(ctx); e == nil {
			result["DiskBytes"] = usage
		}
	}
	return result, nil
}

func (s *Server) start(ctx context.Context) error {
	state, err := s.Status(ctx)
	if err != nil {
		return err
	}
	if state["LoadState"] != "not-found" {
		_, err = command(ctx, "/usr/bin/systemctl", "start", s.unit())
		return err
	}
	if err = s.prepare(); err != nil {
		return err
	}
	dir := "helium-" + s.ID
	if s.managed {
		dir = "helium-data/" + s.ID
	}
	args := []string{"--quiet", "--collect", "--unit=" + s.unit(), "--service-type=exec", "--expand-environment=no"}
	properties := []string{
		"User=" + s.User, "Group=" + strconv.Itoa(s.gid), "StateDirectory=" + dir, "StateDirectoryMode=0700", "WorkingDirectory=/var/lib/" + dir,
		"Environment=HOME=/var/lib/" + dir, "TasksMax=" + strconv.Itoa(s.Tasks),
		"Restart=on-failure", "RestartSec=1s", "StartLimitIntervalSec=60s", "StartLimitBurst=4", "TimeoutStopSec=15s", "KillMode=control-group",
		"NoNewPrivileges=yes", "CapabilityBoundingSet=", "PrivateDevices=yes", "PrivateTmp=yes", "PrivateNetwork=yes", "ProtectSystem=strict", "ProtectHome=yes",
		"ProtectControlGroups=yes", "ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectProc=invisible", "RestrictSUIDSGID=yes", "RestrictNamespaces=yes", "UMask=0077",
		"IOAccounting=yes", "IPAccounting=yes", "StandardOutput=journal", "StandardError=journal",
	}
	if s.managed {
		properties = append(properties, s.resources.properties()...)
		if len(s.ports) > 0 {
			if err = s.ensureNetwork(ctx, s.ports); err != nil {
				return err
			}
			properties = append(properties, "JoinsNamespaceOf="+s.anchor(), "Requires="+s.anchor(), "After="+s.anchor())
		}
	} else {
		properties = append(properties, "MemoryMax="+strconv.Itoa(s.MemoryMiB)+"M", "MemorySwapMax=0", "CPUQuota="+strconv.Itoa(s.CPUPercent)+"%")
	}
	for _, p := range properties {
		args = append(args, "--property="+p)
	}
	args = append(args, "--", "/usr/local/bin/helium-agent", "workload", s.fifo())
	args = append(args, s.Argv...)
	_, err = command(ctx, "/usr/bin/systemd-run", args...)
	return err
}
func (s *Server) stop(ctx context.Context) error {
	st, err := s.Status(ctx)
	if err != nil || st["LoadState"] == "not-found" {
		return err
	}
	_, err = command(ctx, "/usr/bin/systemctl", "stop", s.unit())
	return err
}
func validLine(line string) bool {
	return len(line) > 0 && len(line) <= 4095 && !strings.ContainsAny(line, "\r\n\x00")
}
func (s *Server) Action(ctx context.Context, action, line string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.suspended && action != "stop" {
		return errors.New("server is suspended")
	}
	switch action {
	case "start":
		return s.start(ctx)
	case "stop":
		return s.stop(ctx)
	case "kill":
		// Queue the stop first so Restart=on-failure cannot relaunch the game.
		st, err := s.Status(ctx)
		if err != nil || st["LoadState"] == "not-found" || st["ActiveState"] == "inactive" {
			return err
		}
		if _, err = command(ctx, "/usr/bin/systemctl", "stop", "--no-block", s.unit()); err != nil {
			return err
		}
		if _, err = command(ctx, "/usr/bin/systemctl", "kill", "--signal=SIGKILL", s.unit()); err != nil {
			if after, checkErr := s.Status(ctx); checkErr != nil || (after["MainPID"] != "0" && after["LoadState"] != "not-found") {
				return err
			}
		}
		return nil
	case "restart":
		if err := s.stop(ctx); err != nil {
			return err
		}
		return s.start(ctx)
	case "console":
		if !validLine(line) {
			return errors.New("expected one console line of at most 4095 bytes")
		}
		st, err := s.Status(ctx)
		if err != nil {
			return err
		}
		if st["SubState"] != "running" {
			return errors.New("server is not running")
		}
		fd, err := syscall.Open(s.fifo(), syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer syscall.Close(fd)
		_, err = syscall.Write(fd, []byte(line+"\n"))
		return err
	}
	return errors.New("unknown lifecycle action")
}

// ExecWorkload runs inside the systemd sandbox. Keeping a writer on stdin also
// prevents spurious EOF when the API closes or its service restarts.
func ExecWorkload(pipe string, argv []string) error {
	if os.Geteuid() == 0 || len(argv) == 0 {
		return errors.New("workload requires a non-root identity and executable")
	}
	fd, err := syscall.Open(pipe, syscall.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if err = syscall.Dup2(fd, 0); err != nil {
		return err
	}
	if fd != 0 {
		syscall.Close(fd)
	}
	if argv[0] == "vanilla-java21" {
		argv, err = vanillaArgs(argv)
		if err != nil {
			return err
		}
	}
	return syscall.Exec(argv[0], argv, os.Environ())
}
