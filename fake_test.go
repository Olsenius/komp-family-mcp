package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Synthetic account and ids. Values starting with "private-" must never
// appear in tool output, logs or spans.
const (
	testEmail    = "grandchild@example.test"
	testPassword = "private-password"
	testClientID = "99999999-9999-4999-8999-999999999999"
	testFamilyID = "fam-1111"
	testFrameID  = "frame-2222"
	testStoryID  = "story-3333"
)

// pngBytes is a 1x1 PNG.
var pngBytes, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

type upload struct {
	Fields      map[string]string
	Filename    string
	ContentType string
	Size        int
	RequestID   string
	Width       int // decoded size, 0 when the file is not an image
	Height      int
}

type fakeKomp struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	logins    int
	refreshes int
	issued    int
	token     string // the access token issued last
	ttl       time.Duration
	force401  bool
	failRenew bool
	uploads   []upload
	messages  []map[string]any
	deleted   []string
	komps     int
	version   string // software_version of the screens
}

func fakeJWT(n int, exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]any{"sub": "user-1", "email": "private-email@example.test", "exp": exp.Unix(), "n": n})
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(payload) + ".private-signature"
}

func newFakeKomp(t *testing.T) *fakeKomp {
	f := &fakeKomp{t: t, ttl: time.Hour, komps: 1, version: "1.2.3"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeKomp) endpoints() endpoints {
	return endpoints{API: f.srv.URL, Stories: f.srv.URL + "/komp/features/stories", ClientID: testClientID}
}

func (f *fakeKomp) client() *client { return newClient(f.endpoints(), testEmail, testPassword) }

func writeAny(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// issue runs with f.mu held.
func (f *fakeKomp) issue(w http.ResponseWriter) {
	f.issued++
	f.token = fakeJWT(f.issued, time.Now().Add(f.ttl))
	writeAny(w, 200, map[string]any{
		"token":         f.token,
		"refresh_token": fmt.Sprintf("private-refresh-%d", f.issued),
		"user":          map[string]any{"email": "private-email@example.test", "lastName": "private-lastname"},
	})
}

func (f *fakeKomp) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path

	switch {
	case r.Method == "POST" && p == "/auth/login":
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if in["application_id"] != testClientID || in["login_id"] != testEmail || in["password"] != testPassword {
			writeAny(w, 404, map[string]any{"message": "private-login-detail"})
			return
		}
		f.logins++
		f.issue(w)
		return
	case r.Method == "POST" && p == "/auth/refresh":
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if f.failRenew || in["application_id"] != testClientID || in["refresh_token"] != fmt.Sprintf("private-refresh-%d", f.issued) {
			writeAny(w, 401, nil)
			return
		}
		f.refreshes++
		f.issue(w)
		return
	}

	// Everything else needs the current access token.
	auth := r.Header.Get("Authorization")
	if f.force401 || !strings.HasPrefix(auth, "Bearer ") || strings.TrimPrefix(auth, "Bearer ") != f.token {
		f.force401 = false
		writeAny(w, 401, map[string]any{"message": "Unauthorized"})
		return
	}

	const stories = "/komp/features/stories"
	switch {
	case r.Method == "GET" && p == "/komp/-/families":
		// Like the app's list call, without the screens.
		writeAny(w, 200, []map[string]any{{"id": testFamilyID, "name": "Bestemor", "role": "admin"}})
	case r.Method == "GET" && p == "/komp/families/"+testFamilyID:
		komps := []map[string]any{}
		for i := 0; i < f.komps; i++ {
			id := testFrameID
			if i > 0 {
				id = fmt.Sprintf("frame-%d", i)
			}
			komps = append(komps, map[string]any{"id": 7 + i, "frame_id": id, "name": "Stua", "status": "online",
				"product_code": "ev2b", "serial_number": "private-serial", "software_version": f.version})
		}
		writeAny(w, 200, map[string]any{"id": testFamilyID, "name": "Bestemor", "komps": komps,
			"users": []map[string]any{{"first_name": "Kari", "last_name": "private-lastname", "email": "private-email@example.test"}}})
	case r.Method == "GET" && p == stories+"/families/"+testFamilyID:
		q := r.URL.Query()
		if q.Get("enable_social_features") != "false" || q.Get("limit") == "" {
			writeAny(w, 400, map[string]any{"message": "bad query"})
			return
		}
		writeAny(w, 200, map[string]any{"offset": 0, "count": 2, "stories": []map[string]any{
			{"id": testStoryID, "frame_id": testFrameID, "ttl": 172800, "private": false,
				"created_at": "2026-12-14T18:00:00.000Z", "expire_at": "2026-12-16T18:00:00.000Z",
				"author":  map[string]any{"first_name": "Kari", "last_name": "private-lastname", "profile_picture": map[string]any{"url": "https://cdn.example.test/private-face.jpg"}},
				"content": map[string]any{"type": "image_with_text", "text": "God jul!", "source": "https://cdn.example.test/private-photo.jpg"}},
			{"id": 4444, "frame_id": testFrameID, "type": "message", "text": "Hei bestemor",
				"author": map[string]any{"first_name": "Ola", "username": "private-username"}},
		}})
	case r.Method == "POST" && strings.HasPrefix(p, stories+"/media/frame/") && strings.HasSuffix(p, "/image"):
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeAny(w, 400, map[string]any{"message": "not multipart"})
			return
		}
		u := upload{Fields: map[string]string{}, RequestID: r.Header.Get("Client-Request-ID")}
		for k, v := range r.MultipartForm.Value {
			u.Fields[k] = v[0]
		}
		u.Fields["frame"] = strings.TrimSuffix(strings.TrimPrefix(p, stories+"/media/frame/"), "/image")
		if files := r.MultipartForm.File["file"]; len(files) == 1 {
			fh := files[0]
			u.Filename, u.ContentType, u.Size = fh.Filename, fh.Header.Get("Content-Type"), int(fh.Size)
			if file, err := fh.Open(); err == nil {
				if cfg, _, err := image.DecodeConfig(file); err == nil {
					u.Width, u.Height = cfg.Width, cfg.Height
				}
				file.Close()
			}
		}
		// Like Komp: only these caption corners are accepted.
		switch u.Fields["text_position"] {
		case "", "topLeft", "topRight", "bottomLeft", "bottomRight":
		default:
			writeAny(w, 400, map[string]any{"message": "request/body/text_position must be equal to one of the allowed values"})
			return
		}
		f.uploads = append(f.uploads, u)
		writeAny(w, 201, map[string]any{"id": "story-new-image", "content": map[string]any{"source": "https://cdn.example.test/private-photo.jpg"}})
	case r.Method == "POST" && strings.HasPrefix(p, stories+"/media/frame/") && strings.HasSuffix(p, "/message"):
		var in map[string]any
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&in) != nil {
			writeAny(w, 400, map[string]any{"message": "not JSON"})
			return
		}
		// Like Komp: the JSON body takes numbers.
		if _, ok := in["ttl"].(float64); !ok {
			writeAny(w, 400, map[string]any{"message": "request/body/ttl must be number"})
			return
		}
		if _, ok := in["display_duration"].(float64); !ok {
			writeAny(w, 400, map[string]any{"message": "request/body/display_duration must be number"})
			return
		}
		in["frame"] = strings.TrimSuffix(strings.TrimPrefix(p, stories+"/media/frame/"), "/message")
		in["request_id"] = r.Header.Get("Client-Request-ID")
		f.messages = append(f.messages, in)
		writeAny(w, 201, map[string]any{"story": map[string]any{"id": 5555}})
	case r.Method == "DELETE" && strings.HasPrefix(p, stories+"/media/frame/"):
		f.deleted = append(f.deleted, strings.TrimPrefix(p, stories+"/media/frame/"))
		w.WriteHeader(204)
	default:
		io.Copy(io.Discard, r.Body)
		writeAny(w, 404, map[string]any{"message": "no route " + r.Method + " " + p})
	}
}

// newTestApp wires an app to the fake API with synthetic settings.
func newTestApp(t *testing.T, f *fakeKomp, readOnly bool) *app {
	t.Setenv("KOMP_EMAIL", testEmail)
	t.Setenv("KOMP_PASSWORD", testPassword)
	t.Setenv("KOMP_FAMILY_ID", "")
	t.Setenv("KOMP_FRAME_ID", "")
	t.Setenv("KOMP_ENVIRONMENT", "")
	if readOnly {
		t.Setenv("MCP_READ_ONLY", "true")
	} else {
		t.Setenv("MCP_READ_ONLY", "false")
	}
	t.Setenv("MCP_AUTH_TOKEN", "test-token")
	t.Setenv("CONFIG_TOKEN", "")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := newAppWith(log, openStore(t.TempDir(), log), func(Settings) *client { return f.client() })
	a.fetch = newFetcher(true)
	return a
}

func assertNoPrivate(t *testing.T, label string, data []byte) {
	t.Helper()
	if i := strings.Index(string(data), "private-"); i >= 0 {
		end := min(len(data), i+40)
		t.Fatalf("%s leaks private data: %s", label, data[i:end])
	}
}
