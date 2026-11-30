package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"time"
)

func (n *Node) backupRoutes(mux *http.ServeMux, route func(string, endpoint)) {
	begin := func(r *http.Request) (any, error) {
		id, bid := r.PathValue("id"), r.PathValue("bid")
		suffix := "/backup"
		if bid != "" {
			if !uuid.MatchString(bid) {
				return nil, failure{400, "invalid backup id"}
			}
			suffix += "/" + bid + "/restore"
		}
		var body json.RawMessage
		d := json.NewDecoder(r.Body)
		if e := d.Decode(&body); e != nil || d.Decode(new(any)) != io.EOF {
			return nil, failure{400, "invalid backup body"}
		}
		return nil, n.control(r.Context(), "POST", "/"+id+suffix, body, nil)
	}
	route("POST /api/servers/{id}/backup", begin)
	route("POST /api/servers/{id}/backup/{bid}/restore", begin)
	del := func(r *http.Request) (any, error) {
		id, bid := r.PathValue("id"), r.PathValue("bid")
		if !uuid.MatchString(id) || !uuid.MatchString(bid) {
			return nil, failure{400, "invalid backup identifier"}
		}
		return nil, call(r.Context(), n.local, "DELETE", "http://local/managed/backups/"+id+"/"+bid, "", nil, nil)
	}
	route("DELETE /api/servers/{id}/backup/{bid}", del)
	route("DELETE /api/backups/{id}/{bid}", del)
	mux.HandleFunc("GET /download/backup", n.downloadBackup)
}
func (n *Node) downloadBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	c, ok := n.consumeTransfer(r.URL.Query().Get("token"), "backup-download")
	if !ok || !uuid.MatchString(c.Backup) {
		http.Error(w, "invalid backup credentials", 403)
		return
	}
	req, e := http.NewRequestWithContext(r.Context(), "GET", "http://local/managed/backups/"+c.Server+"/"+c.Backup, nil)
	if e != nil {
		http.Error(w, "request unavailable", 500)
		return
	}
	client := http.Client{Transport: n.local.Transport, Timeout: 6 * time.Hour}
	resp, e := client.Do(req)
	if e != nil {
		http.Error(w, "archive unavailable", 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		http.Error(w, "archive unavailable", resp.StatusCode)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Hour))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", resp.Header.Get("Content-Length"))
	w.Header().Set("Content-Disposition", "attachment; filename="+c.Backup+".tar.gz")
	io.Copy(w, resp.Body)
}
func (n *Node) reportBackup(ctx context.Context, id string) {
	var j struct {
		UUID, Attempt, Operation, State, Checksum string
		Size                                      int64
	}
	if n.control(ctx, "GET", "/"+id+"/backup-job", nil, &j) != nil || (j.State != "failed" && j.State != "succeeded") {
		return
	}
	if !uuid.MatchString(j.UUID) || j.Attempt == "" {
		return
	}
	suffix := ""
	body := obj{"successful": j.State == "succeeded"}
	if j.Operation == "restore" {
		suffix = "/restore"
	} else if j.Operation == "create" {
		body["size"] = j.Size
		body["checksum_type"] = "sha256"
		body["checksum"] = j.Checksum
	} else {
		return
	}
	if e := call(ctx, n.panel, "POST", n.cfg.Panel+"/api/remote/backups/"+j.UUID+suffix, n.cfg.TokenID+"."+n.cfg.Token, body, nil); e != nil {
		log.Printf("report backup %s: %v", j.UUID, e)
		return
	}
	n.control(ctx, "DELETE", "/"+id+"/backup-job?attempt="+url.QueryEscape(j.Attempt), nil, nil)
}
