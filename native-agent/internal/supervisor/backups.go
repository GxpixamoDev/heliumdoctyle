package supervisor

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type backupRequest struct {
	Adapter  string         `json:"adapter"`
	UUID     string         `json:"uuid"`
	Ignore   string         `json:"ignore"`
	Config   map[string]any `json:"pelican_config"`
	Truncate bool           `json:"truncate_directory"`
	Source   string         `json:"source_server"`
	URL      string         `json:"download_url"`
}
type backupJob struct {
	UUID, Attempt, Operation, State, Checksum string
	Size                                      int64
	StagedDevice, StagedInode                 uint64
}

func archiveDir(id string) string { return filepath.Join(bindings, "backups", id) }
func jobPath(id string) string    { return filepath.Join(bindings, id+".backup-job") }
func atomicJSON(p string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(p), ".helium-meta-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), p)
}
func readBackupJob(id string) (j backupJob, e error) {
	b, e := os.ReadFile(jobPath(id))
	if errors.Is(e, fs.ErrNotExist) {
		return j, nil
	}
	if e != nil {
		return j, e
	}
	e = json.Unmarshal(b, &j)
	return
}
func (s *Server) tenantCommand(ctx context.Context, dir, exe string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin", "HOME=" + dir}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(s.uid), Gid: uint32(s.gid)}, Pdeathsig: syscall.SIGKILL}
	return cmd
}
func (s *Server) createArchive(ctx context.Context, r backupRequest, j *backupJob) error {
	dir := archiveDir(s.ID)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	name := filepath.Join(dir, j.UUID+".tar.gz")
	if _, e := os.Stat(name); e == nil {
		return fs.ErrExist
	} else if !errors.Is(e, fs.ErrNotExist) {
		return e
	}
	data := filepath.Join(dataDir, s.ID)
	if e := s.ensureFileDirectory(data); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, j.UUID+".partial-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	hash := sha256.New()
	cmd := s.tenantCommand(ctx, data, "/usr/local/bin/helium-agent", "archive-worker", "archive", r.Ignore)
	cmd.Stdout = io.MultiWriter(f, hash)
	if e = cmd.Run(); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if r.Config != nil {
		if e = atomicJSON(filepath.Join(dir, j.UUID+".config.json"), r.Config); e != nil {
			return e
		}
	}
	if e = os.Rename(f.Name(), name); e != nil {
		return e
	}
	j.Size = st.Size()
	j.Checksum = hex.EncodeToString(hash.Sum(nil))
	return nil
}
func (s *Server) restoreArchive(ctx context.Context, r backupRequest, j *backupJob) error {
	source := r.Source
	if source == "" {
		source = s.ID
	}
	archive, e := os.Open(filepath.Join(archiveDir(source), j.UUID+".tar.gz"))
	if e != nil {
		return e
	}
	defer archive.Close()
	data := filepath.Join(dataDir, s.ID)
	if e = s.ensureFileDirectory(data); e != nil {
		return e
	}
	if e = s.Action(ctx, "stop", ""); e != nil {
		return e
	}
	stage := filepath.Join(dataDir, ".restore-"+s.ID)
	if e = os.Mkdir(stage, 0700); e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	if e = os.Chown(stage, s.uid, s.gid); e != nil {
		return e
	}
	if !r.Truncate {
		cmd := s.tenantCommand(ctx, stage, "/usr/bin/cp", "-a", "--no-preserve=ownership", "--", data+"/.", ".")
		if e = cmd.Run(); e != nil {
			return e
		}
	}
	cmd := s.tenantCommand(ctx, stage, "/usr/local/bin/helium-agent", "archive-worker", "extract", "")
	cmd.Stdin = archive
	if e = cmd.Run(); e != nil {
		return e
	}
	st, e := os.Lstat(stage)
	if e != nil {
		return e
	}
	stat := st.Sys().(*syscall.Stat_t)
	j.StagedDevice, j.StagedInode = uint64(stat.Dev), stat.Ino
	if e = atomicJSON(jobPath(s.ID), j); e != nil {
		return e
	}
	return unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, data, unix.RENAME_EXCHANGE)
}
func (s *Server) beginBackup(w http.ResponseWriter, r *http.Request) {
	var spec backupRequest
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	d.DisallowUnknownFields()
	if d.Decode(&spec) != nil || d.Decode(new(any)) != io.EOF || spec.Adapter != "wings" || len(spec.Ignore) > 32768 || (spec.Source != "" && !uuid.MatchString(spec.Source)) {
		http.Error(w, "unsupported backup request", 422)
		return
	}
	operation := "create"
	id := spec.UUID
	if r.PathValue("bid") != "" {
		operation = "restore"
		id = r.PathValue("bid")
	}
	if !uuid.MatchString(id) || (operation == "create" && spec.Source != "") {
		http.Error(w, "invalid backup id", 400)
		return
	}
	if !s.activity.TryLock() {
		http.Error(w, "server is busy", 409)
		return
	}
	j, e := readBackupJob(s.ID)
	if e != nil || j.State != "" || s.suspended {
		s.activity.Unlock()
		http.Error(w, "operation pending or unavailable", 409)
		return
	}
	if s.vanilla {
		result, err := s.observeInstall(r.Context())
		if err != nil || result.State == "running" {
			s.activity.Unlock()
			http.Error(w, "installer active", 409)
			return
		}
	}
	j = backupJob{UUID: id, Attempt: rand.Text(), Operation: operation, State: "running"}
	if e = atomicJSON(jobPath(s.ID), j); e != nil {
		s.activity.Unlock()
		http.Error(w, "cannot persist job", 500)
		return
	}
	go func() {
		defer s.activity.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
		defer cancel()
		var err error
		if operation == "create" {
			err = s.createArchive(ctx, spec, &j)
		} else {
			err = s.restoreArchive(ctx, spec, &j)
		}
		j.State = "succeeded"
		if err != nil {
			j.State = "failed"
			log.Printf("backup %s %s: %v", j.UUID, operation, err)
		}
		if err = atomicJSON(jobPath(s.ID), j); err != nil {
			log.Printf("saving backup result: %v", err)
		}
	}()
	w.WriteHeader(http.StatusAccepted)
}
func (m *managed) backupRoutes(inner *http.ServeMux) {
	begin := func(w http.ResponseWriter, r *http.Request) {
		s := m.active[r.PathValue("id")]
		if s == nil {
			http.NotFound(w, r)
			return
		}
		s.beginBackup(w, r)
	}
	inner.HandleFunc("POST /servers/{id}/backup", begin)
	inner.HandleFunc("POST /servers/{id}/backup/{bid}/restore", begin)
	inner.HandleFunc("GET /servers/{id}/backup-job", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if m.active[id] == nil {
			http.NotFound(w, r)
			return
		}
		j, e := readBackupJob(id)
		if e != nil {
			http.Error(w, "cannot read job", 500)
			return
		}
		json.NewEncoder(w).Encode(j)
	})
	inner.HandleFunc("DELETE /servers/{id}/backup-job", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if m.active[id] == nil {
			http.NotFound(w, r)
			return
		}
		j, e := readBackupJob(id)
		if e != nil || j.State == "running" || j.Attempt == "" || j.Attempt != r.URL.Query().Get("attempt") {
			http.Error(w, "stale acknowledgement", 409)
			return
		}
		if e = os.Remove(jobPath(id)); e != nil {
			http.Error(w, "acknowledgement failed", 500)
			return
		}
		w.WriteHeader(204)
	})
	inner.HandleFunc("/backups/{id}/{bid}", func(w http.ResponseWriter, r *http.Request) {
		id, bid := r.PathValue("id"), r.PathValue("bid")
		if !uuid.MatchString(id) || !uuid.MatchString(bid) {
			http.NotFound(w, r)
			return
		}
		base := filepath.Join(archiveDir(id), bid)
		switch r.Method {
		case "GET":
			f, e := os.Open(base + ".tar.gz")
			if e != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()
			st, e := f.Stat()
			if e != nil {
				http.Error(w, "unavailable", 500)
				return
			}
			http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Hour))
			w.Header().Set("Content-Type", "application/gzip")
			http.ServeContent(w, r, bid+".tar.gz", st.ModTime(), f)
		case "DELETE":
			for _, ext := range []string{".tar.gz", ".config.json"} {
				if e := os.Remove(base + ext); e != nil && !errors.Is(e, fs.ErrNotExist) {
					http.Error(w, "delete failed", 500)
					return
				}
			}
			w.WriteHeader(204)
		default:
			http.Error(w, "invalid method", 405)
		}
	})
}

// Resolve interrupted jobs before accepting new requests. Atomic publication leaves
// either the original world or the restored world as the active server directory.
func (s *Server) recoverBackup() error {
	j, e := readBackupJob(s.ID)
	if e != nil || j.State != "running" {
		return e
	}
	if !uuid.MatchString(j.UUID) {
		return fmt.Errorf("invalid persisted backup UUID")
	}
	if e = os.RemoveAll(filepath.Join(dataDir, ".restore-"+s.ID)); e != nil {
		return e
	}
	files, e := filepath.Glob(filepath.Join(archiveDir(s.ID), j.UUID+".partial-*"))
	if e != nil {
		return e
	}
	for _, p := range files {
		if e = os.Remove(p); e != nil {
			return e
		}
	}
	j.State = "failed"
	if j.Operation == "restore" && j.StagedInode != 0 {
		st, e := os.Lstat(filepath.Join(dataDir, s.ID))
		if e != nil {
			return e
		}
		stat := st.Sys().(*syscall.Stat_t)
		if uint64(stat.Dev) == j.StagedDevice && stat.Ino == j.StagedInode {
			j.State = "succeeded"
		}
	}
	if j.Operation == "create" {
		f, e := os.Open(filepath.Join(archiveDir(s.ID), j.UUID+".tar.gz"))
		if e == nil {
			defer f.Close()
			h := sha256.New()
			j.Size, e = io.Copy(h, f)
			if e != nil {
				return e
			}
			j.Checksum = hex.EncodeToString(h.Sum(nil))
			j.State = "succeeded"
		}
	}
	return atomicJSON(jobPath(s.ID), j)
}
