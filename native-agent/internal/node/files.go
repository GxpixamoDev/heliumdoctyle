package node

import (
	"crypto/subtle"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The public gateway chooses the local operation. Browser tokens never carry
// a local URL, Linux account, or an alternative destination for a download.
func (n *Node) fileProxy(w http.ResponseWriter, r *http.Request, id, op, method string, q url.Values, body io.Reader, size int64) {
	if !uuid.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	d, err := n.desired(r.Context(), id)
	if err != nil {
		http.Error(w, "server configuration unavailable", 503)
		return
	}
	if d.Settings.Suspended || len(d.Settings.Egg.Denylist) > 0 {
		http.Error(w, "file access restricted", 403)
		return
	}
	if size == 0 {
		body = nil
	}
	req, err := http.NewRequestWithContext(r.Context(), method, "http://local/managed/servers/"+id+"/files/"+op+"?"+q.Encode(), body)
	if err != nil {
		http.Error(w, "invalid file request", 400)
		return
	}
	req.ContentLength = size
	resp, err := n.local.Do(req)
	if err != nil {
		http.Error(w, "supervisor unavailable", 502)
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Length"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if resp.StatusCode >= 400 {
		w.Header().Del("Content-Disposition")
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
func (n *Node) daemonFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("User-Agent", "Helium Native/"+Version+" (id:"+n.cfg.TokenID+")")
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+n.cfg.Token)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	op := r.PathValue("op")
	switch r.Method + " " + op {
	case "GET list-directory", "GET contents", "POST create-directory", "POST delete", "POST write", "PUT rename", "POST copy", "POST chmod", "POST compress", "POST decompress":
	default:
		http.NotFound(w, r)
		return
	}
	n.fileProxy(w, r, r.PathValue("id"), op, r.Method, r.URL.Query(), r.Body, r.ContentLength)
}

type transferClaims struct {
	claims
	Backup    string `json:"backup_uuid"`
	File      string `json:"file_path"`
	Unique    string `json:"unique_id"`
	Overwrite bool   `json:"can_overwrite"`
	Limit     int64  `json:"upload_limit_bytes"`
}

func (n *Node) consumeTransfer(raw, scope string) (*transferClaims, bool) {
	c := new(transferClaims)
	_, err := jwt.ParseWithClaims(raw, c, func(*jwt.Token) (any, error) { return []byte(n.cfg.Token), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(n.cfg.Issuer), jwt.WithAudience(n.cfg.Audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || c.Scope != scope || !uuid.MatchString(c.Server) || !uuid.MatchString(c.User) || c.Unique == "" || !n.valid(&c.claims) {
		return nil, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, exp := range n.usedTransfers {
		if exp <= time.Now().Unix() {
			delete(n.usedTransfers, k)
		}
	}
	if _, used := n.usedTransfers[c.Unique]; used {
		return nil, false
	}
	n.usedTransfers[c.Unique] = c.ExpiresAt.Unix()
	return c, true
}
func (n *Node) transfer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if origin := r.Header.Get("Origin"); origin != "" {
		if origin != n.cfg.Issuer {
			http.Error(w, "forbidden origin", 403)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	if r.Method == "OPTIONS" {
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.WriteHeader(204)
		return
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(405)
		return
	}
	upload := r.Method == "POST"
	scope := "file-download"
	if upload {
		scope = "file-upload"
	}
	c, ok := n.consumeTransfer(r.URL.Query().Get("token"), scope)
	if !ok {
		http.Error(w, "invalid transfer credentials", 403)
		return
	}
	if !upload {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(c.File)}))
		n.fileProxy(w, r, c.Server, "contents", "GET", url.Values{"file": {c.File}}, nil, 0)
		return
	}
	if c.Limit <= 0 || c.Limit > 1<<50 {
		http.Error(w, "invalid upload limit", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, c.Limit+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		http.Error(w, "invalid or oversized upload", 400)
		return
	}
	defer r.MultipartForm.RemoveAll()
	files := r.MultipartForm.File["files"]
	if len(files) != 1 || len(r.MultipartForm.File) != 1 {
		http.Error(w, "expected one file", 400)
		return
	}
	f := files[0]
	if f.Size > c.Limit {
		http.Error(w, "upload too large", 413)
		return
	}
	if strings.ContainsAny(f.Filename, "/\\\x00") || f.Filename == "." || f.Filename == ".." {
		http.Error(w, "invalid filename", 400)
		return
	}
	in, err := f.Open()
	if err != nil {
		http.Error(w, "upload unavailable", 500)
		return
	}
	defer in.Close()
	q := url.Values{"file": {r.URL.Query().Get("directory") + "/" + f.Filename}}
	if !c.Overwrite {
		q.Set("exclusive", "1")
	}
	n.fileProxy(w, r, c.Server, "write", "POST", q, in, f.Size)
}
