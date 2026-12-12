package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/change-fabric/moose/internal/email/attach"
	"github.com/change-fabric/moose/internal/email/attach/attachtest"
	"github.com/change-fabric/moose/internal/email/fake"
	"github.com/change-fabric/moose/internal/email/provider"
)

// attachStore is the object store the attachment routes use: attachtest.Mem
// for the bytes, and a presign that points back at this fixture, so a browser
// can follow the link the way it follows an S3 one. The link carries its own
// expiry and the download route enforces it against the stack's clock.
type attachStore struct {
	*attachtest.Mem
	origin string
	now    func() time.Time
}

func (s attachStore) PresignGet(_ context.Context, key string, ttl time.Duration, name string) (string, error) {
	q := url.Values{"name": {name}, "exp": {strconv.FormatInt(s.now().Add(ttl).Unix(), 10)}}
	return s.origin + "/__fixture/attachment/download/" + strings.TrimPrefix(key, attach.Prefix) + "?" + q.Encode(), nil
}

type attachIn struct {
	PartID   string `json:"part_id"`
	Filename string `json:"filename"`
	MIME     string `json:"mime"`
	Content  string `json:"content"`
}

// attachMem is the one object store of the fixture's attachment routes; it
// outlives resets because the objects are keyed by random ids.
func (f *Server) attachMem() *attachtest.Mem {
	f.attMu.Lock()
	defer f.attMu.Unlock()
	if f.att == nil {
		f.att = attachtest.NewMem(time.Now)
	}
	return f.att
}

// attachRoutes serves two routes:
//
//	POST attachment               fetch an attachment (part_id, filename, mime, content) through attach.Service
//	                              and return its Result, with the download link, as JSON
//	GET attachment/download/{id}  what the presigned link opens: the bytes as an opaque download, or 403 once the link has expired
func (f *Server) attachRoutes(mux *http.ServeMux) {
	mem := f.attachMem
	mux.HandleFunc("POST /__fixture/attachment", func(w http.ResponseWriter, r *http.Request) {
		var in attachIn
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil || in.PartID == "" {
			http.Error(w, "part_id and filename are required", http.StatusBadRequest)
			return
		}
		s := f.stack()
		p := fake.New()
		p.AddMessage(provider.Message{ID: "m1", From: provider.Address{Email: "sender@elsewhere.example"}, Date: s.clk.Now()})
		p.AddAttachment("m1", provider.AttachmentMeta{ID: in.PartID, Filename: in.Filename, MIMEType: in.MIME}, []byte(in.Content))
		svc := &attach.Service{Store: attachStore{Mem: mem(), origin: f.origin, now: s.clk.Now}, Now: s.clk.Now}
		res, err := svc.Fetch(r.Context(), p, "m1", in.PartID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"part_id": in.PartID, "filename": res.Meta.Filename, "size": res.Meta.Size, "status": res.Status,
			"text": res.Text, "url": res.URL, "expires": res.Expires,
		})
	})
	mux.HandleFunc("GET /__fixture/attachment/download/{id}", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
		if err != nil || f.stack().clk.Now().Unix() > exp {
			http.Error(w, "Request has expired", http.StatusForbidden)
			return
		}
		b, ok := mem().Object(attach.Prefix + r.PathValue("id"))
		if !ok {
			http.Error(w, "The specified key does not exist.", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", q.Get("name")))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(b)
	})
}
