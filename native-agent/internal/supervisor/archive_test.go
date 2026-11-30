package supervisor

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "keep.txt"), []byte("world"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "cache.skip"), []byte("cache"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".pelicanignore"), []byte("*.skip\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("keep.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var b bytes.Buffer
	if err = pack(root, &b, ""); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	result, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	if err = unpack(result, &b); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "link")); err != nil || string(got) != "world" {
		t.Fatal(string(got), err)
	}
	if _, err = os.Stat(filepath.Join(dst, "cache.skip")); !os.IsNotExist(err) {
		t.Fatal("ignored file was restored")
	}
}
func TestRejectInvalidBackup(t *testing.T) {
	for _, h := range []*tar.Header{{Name: "../peer/secret", Typeflag: tar.TypeReg}, {Name: "absolute", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, {Name: "fifo", Typeflag: tar.TypeFifo}} {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		tw := tar.NewWriter(gz)
		if e := tw.WriteHeader(h); e != nil {
			t.Fatal(e)
		}
		tw.Close()
		gz.Close()
		root, e := os.OpenRoot(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		if e = unpack(root, &b); e == nil {
			t.Fatal("accepted invalid archive entry", h.Name)
		}
		root.Close()
	}
	r, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	var b bytes.Buffer
	if e = pack(r, &b, ""); e != nil {
		t.Fatal(e)
	}
	if e = unpack(r, io.LimitReader(&b, int64(b.Len()-5))); e == nil {
		t.Fatal("accepted truncated gzip stream")
	}
}

func TestExtractionWithCreateOnlyPermission(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "world.txt"), []byte("incoming"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "world.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	var archive bytes.Buffer
	if err := packMatching(source, &archive, func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if err := unpackInto(target, &archive, true); err == nil {
		t.Fatal("create-only extraction overwrote a file")
	}
	saved, err := os.ReadFile(filepath.Join(dst, "world.txt"))
	if err != nil || string(saved) != "original" {
		t.Fatalf("original file changed: %v", err)
	}
}

func TestFileManagerZipExtraction(t *testing.T) {
	source, err := os.CreateTemp(t.TempDir(), "sample-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	archive := zip.NewWriter(source)
	entry, err := archive.Create("folder/world.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(entry, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := source.Stat()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := extractFileArchive(root, source, info.Size(), true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "folder", "world.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("wrong extracted file: %v", err)
	}
	if err := extractFileArchive(root, source, info.Size(), true); err == nil {
		t.Fatal("create-only extraction replaced an existing file")
	}
}
