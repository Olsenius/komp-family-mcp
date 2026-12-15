package main

import (
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// app holds the live configuration. Saving settings through POST /config
// calls reload, which swaps the Komp client without a restart.
type app struct {
	log   *slog.Logger
	store *store

	env    Settings
	envSet map[string]bool

	// newClient builds the Komp client; tests point it at a fake API.
	newClient func(Settings) *client
	fetch     *fetcher // downloads photos given by URL

	mcpToken    string // MCP_AUTH_TOKEN: required on /mcp unless MCP_ALLOW_NO_AUTH=1
	configToken string // CONFIG_TOKEN (default MCP_AUTH_TOKEN): required on /config and /healthz?check=1

	mu       sync.RWMutex
	settings Settings
	komp     *client

	server     *mcp.Server
	toolMu     sync.Mutex
	writeTools []string
	addWrite   func()
	writeOn    bool
}

var errNotConfigured = errors.New("the Komp account is not set up yet: set KOMP_EMAIL and KOMP_PASSWORD (environment or the gateway's settings page)")

func newApp(log *slog.Logger, st *store) *app {
	return newAppWith(log, st, func(s Settings) *client {
		return newClient(environments[s.Environment], s.Email, s.Password)
	})
}

func newAppWith(log *slog.Logger, st *store, build func(Settings) *client) *app {
	env, set := fromEnv()
	a := &app{
		log:       log,
		store:     st,
		env:       env,
		envSet:    set,
		newClient: build,
		fetch:     newFetcher(false),
		mcpToken:  strings.TrimSpace(os.Getenv("MCP_AUTH_TOKEN")),
	}
	a.configToken = strings.TrimSpace(os.Getenv("CONFIG_TOKEN"))
	if a.configToken == "" {
		a.configToken = a.mcpToken
	}
	a.server = newServer(a)
	a.reload()
	return a
}

// reload rebuilds the client from stored settings plus env. A new login
// is only needed when the account or environment changes.
func (a *app) reload() {
	var stored Settings
	a.store.read(func(s *state) { stored = s.Settings })
	s := merge(stored, a.env, a.envSet)
	if _, ok := environments[s.Environment]; !ok {
		a.log.Warn("unknown KOMP_ENVIRONMENT, using production", "value", s.Environment)
		s.Environment = "production"
	}

	a.mu.Lock()
	old := a.settings
	if s.Email != old.Email || s.Password != old.Password || s.Environment != old.Environment || a.komp == nil {
		a.komp = nil
		if s.ready() {
			a.komp = a.newClient(s)
		}
	}
	a.settings = s
	a.mu.Unlock()

	// Write tools are removed in read-only mode.
	a.toolMu.Lock()
	defer a.toolMu.Unlock()
	if s.ReadOnly && a.writeOn {
		a.server.RemoveTools(a.writeTools...)
		a.writeOn = false
	} else if !s.ReadOnly && !a.writeOn {
		a.addWrite()
		a.writeOn = true
	}
}

func (a *app) current() Settings {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.settings
}

func (a *app) client() (*client, Settings, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.komp == nil {
		return nil, a.settings, errNotConfigured
	}
	return a.komp, a.settings, nil
}
