package main

// The gateway contract: endpoints a gateway (github.com/Olsenius/mcp-gateway)
// uses to show a settings form and a test button for this server.
//
//   GET  /healthz            liveness, no auth
//   GET  /healthz?check=1    logs in to Komp and lists the families
//   GET  /config             the settings: schema, values (never secrets), lock state
//   POST /config             {"values": {"ENV_NAME": "value"}, "clear": ["ENV_NAME"]}
//
// All but plain /healthz need "Authorization: Bearer <CONFIG_TOKEN>".

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type fieldOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type configField struct {
	Key      string        `json:"key"`
	Label    string        `json:"label"`
	Type     string        `json:"type"` // text, url, secret, bool, select
	Required bool          `json:"required,omitempty"`
	Help     string        `json:"help,omitempty"`
	Value    string        `json:"value"`
	Set      bool          `json:"set"`
	Locked   bool          `json:"locked"` // set by an environment variable
	Options  []fieldOption `json:"options,omitempty"`
	Default  string        `json:"default,omitempty"`
}

type configDoc struct {
	Name       string        `json:"name"`
	Version    string        `json:"version"`
	Configured bool          `json:"configured"`
	Fields     []configField `json:"fields"`
}

type checkResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type healthDoc struct {
	OK     bool          `json:"ok"`
	Status string        `json:"status"`
	Checks []checkResult `json:"checks,omitempty"`
}

var fieldDefs = []struct {
	key, label, typ, help, def string
	required                   bool
}{
	{"email", "E-mail", "text", "The e-mail you log in to the Komp app with.", "", true},
	{"password", "Password", "secret", "Stored on the server and never shown again.", "", true},
	{"family_id", "Family", "select", "Empty = the only family on the account.", "", false},
	{"frame_id", "Komp screen", "select", "Empty = the only Komp in the family.", "", false},
	{"read_only", "Read-only", "bool", "Hides the tools that post and delete photos and messages.", "", false},
	{"environment", "Komp environment", "select", "Normally production.", "production", false},
}

func settingValue(s Settings, key string) string {
	switch key {
	case "email":
		return s.Email
	case "password":
		return s.Password
	case "family_id":
		return s.FamilyID
	case "frame_id":
		return s.FrameID
	case "environment":
		return s.Environment
	case "read_only":
		if s.ReadOnly {
			return "true"
		}
		return "false"
	}
	return ""
}

func setSetting(s *Settings, key, v string) error {
	v = strings.TrimSpace(v)
	switch key {
	case "email":
		s.Email = v
	case "password":
		s.Password = v
	case "family_id":
		s.FamilyID = v
	case "frame_id":
		s.FrameID = v
	case "environment":
		v = strings.ToLower(v)
		if _, ok := environments[v]; v != "" && !ok {
			return fmt.Errorf("%s must be production or staging", envNames[key])
		}
		s.Environment = v
	case "read_only":
		s.ReadOnly = parseBool(v)
	default:
		return fmt.Errorf("unknown setting %q", key)
	}
	return nil
}

func keyForEnv(env string) string {
	for k, e := range envNames {
		if strings.EqualFold(e, env) {
			return k
		}
	}
	return ""
}

// familyOptions lists the families and Komp screens for the select fields.
func (a *app) familyOptions(ctx context.Context) (families, frames []fieldOption) {
	c, _, err := a.client()
	if err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, err := c.Families(ctx)
	if err != nil {
		return nil, nil
	}
	for _, f := range list {
		families = append(families, fieldOption{Value: f.ID, Label: orString(f.Name, f.ID)})
		for _, k := range f.Komps {
			label := orString(k.Name, k.FrameID)
			if len(list) > 1 {
				label = orString(f.Name, f.ID) + ": " + label
			}
			frames = append(frames, fieldOption{Value: k.FrameID, Label: label})
		}
	}
	return families, frames
}

func (a *app) configDoc(ctx context.Context) configDoc {
	s := a.current()
	var stored Settings
	a.store.read(func(st *state) { stored = st.Settings })
	doc := configDoc{Name: "komp-family-mcp", Version: version, Configured: s.ready()}
	families, frames := a.familyOptions(ctx)
	for _, d := range fieldDefs {
		f := configField{Key: envNames[d.key], Label: d.label, Type: d.typ, Help: d.help, Required: d.required, Default: d.def, Locked: a.envSet[d.key]}
		v := settingValue(s, d.key)
		f.Set = v != ""
		switch d.typ {
		case "bool":
			f.Set = a.envSet[d.key] || stored.ReadOnly
		case "secret":
			v = ""
		}
		f.Value = v
		switch d.key {
		case "family_id":
			f.Options = families
		case "frame_id":
			f.Options = frames
		case "environment":
			f.Set = a.envSet[d.key] || stored.Environment != ""
			f.Options = []fieldOption{{Value: "production", Label: "Production"}, {Value: "staging", Label: "Staging"}}
		}
		doc.Fields = append(doc.Fields, f)
	}
	return doc
}

type configUpdate struct {
	Values map[string]string `json:"values"`
	Clear  []string          `json:"clear"`
}

func (a *app) applyConfig(u configUpdate) error {
	// Validate first, then store.
	var stored Settings
	a.store.read(func(st *state) { stored = st.Settings })
	next := stored
	for env, v := range u.Values {
		key := keyForEnv(env)
		if key == "" {
			return fmt.Errorf("unknown setting %q", env)
		}
		if a.envSet[key] {
			return fmt.Errorf("%s is set by an environment variable and cannot be changed here", env)
		}
		if key == "password" && v == "" {
			continue // empty secret = keep
		}
		if err := setSetting(&next, key, v); err != nil {
			return err
		}
	}
	for _, env := range u.Clear {
		key := keyForEnv(env)
		if key == "" {
			return fmt.Errorf("unknown setting %q", env)
		}
		if a.envSet[key] {
			return fmt.Errorf("%s is set by an environment variable and cannot be changed here", env)
		}
		setSetting(&next, key, "")
	}
	if err := a.store.update(func(st *state) { st.Settings = next }); err != nil {
		return err
	}
	a.reload()
	return nil
}

func (a *app) runChecks(ctx context.Context) healthDoc {
	h := healthDoc{OK: true, Status: "ok"}
	add := func(name string, err error, detail string) {
		c := checkResult{Name: name, OK: err == nil, Detail: detail}
		if err != nil {
			c.Detail = err.Error()
			h.OK = false
		}
		h.Checks = append(h.Checks, c)
	}
	c, _, err := a.client()
	if err != nil {
		add("Settings", err, "")
		h.Status = "not configured"
		return h
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	families, err := c.Families(ctx)
	komps := 0
	for _, f := range families {
		komps += len(f.Komps)
	}
	add("Login to Komp", err, fmt.Sprintf("logged in, %d family/families, %d Komp screen(s)", len(families), komps))
	if err == nil {
		st := a.current()
		familyID, ferr := resolveFamily(ctx, c, st, "")
		detail := ""
		if ferr == nil {
			var feed *Feed
			if feed, ferr = c.Feed(ctx, familyID, 0, 1); ferr == nil {
				detail = fmt.Sprintf("feed readable, %d story/stories", feed.Count)
			}
		}
		add("Family feed", ferr, detail)
	}
	if !h.OK {
		h.Status = "failing"
	}
	return h
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (a *app) configAuthorized(r *http.Request) bool {
	if a.configToken == "" {
		return false
	}
	return constEq(r.Header.Get("Authorization"), "Bearer "+a.configToken)
}

func (a *app) registerConfigAPI(mux *http.ServeMux) {
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("check") == "" {
			w.Write([]byte("ok"))
			return
		}
		if !a.configAuthorized(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		h := a.runChecks(r.Context())
		code := http.StatusOK
		if !h.OK {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, h)
	})

	mux.HandleFunc("/config", func(w http.ResponseWriter, r *http.Request) {
		if a.configToken == "" {
			http.NotFound(w, r)
			return
		}
		if !a.configAuthorized(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, a.configDoc(r.Context()))
		case http.MethodPost:
			var u configUpdate
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&u); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
				return
			}
			if err := a.applyConfig(u); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			a.log.Info("settings updated via /config")
			writeJSON(w, http.StatusOK, a.configDoc(r.Context()))
		default:
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}
