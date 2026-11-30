// Archive workers inherit only the tenant's credentials and an archive stream.
package supervisor

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	ignore "github.com/sabhiram/go-gitignore"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

func ArchiveWorker(operation, patterns string) error {
	if os.Geteuid() == 0 {
		return fs.ErrPermission
	}
	root, e := os.OpenRoot(".")
	if e != nil {
		return e
	}
	defer root.Close()
	if operation == "extract" {
		return unpack(root, os.Stdin)
	}
	if operation != "archive" {
		return fs.ErrInvalid
	}
	return pack(root, os.Stdout, patterns)
}

func ignoreList(root *os.Root, input string) (*ignore.GitIgnore, error) {
	if input == "" {
		for _, name := range []string{".pelicanignore", ".pteroignore"} {
			f, e := root.OpenFile(name, syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if errors.Is(e, fs.ErrNotExist) {
				continue
			}
			if e != nil {
				return nil, e
			}
			st, e := f.Stat()
			if e != nil || !st.Mode().IsRegular() {
				f.Close()
				return nil, fs.ErrInvalid
			}
			b, e := io.ReadAll(io.LimitReader(f, 32769))
			f.Close()
			if e != nil {
				return nil, e
			}
			input = string(b)
			break
		}
	}
	if len(input) > 32768 {
		return nil, fs.ErrInvalid
	}
	lines := strings.Split(input, "\n")
	if len(lines) > 512 {
		return nil, fs.ErrInvalid
	}
	for _, line := range lines {
		if len(line) > 2048 || strings.Count(line, "*") > 16 {
			return nil, fs.ErrInvalid
		}
	}
	return ignore.CompileIgnoreLines(lines...), nil
}
func safeLink(name, target string) bool {
	resolved := path.Clean(path.Join(path.Dir(name), target))
	return target != "" && !path.IsAbs(target) && !strings.ContainsAny(target, "\\\x00") && resolved != ".." && !strings.HasPrefix(resolved, "../")
}
func pack(root *os.Root, out io.Writer, patterns string) error {
	matcher, e := ignoreList(root, patterns)
	if e != nil {
		return e
	}
	return packMatching(root, out, matcher.MatchesPath)
}

func packMatching(root *os.Root, out io.Writer, skip func(string) bool) error {
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	e := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, e error) error {
		if e != nil || name == "." {
			return e
		}
		check := name
		if d.IsDir() {
			check += "/"
		}
		if skip(check) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		st, e := root.Lstat(name)
		if e != nil {
			return e
		}
		var f *os.File
		var link string
		switch {
		case st.Mode().IsRegular():
			f, e = root.OpenFile(name, syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if e != nil {
				return e
			}
			defer f.Close()
			st, e = f.Stat()
			if e != nil || !st.Mode().IsRegular() {
				return fs.ErrInvalid
			}
		case st.IsDir():
		case st.Mode()&os.ModeSymlink != 0:
			parent, p, e := pinned(root, name)
			if e != nil {
				return e
			}
			link, e = os.Readlink(p)
			parent.Close()
			if e != nil || !safeLink(name, link) {
				return fs.ErrInvalid
			}
		default:
			return fs.ErrInvalid
		}
		h, e := tar.FileInfoHeader(st, link)
		if e != nil {
			return e
		}
		h.Name = name
		h.Uid = 0
		h.Gid = 0
		h.Uname = ""
		h.Gname = ""
		if e = tw.WriteHeader(h); e != nil {
			return e
		}
		if f != nil {
			_, e = io.CopyN(tw, f, h.Size)
		}
		return e
	})
	if e != nil {
		return e
	}
	if e = tw.Close(); e != nil {
		return e
	}
	return gz.Close()
}
func unpack(root *os.Root, src io.Reader) error {
	return unpackInto(root, src, false)
}

func unpackInto(root *os.Root, src io.Reader, exclusive bool) error {
	gz, e := gzip.NewReader(src)
	if e != nil {
		return e
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, e := tr.Next()
		if e == io.EOF {
			_, e = io.Copy(io.Discard, gz)
			return e
		}
		if e != nil {
			return e
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "\\") {
			return fs.ErrInvalid
		}
		if e = parents(root, path.Dir(name)); e != nil {
			return e
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if e = parents(root, name); e != nil {
				return e
			}
		case tar.TypeReg, tar.TypeRegA:
			if e = writeFile(root, name, fileRequest{Size: h.Size, Exclusive: exclusive}, tr); e != nil {
				return e
			}
			f, e := root.OpenFile(name, syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if e != nil {
				return e
			}
			e = f.Chmod(os.FileMode(h.Mode) & 0777)
			if e == nil {
				tv := syscall.NsecToTimeval(h.ModTime.UnixNano())
				e = syscall.Futimes(int(f.Fd()), []syscall.Timeval{tv, tv})
			}
			f.Close()
			if e != nil {
				return e
			}
		case tar.TypeSymlink:
			if !safeLink(name, h.Linkname) {
				return fs.ErrInvalid
			}
			parent, p, e := pinned(root, name)
			if e != nil {
				return e
			}
			if !exclusive {
				e = os.Remove(p)
			}
			if e == nil || errors.Is(e, fs.ErrNotExist) {
				e = os.Symlink(h.Linkname, p)
			}
			parent.Close()
			if e != nil {
				return e
			}
		default:
			return fs.ErrInvalid
		}
	}
}
