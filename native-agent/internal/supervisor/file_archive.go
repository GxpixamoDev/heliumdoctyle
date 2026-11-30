package supervisor

import (
	"archive/zip"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"strings"
	"syscall"
)

func archiveFiles(root *os.Root, directory string, request fileRequest) error {
	dir, err := root.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	if request.Operation == "decompress" {
		if !childName(request.Name) {
			return fs.ErrInvalid
		}
		file, err := dir.OpenFile(request.Name, syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return fs.ErrInvalid
		}
		if err := extractFileArchive(dir, file, info.Size(), request.Exclusive); err != nil {
			return err
		}
		workerResponse(204, 0)
		return nil
	}

	if len(request.Files) == 0 {
		return fs.ErrInvalid
	}
	selected := make(map[string]bool, len(request.Files))
	for _, name := range request.Files {
		if !childName(name) {
			return fs.ErrInvalid
		}
		if _, err := dir.Lstat(name); err != nil {
			return err
		}
		selected[name] = true
	}
	name := "archive-" + rand.Text() + ".tar.gz"
	parent, dest, err := pinned(dir, name)
	if err != nil {
		return err
	}
	defer parent.Close()
	tmp, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", parent.Fd()), ".helium-compress-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	err = packMatching(dir, tmp, func(path string) bool {
		first, _, _ := strings.Cut(path, "/")
		return !selected[first]
	})
	if err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	st, err := tmp.Stat()
	if err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), dest); err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{"name": name, "file": true, "mode": st.Mode().String(), "mode_bits": "600", "size": st.Size(), "mime": "application/gzip", "created": st.ModTime(), "modified": st.ModTime()})
	if err != nil {
		return err
	}
	workerResponse(200, int64(len(data)))
	_, err = os.Stdout.Write(data)
	return err
}

func extractFileArchive(root *os.Root, file *os.File, size int64, exclusive bool) error {
	var magic [4]byte
	if _, err := file.ReadAt(magic[:], 0); err != nil {
		return err
	}
	if string(magic[:2]) != "PK" {
		return unpackInto(root, file, exclusive)
	}
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return err
	}
	for _, entry := range archive.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "\\") {
			return fs.ErrInvalid
		}
		if entry.FileInfo().IsDir() {
			if err := parents(root, name); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > math.MaxInt64 {
			return fs.ErrInvalid
		}
		if err := parents(root, path.Dir(name)); err != nil {
			return err
		}
		src, err := entry.Open()
		if err != nil {
			return err
		}
		err = writeFile(root, name, fileRequest{Size: int64(entry.UncompressedSize64), Exclusive: exclusive, VerifyEOF: true}, src)
		src.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
