package dashpush

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/novapixel1010/kyberforge/store"
)

func TestEndpoint(t *testing.T) {
	cases := map[string]string{
		"http://rip:8085":                         "http://rip:8085/api/kyberforge/ingest",
		"https://movierip.example.com/":           "https://movierip.example.com/api/kyberforge/ingest",
		"https://x.example/dash/":                 "https://x.example/dash/api/kyberforge/ingest",
		"http://rip:8085/api/kyberforge/ingest":   "http://rip:8085/api/kyberforge/ingest",
		"http://rip:8085/api/kyberforge/ingest/?": "http://rip:8085/api/kyberforge/ingest",
	}
	for in, want := range cases {
		if got, err := Endpoint(in); err != nil || got != want {
			t.Errorf("%s → %s (%v), want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "rip:8085", "ftp://x/", "/relative"} {
		if _, err := Endpoint(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestPushPayloadAndErrors(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.EnqueueJob(ctx, &store.Job{SourcePath: "/media/files/7000077244_1_20261119_021405.mkv", RelPath: "7000077244_1_20261119_021405.mkv", PluginID: "ffmpeg", Size: 10})
	var got Payload
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != IngestPath {
			w.WriteHeader(404)
			return
		}
		auth = r.Header.Get("Authorization")
		if auth != "Bearer tok" {
			w.WriteHeader(401)
			w.Write([]byte(`{"code":"unauthorized","message":"wrong token"}`))
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	p := NewPusher(st, log, Source{Name: "kyberforge", Instance: "box", Version: "test"})

	r := p.Push(ctx, Config{BaseURL: srv.URL, APIKey: "tok"}, "test")
	if !r.OK || r.StatusCode != 200 || r.Items != 1 {
		t.Fatalf("push failed: %+v", r)
	}
	if got.Schema != Schema || got.Reason != "test" || len(got.WaitingToEncode) != 1 {
		t.Fatalf("payload: %+v", got)
	}
	w := got.WaitingToEncode[0]
	if w.Key != "7000077244_1_20261119_021405" || w.Title != "7000077244 1" || w.Position != 1 {
		t.Fatalf("waiting item: %+v", w)
	}
	r = p.Push(ctx, Config{BaseURL: srv.URL, APIKey: "bad"}, "test")
	if r.OK || r.StatusCode != 401 || !strings.Contains(r.Error, "wrong token") {
		t.Fatalf("expected explicit 401: %+v", r)
	}
	r = p.Push(ctx, Config{BaseURL: "http://127.0.0.1:1"}, "test")
	if r.OK || !strings.Contains(r.Error, "connection failed") {
		t.Fatalf("expected connection error: %+v", r)
	}
}
