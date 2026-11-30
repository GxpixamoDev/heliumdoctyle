package supervisor

import (
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
)

type fileEdit struct{ From, To, File, Mode string }

func scopedChild(base, name string) (string, error) {
	rel, e := virtualPath(name)
	if e != nil || rel == "." {
		return "", fs.ErrInvalid
	}
	return path.Join(base, rel), nil
}
func editFiles(root *os.Root, base string, q fileRequest) error {
	if len(q.Edits) == 0 || len(q.Edits) > 512 {
		return fs.ErrInvalid
	}
	for _, edit := range q.Edits {
		if q.Operation == "chmod" {
			p, e := scopedChild(base, edit.File)
			if e != nil {
				return e
			}
			mode, e := strconv.ParseUint(edit.Mode, 8, 12)
			if e != nil || mode > 0777 {
				return fs.ErrInvalid
			}
			f, e := root.OpenFile(p, syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if e != nil {
				return e
			}
			st, e := f.Stat()
			if e == nil && (st.IsDir() || st.Mode().IsRegular()) {
				e = f.Chmod(fs.FileMode(mode))
			} else if e == nil {
				e = fs.ErrInvalid
			}
			f.Close()
			if e != nil {
				return e
			}
			continue
		}
		src, e := scopedChild(base, edit.From)
		if e != nil {
			return e
		}
		dst, e := scopedChild(base, edit.To)
		if e != nil {
			return e
		}
		if src == dst {
			continue
		}
		if e = parents(root, path.Dir(dst)); e != nil {
			return e
		}
		old, _, e := pinned(root, src)
		if e != nil {
			return e
		}
		next, _, e := pinned(root, dst)
		if e != nil {
			old.Close()
			return e
		}
		e = unix.Renameat2(int(old.Fd()), path.Base(src), int(next.Fd()), path.Base(dst), unix.RENAME_NOREPLACE)
		next.Close()
		old.Close()
		if e != nil {
			return e
		}
	}
	return nil
}
func copyRegular(root *os.Root, p string) error {
	f, e := root.OpenFile(p, syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return fs.ErrInvalid
	}
	ext := path.Ext(p)
	stem := strings.TrimSuffix(p, ext)
	for i := 1; i <= 100; i++ {
		suffix := " copy"
		if i > 1 {
			suffix += " " + strconv.Itoa(i-1)
		}
		dest := stem + suffix + ext
		if _, e := root.Lstat(dest); e == nil {
			continue
		} else if !errors.Is(e, fs.ErrNotExist) {
			return e
		}
		if _, e = f.Seek(0, io.SeekStart); e != nil {
			return e
		}
		e = writeFile(root, dest, fileRequest{Size: st.Size(), Exclusive: true}, f)
		if errors.Is(e, fs.ErrExist) {
			continue
		}
		return e
	}
	return fs.ErrExist
}

func readEdits(w http.ResponseWriter, r *http.Request, q *fileRequest) error {
	var body struct {
		Root, Location string
		Files          []fileEdit
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		return fs.ErrInvalid
	}
	q.Path, q.Edits = body.Root, body.Files
	if q.Operation == "copy" {
		q.Path = body.Location
	}
	return nil
}
