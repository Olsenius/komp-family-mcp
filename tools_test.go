package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connect(t *testing.T, a *app) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := a.server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// callTool returns the structured result, or the error text when the tool failed.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	raw, _ := json.Marshal(res)
	assertNoPrivate(t, name, raw)
	if res.IsError {
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		return b.String()
	}
	data, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("%s: %v: %s", name, err, data)
	}
	return ""
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestReadTools(t *testing.T) {
	f := newFakeKomp(t)
	cs := connect(t, newTestApp(t, f, true))

	if names := toolNames(t, cs); slices.Contains(names, "post_photo") || !slices.Contains(names, "get_feed") {
		t.Fatalf("read-only tools: %v", names)
	}

	var fam familiesOut
	if msg := callTool(t, cs, "list_families", nil, &fam); msg != "" {
		t.Fatal(msg)
	}
	if len(fam.Families) != 1 || fam.Families[0].Komps[0].FrameID != testFrameID {
		t.Fatalf("families: %+v", fam)
	}

	var feed feedOut
	if msg := callTool(t, cs, "get_feed", nil, &feed); msg != "" {
		t.Fatal(msg)
	}
	if feed.FamilyID != testFamilyID || feed.Count != 2 || len(feed.Stories) != 2 {
		t.Fatalf("feed: %+v", feed)
	}
	first, second := feed.Stories[0], feed.Stories[1]
	if first.ID != testStoryID || first.Type != "image_with_text" || first.Text != "God jul!" || first.Author != "Kari" || first.CreatedAt == nil {
		t.Fatalf("first story: %+v", first)
	}
	if second.ID != "4444" || second.Type != "message" || second.Author != "Ola" {
		t.Fatalf("second story: %+v", second)
	}

	if msg := callTool(t, cs, "get_feed", map[string]any{"limit": 500}, &feed); !strings.Contains(msg, "limit") {
		t.Fatalf("want a limit error, got %q", msg)
	}
}

func TestWriteTools(t *testing.T) {
	f := newFakeKomp(t)
	cs := connect(t, newTestApp(t, f, false))

	var out postOut
	if msg := callTool(t, cs, "post_message", map[string]any{"text": " Hei bestemor! ", "hours_visible": 24}, &out); msg != "" {
		t.Fatal(msg)
	}
	if !out.Posted || out.FrameID != testFrameID || out.StoryID != "5555" || out.Type != "message" {
		t.Fatalf("message: %+v", out)
	}
	m := f.messages[0]
	if m["frame"] != testFrameID || m["text"] != "Hei bestemor!" || m["type"] != "message" || m["ttl"] != float64(86400) ||
		m["display_duration"] != float64(20) || m["private"] != false || len(m["request_id"].(string)) != 36 {
		t.Fatalf("message body: %+v", m)
	}

	// A photo by base64, with a caption.
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	if msg := callTool(t, cs, "post_photo", map[string]any{"image_base64": "data:image/png;base64," + b64, "text": "Fra hytta", "text_position": "top-right"}, &out); msg != "" {
		t.Fatal(msg)
	}
	if out.StoryID != "story-new-image" || out.Type != "image_with_text" || out.Image != "1920x1080 JPEG, center" {
		t.Fatalf("photo: %+v", out)
	}
	// Cropped to the ev2b screen by default.
	u := f.uploads[0]
	if u.Fields["frame"] != testFrameID || u.Fields["type"] != "image_with_text" || u.Fields["text"] != "Fra hytta" ||
		u.Fields["text_position"] != "topRight" || u.Fields["ttl"] != "172800" || u.Filename != "photo.jpg" ||
		u.ContentType != "image/jpeg" || u.Width != 1920 || u.Height != 1080 || u.RequestID == "" {
		t.Fatalf("upload: %+v", u)
	}

	// A photo by URL, to a named screen, without a caption.
	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(pngBytes) }))
	defer img.Close()
	if msg := callTool(t, cs, "post_photo", map[string]any{"image_url": img.URL + "/ferie.png", "frame_id": "frame-other", "crop": "none"}, &out); msg != "" {
		t.Fatal(msg)
	}
	u = f.uploads[1]
	// crop none sends the file unchanged.
	if u.Fields["frame"] != "frame-other" || u.Fields["type"] != "image" || u.Filename != "ferie.png" || u.Fields["text"] != "" ||
		u.ContentType != "image/png" || u.Size != len(pngBytes) || out.Image != "none" {
		t.Fatalf("upload by URL: %+v %+v", u, out)
	}

	// A screen of unknown model gets the app's default size.
	if msg := callTool(t, cs, "post_photo", map[string]any{"image_base64": b64, "frame_id": "frame-other", "crop": "fit"}, &out); msg != "" {
		t.Fatal(msg)
	}
	if u = f.uploads[2]; u.Width != 1280 || u.Height != 1024 || out.Image != "1280x1024 JPEG, fit" {
		t.Fatalf("fit upload: %+v %+v", u, out)
	}

	var del deleteOut
	if msg := callTool(t, cs, "delete_story", map[string]any{"story_id": testStoryID}, &del); msg != "" {
		t.Fatal(msg)
	}
	if len(f.deleted) != 1 || f.deleted[0] != testFrameID+"/stories/"+testStoryID {
		t.Fatalf("deleted: %v", f.deleted)
	}

	for _, bad := range []map[string]any{
		{"text": ""},
		{"text": strings.Repeat("x", 501)},
		{"text": "ok", "hours_visible": -1},
	} {
		if msg := callTool(t, cs, "post_message", bad, &out); msg == "" {
			t.Fatalf("accepted %v", bad)
		}
	}
	for _, bad := range []map[string]any{
		{},
		{"image_base64": "not base64!"},
		{"image_base64": base64.StdEncoding.EncodeToString([]byte("plain text"))},
		{"image_base64": b64, "image_url": img.URL},
		{"image_base64": b64, "crop": "stretch"},
		{"image_base64": b64, "text_position": "left"},
		{"image_base64": b64, "text_position": "center"},
	} {
		if msg := callTool(t, cs, "post_photo", bad, &out); msg == "" {
			t.Fatalf("accepted %v", bad)
		}
	}
	// This screen's software is too old for the app's format choice.
	if msg := callTool(t, cs, "post_photo", map[string]any{"image_base64": b64, "crop": "16:9"}, &out); !strings.Contains(msg, "only as 1920x1080") {
		t.Fatalf("16:9 on an old screen: %q", msg)
	}
	if len(f.uploads) != 3 || len(f.messages) != 1 {
		t.Fatal("a rejected call reached Komp")
	}
}

func TestSeveralScreensNeedFrameID(t *testing.T) {
	f := newFakeKomp(t)
	f.komps = 2
	cs := connect(t, newTestApp(t, f, false))
	var out postOut
	if msg := callTool(t, cs, "post_message", map[string]any{"text": "Hei"}, &out); !strings.Contains(msg, "several Komp screens") {
		t.Fatalf("want a frame_id hint, got %q", msg)
	}
	a := newTestApp(t, f, false)
	a.env.FrameID, a.envSet["frame_id"] = "frame-1", true
	a.reload()
	cs = connect(t, a)
	if msg := callTool(t, cs, "post_message", map[string]any{"text": "Hei"}, &out); msg != "" || out.FrameID != "frame-1" {
		t.Fatalf("default frame not used: %q %+v", msg, out)
	}
}

func TestNotConfigured(t *testing.T) {
	for _, k := range []string{"KOMP_EMAIL", "KOMP_PASSWORD", "KOMP_FAMILY_ID", "KOMP_FRAME_ID", "KOMP_ENVIRONMENT"} {
		t.Setenv(k, "")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cs := connect(t, newApp(log, openStore(t.TempDir(), log)))
	var out familiesOut
	if msg := callTool(t, cs, "list_families", nil, &out); !strings.Contains(msg, "not set up") {
		t.Fatalf("want a setup hint, got %q", msg)
	}
}

// Exercise the production handler with modern discovery and the legacy
// handshake, without HTTP sessions.
func TestHTTPDiscoveryAndTools(t *testing.T) {
	f := newFakeKomp(t)
	a := newTestApp(t, f, false)
	srv := httptest.NewServer(a.mcpHandler())
	defer srv.Close()
	call := func(method, version, params string, token string) (int, json.RawMessage) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
		req, _ := http.NewRequest("POST", srv.URL, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", version)
		req.Header.Set("Mcp-Method", method)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, nil
		}
		if resp.Header.Get("Mcp-Session-Id") != "" {
			t.Fatal("unexpected HTTP session")
		}
		if i := bytes.Index(data, []byte("data: ")); i >= 0 {
			data = bytes.SplitN(data[i+6:], []byte("\n"), 2)[0]
		}
		var rpc struct{ Result, Error json.RawMessage }
		if err := json.Unmarshal(data, &rpc); err != nil || len(rpc.Error) > 0 {
			t.Fatalf("%s: %v %s", method, err, data)
		}
		return resp.StatusCode, rpc.Result
	}
	if code, _ := call("tools/list", "2025-11-25", `{}`, "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("want 401 without the right token, got %d", code)
	}
	modernMeta := `{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test-client","version":"1.0"},"io.modelcontextprotocol/clientCapabilities":{}}}`
	_, res := call("server/discover", "2026-07-28", modernMeta, "test-token")
	var discovery struct {
		SupportedVersions []string
	}
	json.Unmarshal(res, &discovery)
	if !slices.Contains(discovery.SupportedVersions, "2026-07-28") {
		t.Fatalf("unexpected discovery: %s", res)
	}
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		params := modernMeta
		if version == "2025-11-25" {
			call("initialize", version, `{"protocolVersion":"2025-11-25","clientInfo":{"name":"legacy-client","version":"1.0"},"capabilities":{}}`, "test-token")
			params = `{}`
		}
		_, res := call("tools/list", version, params, "test-token")
		var tools struct{ Tools []struct{ Name string } }
		json.Unmarshal(res, &tools)
		var names []string
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
		}
		for _, want := range []string{"list_families", "get_feed", "post_photo", "post_message", "delete_story"} {
			if !slices.Contains(names, want) {
				t.Fatalf("%s: %s missing from %v", version, want, names)
			}
		}
	}
}

func TestConfigAPI(t *testing.T) {
	f := newFakeKomp(t)
	a := newTestApp(t, f, true)
	// Let the password and read-only flag come from the settings API instead.
	a.envSet["password"], a.envSet["read_only"] = false, false
	a.env.Password = ""
	mux := http.NewServeMux()
	a.registerConfigAPI(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	do := func(method, path, body string) (int, []byte) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, data
	}
	if code, _ := do("POST", "/config", `{"values":{"KOMP_PASSWORD":"`+testPassword+`","MCP_READ_ONLY":"false"}}`); code != 200 {
		t.Fatalf("save: %d", code)
	}
	code, data := do("GET", "/config", "")
	if code != 200 {
		t.Fatalf("config: %d", code)
	}
	assertNoPrivate(t, "config", data)
	var doc configDoc
	json.Unmarshal(data, &doc)
	byKey := map[string]configField{}
	for _, f := range doc.Fields {
		byKey[f.Key] = f
	}
	if !doc.Configured || !byKey["KOMP_PASSWORD"].Set || byKey["KOMP_PASSWORD"].Value != "" || !byKey["KOMP_EMAIL"].Locked {
		t.Fatalf("config doc: %s", data)
	}
	if opts := byKey["KOMP_FAMILY_ID"].Options; len(opts) != 1 || opts[0].Value != testFamilyID || opts[0].Label != "Bestemor" {
		t.Fatalf("family options: %+v", opts)
	}
	if opts := byKey["KOMP_FRAME_ID"].Options; len(opts) != 1 || opts[0].Value != testFrameID {
		t.Fatalf("frame options: %+v", opts)
	}
	if code, _ := do("POST", "/config", `{"values":{"KOMP_EMAIL":"other@example.test"}}`); code != 400 {
		t.Fatalf("env-locked setting changed: %d", code)
	}
	if code, _ := do("POST", "/config", `{"values":{"KOMP_ENVIRONMENT":"moon"}}`); code != 400 {
		t.Fatalf("bad environment accepted: %d", code)
	}
	if a.current().ReadOnly {
		t.Fatal("read_only from the API was not applied")
	}

	code, data = do("GET", "/healthz?check=1", "")
	if code != 200 || !bytes.Contains(data, []byte(`"ok":true`)) {
		t.Fatalf("check: %d %s", code, data)
	}
	assertNoPrivate(t, "health", data)
}

func TestPhotoAspectRatios(t *testing.T) {
	f := newFakeKomp(t)
	f.version = "3.4.1"
	cs := connect(t, newTestApp(t, f, false))

	var fams familiesOut
	if msg := callTool(t, cs, "list_families", map[string]any{}, &fams); msg != "" {
		t.Fatal(msg)
	}
	if k := fams.Families[0].Komps[0]; k.Model != "ev2b" || !k.AspectRatios {
		t.Fatalf("komp: %+v", k)
	}

	// A wide 4:3 photo.
	photo := base64.StdEncoding.EncodeToString(encodePNG(t, stripes(800, 600, false, red, green)).Data)
	var out postOut
	for _, c := range []struct {
		crop          string
		width, height int
	}{
		{"16:9", 1920, 1080},
		{"5:4", 1280, 1024},
		{"original", 800, 600}, // never enlarged
		{"", 800, 600},         // the default on this screen is original
	} {
		if msg := callTool(t, cs, "post_photo", map[string]any{"image_base64": photo, "crop": c.crop}, &out); msg != "" {
			t.Fatalf("%s: %s", c.crop, msg)
		}
		u := f.uploads[len(f.uploads)-1]
		if u.Width != c.width || u.Height != c.height || !strings.HasPrefix(out.Image, fmt.Sprintf("%dx%d JPEG", c.width, c.height)) {
			t.Fatalf("%s: upload %dx%d, %q", c.crop, u.Width, u.Height, out.Image)
		}
	}
}
