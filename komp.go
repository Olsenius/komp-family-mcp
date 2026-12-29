package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// endpoints are the Komp hosts for one environment. The values are public
// and come from the Komp app's bundle (see docs/api.md).
type endpoints struct {
	API      string // auth and family endpoints
	Stories  string // the feed and story media
	ClientID string // FusionAuth application id, sent as application_id
}

var environments = map[string]endpoints{
	"production": {
		API:      "https://api.komp.family",
		Stories:  "https://api.komp.family/komp/features/stories",
		ClientID: "1809d42e-936c-4106-b36c-e668e227981a",
	},
	"staging": {
		API:      "https://staging-api.komp.family",
		Stories:  "https://staging-api.komp.family/komp/features/stories",
		ClientID: "37d7e8f9-d900-4383-ae17-5e2fc049ec99",
	},
}

// tokenMargin renews the access token a little before it expires.
const tokenMargin = time.Minute

// client talks to the Komp API.
//
// Tokens live in memory only. Before the access token expires the client
// renews it with the refresh token; if that fails, or the API answers 401,
// it logs in again with e-mail and password.
type client struct {
	ep       endpoints
	email    string
	password string
	http     *http.Client
	now      func() time.Time

	mu      sync.Mutex // guards the tokens and serializes logins
	token   string
	refresh string
	expires time.Time
}

func newClient(ep endpoints, email, password string) *client {
	ep.API = strings.TrimRight(ep.API, "/")
	ep.Stories = strings.TrimRight(ep.Stories, "/")
	return &client{
		ep:       ep,
		email:    email,
		password: password,
		http:     &http.Client{Timeout: 60 * time.Second},
		now:      time.Now,
	}
}

// APIError is an error answer from Komp.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	switch {
	case e.Message != "":
		return fmt.Sprintf("Komp: %s (HTTP %d)", e.Message, e.Status)
	case e.Status == http.StatusUnauthorized:
		return "Komp: not authorized (HTTP 401)"
	case e.Status == http.StatusForbidden:
		return "Komp: access denied (HTTP 403)"
	case e.Status == http.StatusNotFound:
		return "Komp: not found (HTTP 404)"
	}
	return fmt.Sprintf("Komp answered HTTP %d", e.Status)
}

// tokenPair is what auth/login and auth/refresh return.
type tokenPair struct {
	Token        string `json:"token"`
	RefreshToken string `json:"refresh_token"`
}

// auth returns a valid access token. Concurrent callers wait for one login.
func (c *client) auth(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.now().Add(tokenMargin).Before(c.expires) {
		return c.token, nil
	}
	if c.refresh != "" {
		if err := c.renew(ctx); err == nil {
			return c.token, nil
		}
		c.refresh = ""
	}
	if err := c.login(ctx); err != nil {
		return "", err
	}
	return c.token, nil
}

// invalidate forgets token if it is still the current one, so that the next
// call renews it.
func (c *client) invalidate(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token = ""
	}
}

// login runs with c.mu held.
func (c *client) login(ctx context.Context) error {
	body := map[string]string{"application_id": c.ep.ClientID, "login_id": c.email, "password": c.password}
	var out tokenPair
	status, err := c.send(ctx, http.MethodPost, c.ep.API, "/auth/login", "/auth/login", "", jsonBody(body), &out)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (status == http.StatusUnauthorized || status == http.StatusNotFound) {
			return errors.New("login to Komp failed: wrong e-mail or password")
		}
		return fmt.Errorf("login to Komp failed: %w", err)
	}
	if out.Token == "" {
		// FusionAuth answers 2xx without a token when the account needs an
		// extra step, such as a verified e-mail or two-factor login.
		return fmt.Errorf("login to Komp did not return a token (HTTP %d): the account may need an extra step in the Komp app", status)
	}
	return c.setTokens(out)
}

// renew runs with c.mu held.
func (c *client) renew(ctx context.Context) error {
	body := map[string]string{"refresh_token": c.refresh, "application_id": c.ep.ClientID}
	var out tokenPair
	if _, err := c.send(ctx, http.MethodPost, c.ep.API, "/auth/refresh", "/auth/refresh", "", jsonBody(body), &out); err != nil {
		return err
	}
	if out.Token == "" {
		return errors.New("refresh returned no token")
	}
	if out.RefreshToken == "" {
		out.RefreshToken = c.refresh
	}
	return c.setTokens(out)
}

func (c *client) setTokens(p tokenPair) error {
	exp, err := tokenExpiry(p.Token)
	if err != nil {
		return fmt.Errorf("login to Komp: %w", err)
	}
	if exp.IsZero() {
		exp = c.now().Add(5 * time.Minute)
	}
	c.token, c.refresh, c.expires = p.Token, p.RefreshToken, exp
	return nil
}

// tokenExpiry reads exp from the JWT without verifying it: the token came
// straight from Komp over TLS and is only sent back to Komp.
func tokenExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("unexpected access token format")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, errors.New("unexpected access token format")
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return time.Time{}, errors.New("unexpected access token format")
	}
	if claims.Exp == 0 {
		return time.Time{}, nil
	}
	return time.Unix(claims.Exp, 0), nil
}

// body is a prepared request body. It can be replayed after a 401.
type body struct {
	data        []byte
	contentType string
	requestID   string // Client-Request-ID, as the app sends with new stories
}

func jsonBody(v any) *body {
	data, _ := json.Marshal(v)
	return &body{data: data, contentType: "application/json"}
}

// call makes an authenticated request. route is the path template, used for
// tracing so that ids never end up in spans. It renews the token once on 401.
func (c *client) call(ctx context.Context, method, base, route, path string, b *body, out any) error {
	for attempt := 0; ; attempt++ {
		token, err := c.auth(ctx)
		if err != nil {
			return err
		}
		status, err := c.send(ctx, method, base, route, path, token, b, out)
		if status == http.StatusUnauthorized && attempt == 0 {
			c.invalidate(token)
			continue
		}
		return err
	}
}

func (c *client) send(ctx context.Context, method, base, route, path, token string, b *body, out any) (int, error) {
	ctx, span := otel.Tracer("komp-family-mcp").Start(ctx, "komp "+method+" "+route, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("http.request.method", method), attribute.String("url.template", route), attribute.String("server.address", hostOf(base))))
	defer span.End()

	var reader io.Reader
	if b != nil {
		reader = bytes.NewReader(b.data)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if b != nil {
		req.Header.Set("Content-Type", b.contentType)
	}
	if b != nil && b.requestID != "" {
		req.Header.Set("Client-Request-ID", b.requestID)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		span.SetAttributes(attribute.String("error.type", fmt.Sprintf("%T", err)))
		span.SetStatus(codes.Error, "Komp request failed")
		return 0, fmt.Errorf("Komp request failed: %w", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		span.SetStatus(codes.Error, "Komp response failed")
		return resp.StatusCode, fmt.Errorf("read Komp response: %w", err)
	}
	if resp.StatusCode >= 400 {
		span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
		return resp.StatusCode, &APIError{Status: resp.StatusCode, Message: errorMessage(data)}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("unexpected answer from Komp for %s %s: %w", method, route, err)
		}
	}
	return resp.StatusCode, nil
}

// errorMessage picks a short message from an error body. Bodies are not
// echoed: only a "message" or "error" string of reasonable length is used.
func errorMessage(data []byte) string {
	var e struct {
		Message any `json:"message"`
		Error   any `json:"error"`
	}
	if json.Unmarshal(data, &e) != nil {
		return ""
	}
	for _, v := range []any{e.Message, e.Error} {
		if s, ok := v.(string); ok && s != "" && len(s) <= 200 {
			return s
		}
	}
	return ""
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ---------- API types ----------

// Komp is one Komp screen (a "frame") in a family.
type Komp struct {
	FrameID string `json:"frame_id"`
	Name    string `json:"name,omitempty"`
	Status  string `json:"status,omitempty"`
	Model   string `json:"model,omitempty"` // product_code, e.g. ev2b
	// AspectRatios is true when the screen shows photos in 16:9, 5:4 or their
	// original shape, not only in its own format.
	AspectRatios bool `json:"aspect_ratios,omitempty"`
}

// Family is a Komp family with its screens.
type Family struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Role  string `json:"role,omitempty"`
	Komps []Komp `json:"komps"`
}

type rawFamily struct {
	ID    json.RawMessage `json:"id"`
	Name  string          `json:"name"`
	Role  string          `json:"role"`
	Komps []struct {
		ID      json.RawMessage `json:"id"`
		FrameID json.RawMessage `json:"frame_id"`
		Name    string          `json:"name"`
		Status  string          `json:"status"`
		Product string          `json:"product_code"`
		Version string          `json:"software_version"`
	} `json:"komps"`
}

func (r rawFamily) family() Family {
	f := Family{ID: idString(r.ID), Name: r.Name, Role: r.Role, Komps: []Komp{}}
	for _, k := range r.Komps {
		id := idString(k.FrameID)
		if id == "" {
			id = idString(k.ID)
		}
		f.Komps = append(f.Komps, Komp{FrameID: id, Name: k.Name, Status: k.Status, Model: k.Product,
			AspectRatios: supportsAspectRatios(k.Product, k.Version)})
	}
	return f
}

// supportsAspectRatios mirrors the app: every model but ev1 with software
// 3.0.0 or newer lets the sender choose 16:9, 5:4 or the original shape.
func supportsAspectRatios(model, version string) bool {
	if model == "ev1" {
		return false
	}
	// Like semver.coerce: the first number in the version is the major version.
	start := strings.IndexFunc(version, func(r rune) bool { return r >= '0' && r <= '9' })
	if start < 0 {
		return false
	}
	major := 0
	for _, r := range version[start:] {
		if r < '0' || r > '9' {
			break
		}
		major = major*10 + int(r-'0')
		if major > 1000 {
			break
		}
	}
	return major >= 3
}

// idString accepts ids sent as strings or numbers.
func idString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// Story is one entry in the family feed.
type Story struct {
	ID          string     `json:"id"`
	FrameID     string     `json:"frame_id,omitempty"`
	Type        string     `json:"type,omitempty"`
	Text        string     `json:"text,omitempty"`
	Author      string     `json:"author,omitempty"`
	Private     bool       `json:"private,omitempty"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
	ExpireAt    *time.Time `json:"expire_at,omitempty"`
}

type rawStory struct {
	ID          json.RawMessage `json:"id"`
	FrameID     json.RawMessage `json:"frame_id"`
	Type        string          `json:"type"`
	Text        string          `json:"text"`
	Private     bool            `json:"private"`
	CreatedAt   *time.Time      `json:"created_at"`
	ScheduledAt *time.Time      `json:"scheduled_at"`
	ExpireAt    *time.Time      `json:"expire_at"`
	Author      *struct {
		FirstName string `json:"first_name"`
		Username  string `json:"username"`
	} `json:"author"`
	Content *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// story keeps what is safe to show: no media URLs, no surnames, no e-mail.
func (r rawStory) story() Story {
	s := Story{ID: idString(r.ID), FrameID: idString(r.FrameID), Type: r.Type, Text: r.Text, Private: r.Private,
		CreatedAt: r.CreatedAt, ScheduledAt: r.ScheduledAt, ExpireAt: r.ExpireAt}
	if r.Content != nil {
		if r.Content.Type != "" {
			s.Type = r.Content.Type
		}
		if r.Content.Text != "" {
			s.Text = r.Content.Text
		}
	}
	if r.Author != nil {
		s.Author = r.Author.FirstName
	}
	return s
}

// Feed is one page of the family feed.
type Feed struct {
	Offset  int     `json:"offset"`
	Count   int     `json:"count"`
	Stories []Story `json:"stories"`
}

// ---------- API calls ----------

// Families lists the families the user belongs to, with their Komp screens.
// The list endpoint may leave out the screens, so each family is read in full.
func (c *client) Families(ctx context.Context) ([]Family, error) {
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodGet, c.ep.API, "/komp/-/families", "/komp/-/families", nil, &raw); err != nil {
		return nil, err
	}
	list, err := decodeFamilies(raw)
	if err != nil {
		return nil, err
	}
	out := make([]Family, 0, len(list))
	for _, r := range list {
		f := r.family()
		if f.ID != "" && r.Komps == nil {
			full, err := c.Family(ctx, f.ID)
			if err != nil {
				return nil, err
			}
			if full.Role == "" {
				full.Role = f.Role
			}
			f = *full
		}
		out = append(out, f)
	}
	return out, nil
}

// decodeFamilies accepts a bare list or a list wrapped in an object.
func decodeFamilies(raw json.RawMessage) ([]rawFamily, error) {
	var list []rawFamily
	if json.Unmarshal(raw, &list) == nil {
		return list, nil
	}
	var wrapped struct {
		Families []rawFamily `json:"families"`
		Items    []rawFamily `json:"items"`
		Data     []rawFamily `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, fmt.Errorf("unexpected answer from Komp for the family list: %w", err)
	}
	switch {
	case wrapped.Families != nil:
		return wrapped.Families, nil
	case wrapped.Items != nil:
		return wrapped.Items, nil
	}
	return wrapped.Data, nil
}

func (c *client) Family(ctx context.Context, id string) (*Family, error) {
	var r rawFamily
	if err := c.call(ctx, http.MethodGet, c.ep.API, "/komp/families/{familyId}", "/komp/families/"+url.PathEscape(id), nil, &r); err != nil {
		return nil, err
	}
	f := r.family()
	if f.ID == "" {
		f.ID = id
	}
	return &f, nil
}

func (c *client) Feed(ctx context.Context, familyID string, offset, limit int) (*Feed, error) {
	var r struct {
		Offset  int        `json:"offset"`
		Count   int        `json:"count"`
		Stories []rawStory `json:"stories"`
	}
	path := fmt.Sprintf("/families/%s?offset=%d&limit=%d&enable_social_features=false", url.PathEscape(familyID), offset, limit)
	if err := c.call(ctx, http.MethodGet, c.ep.Stories, "/families/{familyId}", path, nil, &r); err != nil {
		return nil, err
	}
	out := &Feed{Offset: r.Offset, Count: r.Count, Stories: make([]Story, 0, len(r.Stories))}
	for _, s := range r.Stories {
		out.Stories = append(out.Stories, s.story())
	}
	return out, nil
}

// Post settings shared by photos and messages. Zero values use the app's
// defaults: shown for 48 hours, 20 seconds at a time.
type PostOptions struct {
	Text            string
	TextPosition    string // topLeft, topRight, bottomLeft or bottomRight
	TextColor       string
	BackgroundColor string
	TTLSeconds      int
	DisplaySeconds  int
	Private         bool
}

const (
	defaultTTL     = 172800
	defaultDisplay = 20
)

func (o PostOptions) ttl() string { return strconv.Itoa(orDefault(o.TTLSeconds, defaultTTL)) }
func (o PostOptions) display() string {
	return strconv.Itoa(orDefault(o.DisplaySeconds, defaultDisplay))
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// Image is a photo to upload.
type Image struct {
	Data        []byte
	ContentType string
	Filename    string
}

// PostImage uploads a photo to a Komp screen, as the app does: a multipart
// form with the file and the story fields.
func (c *client) PostImage(ctx context.Context, frameID string, img Image, o PostOptions) (string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	typ := "image"
	if o.Text != "" {
		typ = "image_with_text"
	}
	fields := [][2]string{{"type", typ}, {"ttl", o.ttl()}, {"display_duration", o.display()}, {"private", strconv.FormatBool(o.Private)}}
	if o.Text != "" {
		fields = append(fields, [2]string{"text", o.Text}, [2]string{"text_position", orString(o.TextPosition, "bottomLeft")})
		if o.TextColor != "" {
			fields = append(fields, [2]string{"text_color", o.TextColor})
		}
		if o.BackgroundColor != "" {
			fields = append(fields, [2]string{"background_color", o.BackgroundColor})
		}
	}
	for _, f := range fields {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return "", err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, img.Filename))
	h.Set("Content-Type", img.ContentType)
	part, err := w.CreatePart(h)
	if err != nil {
		return "", err
	}
	part.Write(img.Data)
	if err := w.Close(); err != nil {
		return "", err
	}
	var out json.RawMessage
	b := &body{data: buf.Bytes(), contentType: w.FormDataContentType(), requestID: newRequestID()}
	err = c.call(ctx, http.MethodPost, c.ep.Stories, "/media/frame/{frameId}/image", "/media/frame/"+url.PathEscape(frameID)+"/image", b, &out)
	return storyID(out), err
}

// PostMessage posts a text message to a Komp screen.
func (c *client) PostMessage(ctx context.Context, frameID string, o PostOptions) (string, error) {
	msg := map[string]any{
		// JSON bodies take numbers; the multipart photo form sends the same fields as strings.
		"type": "message", "text": o.Text, "ttl": orDefault(o.TTLSeconds, defaultTTL),
		"display_duration": orDefault(o.DisplaySeconds, defaultDisplay), "private": o.Private,
	}
	if o.TextColor != "" {
		msg["text_color"] = o.TextColor
	}
	if o.BackgroundColor != "" {
		msg["background_color"] = o.BackgroundColor
	}
	b := jsonBody(msg)
	b.requestID = newRequestID()
	var out json.RawMessage
	err := c.call(ctx, http.MethodPost, c.ep.Stories, "/media/frame/{frameId}/message", "/media/frame/"+url.PathEscape(frameID)+"/message", b, &out)
	return storyID(out), err
}

// DeleteStory removes a story from a Komp screen.
func (c *client) DeleteStory(ctx context.Context, storyID, frameID string) error {
	path := "/media/frame/" + url.PathEscape(frameID) + "/stories/" + url.PathEscape(storyID)
	return c.call(ctx, http.MethodDelete, c.ep.Stories, "/media/frame/{frameId}/stories/{storyId}", path, nil, nil)
}

// storyID reads the new story's id from a post answer, if there is one.
func storyID(raw json.RawMessage) string {
	var r struct {
		ID    json.RawMessage `json:"id"`
		Story *struct {
			ID json.RawMessage `json:"id"`
		} `json:"story"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return ""
	}
	if id := idString(r.ID); id != "" {
		return id
	}
	if r.Story != nil {
		return idString(r.Story.ID)
	}
	return ""
}

func orString(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// newRequestID makes a random UUID for Client-Request-ID. A retry after 401
// reuses it, so the API can recognise a repeated upload.
func newRequestID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
