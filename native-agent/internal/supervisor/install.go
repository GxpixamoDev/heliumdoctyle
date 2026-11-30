package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"helium.local/native-agent/internal/egg"
)

func (s *Server) installPath(ext string) string { return filepath.Join(bindings, s.ID+ext) }
func (s *Server) installUnit() string           { return "helium-install-" + s.ID + ".service" }
func (s *Server) readInstall() (egg.Result, error) {
	var j egg.Result
	b, e := os.ReadFile(s.installPath(".install"))
	if errors.Is(e, os.ErrNotExist) {
		return j, nil
	}
	if e == nil {
		e = json.Unmarshal(b, &j)
	}
	return j, e
}
func (s *Server) saveInstall(j egg.Result) error {
	b, e := json.Marshal(j)
	if e != nil {
		return e
	}
	p := s.installPath(".install")
	if e = os.WriteFile(p+".tmp", b, 0600); e != nil {
		return e
	}
	return os.Rename(p+".tmp", p)
}

// The installer unit remains loaded after success or failure. Preserve its outcome
// before acknowledging Panel, including across a gateway or supervisor restart.
func (s *Server) observeInstall(ctx context.Context) (egg.Result, error) {
	j, e := s.readInstall()
	if e != nil || j.State != "running" {
		return j, e
	}
	raw, e := command(ctx, "/usr/bin/systemctl", "show", s.installUnit(), "--property=ActiveState,SubState,LoadState,Result")
	if e != nil {
		return j, e
	}
	if strings.Contains(raw, "SubState=exited") && strings.Contains(raw, "Result=success") {
		j.State = "succeeded"
	} else if strings.Contains(raw, "ActiveState=failed") || strings.Contains(raw, "ActiveState=inactive") {
		j.State = "failed"
	} else {
		return j, nil
	}
	return j, s.saveInstall(j)
}
func (s *Server) beginInstall(ctx context.Context, r egg.Request) error {
	j, e := s.observeInstall(ctx)
	if e != nil {
		return e
	}
	if !r.Reinstall && j.Attempt != "" {
		return nil
	} // Retry of the original create request.
	if j.State == "running" || (j.Attempt != "" && !j.Reported) {
		return errors.New("installation already pending")
	}
	if e = s.ensureFileDirectory(filepath.Join("/var/lib/helium-data", s.ID)); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.suspended || !s.vanilla {
		return errors.New("server does not support installation")
	}
	if e = s.stop(ctx); e != nil {
		return e
	}
	if j.Attempt != "" {
		command(ctx, "/usr/bin/systemctl", "stop", s.installUnit())
		command(ctx, "/usr/bin/systemctl", "reset-failed", s.installUnit())
	}
	j = egg.Result{Attempt: rand.Text(), State: "running", Reinstall: r.Reinstall, Start: r.Start}
	if e = s.saveInstall(j); e != nil {
		return e
	}
	if e = os.WriteFile(s.installPath(".install-log"), []byte("Preparing native Vanilla installation\n"), 0600); e == nil {
		e = r.Validate()
	}
	if e == nil {
		e = os.WriteFile(s.installPath(".script"), []byte(r.Script.Script), 0644)
	}
	// The source file is supervisor-managed. Make the read-only bind readable by the installer UID despite the service umask.
	if e == nil {
		e = os.Chmod(s.installPath(".script"), 0644)
	}
	if e == nil {
		e = s.runInstallUnit(ctx, r)
	}
	if e != nil {
		logFile, err := os.OpenFile(s.installPath(".install-log"), os.O_APPEND|os.O_WRONLY, 0600)
		if err == nil {
			fmt.Fprintln(logFile, e)
			logFile.Close()
		}
		j.State = "failed"
		return s.saveInstall(j)
	}
	return nil
}
func (s *Server) runInstallUnit(ctx context.Context, r egg.Request) error {
	args := []string{"--quiet", "--unit=" + s.installUnit(), "--service-type=exec", "--expand-environment=no", "--setenv=PATH=/bin", "--setenv=HOME=/mnt/server", "--setenv=VANILLA_VERSION=" + r.Version, "--setenv=SERVER_JARFILE=" + r.Jar}
	for _, p := range []string{
		"User=" + s.User, "Group=" + strconv.Itoa(s.gid), "RootDirectory=/usr/local/lib/helium-installer", "WorkingDirectory=/mnt/server",
		"TemporaryFileSystem=/mnt/server:size=192M,mode=1777", "BindPaths=/var/lib/helium-data/" + s.ID + ":/target", "ReadWritePaths=/target /mnt/server",
		"BindReadOnlyPaths=" + s.installPath(".script") + ":/install.sh", "BindReadOnlyPaths=/etc/resolv.conf:/etc/resolv.conf",
		"ProtectSystem=strict", "MountAPIVFS=no", "PrivateDevices=yes", "ProtectHome=yes", "NoNewPrivileges=yes", "CapabilityBoundingSet=", "RestrictNamespaces=yes", "RestrictSUIDSGID=yes",
		"ProtectKernelModules=yes", "ProtectKernelTunables=yes", "ProtectControlGroups=yes", "ProtectProc=invisible", "RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		"MemoryMax=320M", "CPUQuota=100%", "TasksMax=32", "UMask=0077", "RuntimeMaxSec=70min", "RemainAfterExit=yes",
		"StandardOutput=append:" + s.installPath(".install-log"), "StandardError=inherit",
	} {
		args = append(args, "--property="+p)
	}
	_, e := command(ctx, "/usr/bin/systemd-run", append(args, "--", "/bin/ash", "/run-install")...)
	return e
}
func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	s.installMu.Lock()
	defer s.installMu.Unlock()
	var err error
	switch r.Method {
	case "POST":
		var req egg.Request
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		d.DisallowUnknownFields()
		if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid installation request", 400)
			return
		}
		err = s.beginInstall(r.Context(), req)
	case "GET":
		var j egg.Result
		j, err = s.observeInstall(r.Context())
		if err == nil {
			json.NewEncoder(w).Encode(j)
			return
		}
	case "PUT":
		var j egg.Result
		j, err = s.observeInstall(r.Context())
		if err == nil {
			if j.Attempt == "" || j.Attempt != r.URL.Query().Get("attempt") || j.State == "running" {
				http.Error(w, "installation changed", 409)
				return
			}
			j.Reported = true
			err = s.saveInstall(j)
		}
	default:
		http.Error(w, "invalid method", 405)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	w.WriteHeader(204)
}
