// File workers run without supervisor credentials. os.Root confines path resolution;
// mutations use a pinned parent directory and a validated single-component name.
package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type fileRequest struct {
	Operation, Path, Name string
	Edits                 []fileEdit
	Files                 []string
	Exclusive             bool
	VerifyEOF             bool
	Existing              bool
	Size                  int64
}

func virtualPath(s string) (string, error) {
	if len(s) > 4096 || strings.ContainsAny(s, "\x00\\") {
		return "", fs.ErrInvalid
	}
	for _, p := range strings.Split(s, "/") {
		if p == ".." {
			return "", fs.ErrInvalid
		}
	}
	return path.Clean(strings.TrimLeft(s, "/")), nil
}
func childName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}
func parents(root *os.Root, p string) error {
	if p == "." {
		return nil
	}
	if err := parents(root, path.Dir(p)); err != nil {
		return err
	}
	err := root.Mkdir(p, 0700)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	return err
}
func pinned(root *os.Root, p string) (*os.File, string, error) {
	if !childName(path.Base(p)) {
		return nil, "", fs.ErrInvalid
	}
	d, err := root.OpenFile(path.Dir(p), syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, "", err
	}
	return d, fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), path.Base(p)), nil
}
func fileStatus(err error) int {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 404
	case errors.Is(err, fs.ErrPermission):
		return 403
	case errors.Is(err, fs.ErrInvalid), errors.Is(err, fs.ErrExist), errors.Is(err, io.ErrUnexpectedEOF):
		return 400
	default:
		return 409
	}
}
func workerResponse(status int, size int64) { fmt.Fprintf(os.Stdout, "%d %d\n", status, size) }
func FileWorker(raw string) error {
	if os.Geteuid() == 0 {
		return errors.New("file worker requires a workload account")
	}
	var q fileRequest
	if err := json.Unmarshal([]byte(raw), &q); err != nil {
		return err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer root.Close()
	p, err := virtualPath(q.Path)
	if err == nil {
		err = operate(root, p, q)
	}
	if err != nil {
		if q.Exclusive && errors.Is(err, fs.ErrExist) {
			err = fs.ErrPermission
		}
		workerResponse(fileStatus(err), 0)
	}
	return nil
}
func operate(root *os.Root, p string, q fileRequest) error {
	switch q.Operation {
	case "compress", "decompress":
		return archiveFiles(root, p, q)
	case "list-directory":
		return listDirectory(root, p)
	case "copy":
		if err := copyRegular(root, p); err != nil {
			return err
		}
	case "rename", "chmod":
		if err := editFiles(root, p, q); err != nil {
			return err
		}
	case "contents":
		f, err := root.OpenFile(p, syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fs.ErrInvalid
		}
		workerResponse(200, st.Size())
		_, _ = io.CopyN(os.Stdout, f, st.Size())
		return nil
	case "write":
		if err := writeFile(root, p, q, os.Stdin); err != nil {
			return err
		}
	case "create-directory":
		name, err := virtualPath(q.Name)
		if err != nil || name == "." {
			return fs.ErrInvalid
		}
		dest := path.Join(p, name)
		if err := parents(root, path.Dir(dest)); err != nil {
			return err
		}
		if err := root.Mkdir(dest, 0700); err != nil {
			return err
		}
	case "delete":
		for _, name := range q.Files {
			if !childName(name) {
				return fs.ErrInvalid
			}
		}
		for _, name := range q.Files {
			d, target, err := pinned(root, path.Join(p, name))
			if err != nil {
				return err
			}
			err = os.RemoveAll(target)
			d.Close()
			if err != nil {
				return err
			}
		}
	default:
		return fs.ErrInvalid
	}
	workerResponse(204, 0)
	return nil
}
func listDirectory(root *os.Root, p string) error {
	dir, err := root.OpenFile(p, syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(10001)
	if err != nil && err != io.EOF {
		return err
	}
	if len(entries) > 10000 {
		return fs.ErrInvalid
	}
	rows := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		info, err := root.Lstat(path.Join(p, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		mode := info.Mode()
		typ := "application/octet-stream"
		if info.IsDir() {
			typ = "inode/directory"
		} else if mode.IsRegular() {
			if t := mime.TypeByExtension(path.Ext(entry.Name())); t != "" {
				typ = strings.Split(t, ";")[0]
			} else if f, e := root.OpenFile(path.Join(p, entry.Name()), syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0); e == nil {
				if st, e := f.Stat(); e == nil && st.Mode().IsRegular() {
					var sample [512]byte
					n, _ := f.Read(sample[:])
					typ = strings.Split(http.DetectContentType(sample[:n]), ";")[0]
				}
				f.Close()
			}
		}
		rows = append(rows, map[string]any{"name": entry.Name(), "created": info.ModTime(), "modified": info.ModTime(), "directory": info.IsDir(), "file": mode.IsRegular(), "symlink": mode&os.ModeSymlink != 0, "mode": mode.String(), "mode_bits": fmt.Sprintf("%o", mode.Perm()), "size": info.Size(), "mime": typ})
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	workerResponse(200, int64(len(b)))
	_, err = os.Stdout.Write(b)
	return err
}
func writeFile(root *os.Root, p string, q fileRequest, src io.Reader) error {
	if q.Size < 0 {
		return fs.ErrInvalid
	}
	if !q.Existing {
		if err := parents(root, path.Dir(p)); err != nil {
			return err
		}
	}
	d, target, err := pinned(root, p)
	if err != nil {
		return err
	}
	defer d.Close()
	mode := fs.FileMode(0600)
	if st, e := os.Lstat(target); e == nil {
		if q.Exclusive {
			return fs.ErrExist
		}
		if !st.Mode().IsRegular() {
			return fs.ErrInvalid
		}
		mode = st.Mode().Perm()
	} else if !errors.Is(e, fs.ErrNotExist) {
		return e
	} else if q.Existing {
		return fs.ErrPermission
	}
	tmp, err := os.CreateTemp(path.Dir(target), ".helium-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err = io.CopyN(tmp, src, q.Size); err != nil {
		return err
	}
	if q.VerifyEOF {
		var extra [1]byte
		if n, err := src.Read(extra[:]); n != 0 || err != io.EOF {
			return fs.ErrInvalid
		}
	}
	if err = tmp.Chmod(mode); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if q.Exclusive {
		err = os.Link(tmp.Name(), target)
	} else if q.Existing {
		err = unix.Renameat2(unix.AT_FDCWD, tmp.Name(), unix.AT_FDCWD, target, unix.RENAME_EXCHANGE)
	} else {
		err = os.Rename(tmp.Name(), target)
	}
	if err != nil {
		return err
	}
	return nil
}
func (s *Server) fileOperation(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if s.suspended {
		http.Error(w, "suspended", 403)
		return
	}
	dir := path.Join("/var/lib/helium-data", s.ID)
	if err := s.ensureFileDirectory(dir); err != nil {
		http.Error(w, "data directory unavailable", 500)
		return
	}
	q := fileRequest{Operation: r.PathValue("op"), Path: r.URL.Query().Get("file"), Size: r.ContentLength, Exclusive: r.URL.Query().Get("exclusive") == "1", Existing: r.URL.Query().Get("existing") == "1"}
	switch q.Operation {
	case "list-directory":
		q.Path = r.URL.Query().Get("directory")
		fallthrough
	case "contents":
		if r.Method != "GET" {
			http.Error(w, "invalid method", 405)
			return
		}
	case "write":
		if r.Method != "POST" || q.Size < 0 {
			http.Error(w, "length required", 411)
			return
		}
	case "rename", "chmod", "copy":
		method := "POST"
		if q.Operation == "rename" {
			method = "PUT"
		}
		if r.Method != method || readEdits(w, r, &q) != nil {
			http.Error(w, "invalid file modification", 400)
			return
		}
	case "delete", "create-directory", "compress", "decompress":
		var payload struct {
			Path, Name, Root, File string
			Overwrite              bool
			Files                  []string
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
		dec.DisallowUnknownFields()
		if r.Method != "POST" || dec.Decode(&payload) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid request", 400)
			return
		}
		q.Path, q.Name, q.Files = payload.Path, payload.Name, payload.Files
		if q.Operation != "create-directory" {
			q.Path = payload.Root
			if q.Operation == "decompress" {
				q.Name = payload.File
				q.Exclusive = !payload.Overwrite
			}
		}
	default:
		http.NotFound(w, r)
		return
	}
	b, _ := json.Marshal(q)
	cmd := exec.CommandContext(ctx, "/usr/local/bin/helium-agent", "file-worker", string(b))
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(s.uid), Gid: uint32(s.gid)}}
	if q.Operation == "write" {
		cmd.Stdin = r.Body
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "worker unavailable", 500)
		return
	}
	if err = cmd.Start(); err != nil {
		http.Error(w, "worker unavailable", 500)
		return
	}
	defer cmd.Wait()
	defer out.Close()
	reader := bufio.NewReader(out)
	line, err := reader.ReadSlice('\n')
	var code int
	var size int64
	if err != nil {
		http.Error(w, "worker failed", 500)
		return
	}
	if _, err = fmt.Sscan(string(line), &code, &size); err != nil || size < 0 || (code != 200 && code != 204 && (code < 400 || code > 599)) {
		http.Error(w, "worker failed", 500)
		return
	}
	if code >= 400 {
		http.Error(w, http.StatusText(code), code)
		return
	}
	if code == 200 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		if q.Operation == "list-directory" || q.Operation == "compress" {
			w.Header().Set("Content-Type", "application/json")
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
	}
	w.WriteHeader(code)
	if code == 200 {
		io.CopyN(w, reader, size)
	}
}

func (s *Server) ensureFileDirectory(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Mkdir(dir, 0700); err == nil {
		return os.Chown(dir, s.uid, s.gid)
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0700 || stat.Uid != uint32(s.uid) || stat.Gid != uint32(s.gid) {
		return fs.ErrPermission
	}
	return nil
}
