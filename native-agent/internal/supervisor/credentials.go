package supervisor

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

var tokenIDPattern = regexp.MustCompile("^[A-Za-z0-9]{16}$")
var tokenPattern = regexp.MustCompile("^[A-Za-z0-9]{64}$")

// The group socket can rotate only the two Pelican credential fields. Host
// paths, listener settings and the rest of the administrator's config stay local.
func rotateCredentials(w http.ResponseWriter, r *http.Request) {
	var change struct{ PreviousID, TokenID, Token string }
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	if d.Decode(&change) != nil || d.Decode(new(any)) != io.EOF || !tokenIDPattern.MatchString(change.TokenID) || !tokenPattern.MatchString(change.Token) {
		http.Error(w, "invalid credential format", 422)
		return
	}
	const dest = "/etc/helium-node/config.json"
	f, e := os.Open(dest)
	if e != nil {
		http.Error(w, "configuration unavailable", 500)
		return
	}
	st, e := f.Stat()
	var cfg map[string]any
	if e != nil || json.NewDecoder(f).Decode(&cfg) != nil {
		f.Close()
		http.Error(w, "unable to read configuration", 500)
		return
	}
	f.Close()
	if cfg["TokenID"] != change.PreviousID {
		http.Error(w, "stale credentials", 409)
		return
	}
	cfg["TokenID"], cfg["Token"] = change.TokenID, change.Token
	tmp, e := os.CreateTemp(filepath.Dir(dest), ".rotate-")
	if e != nil {
		http.Error(w, "unable to prepare credential rotation", 500)
		return
	}
	defer os.Remove(tmp.Name())
	attrs := st.Sys().(*syscall.Stat_t)
	if e = tmp.Chown(int(attrs.Uid), int(attrs.Gid)); e == nil {
		e = tmp.Chmod(st.Mode().Perm() & 0640)
	}
	if e == nil {
		e = json.NewEncoder(tmp).Encode(cfg)
	}
	if e == nil {
		e = tmp.Sync()
	}
	ce := tmp.Close()
	if e != nil || ce != nil || os.Rename(tmp.Name(), dest) != nil {
		http.Error(w, "credential rotation failed", 500)
		return
	}
	w.WriteHeader(204)
}
