package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LendSpare/lendspare/internal/secrets"
)

// config.json, schema 2 (docs/PROTOCOL.md section 6): this installation's identity and the
// connections it holds. Secrets are not in it: the private key and every token live in the
// secret store (internal/secrets).

const configSchema = 2

const (
	scopeCompute = "compute:offer"
	scopeFiles   = "files:serve"

	stateConnected    = "connected"
	stateDisconnected = "disconnected"
)

type deviceInfo struct {
	ID        string `json:"id"`        // random UUIDv4: names this installation, authenticates nothing
	PublicKey string `json:"publicKey"` // standard base64 of the raw 32-byte Ed25519 key
}

// connection is one (provider, account, service) this device is connected to.
type connection struct {
	ID       string    `json:"id"`
	Provider string    `json:"provider"`           // provider id from /.well-known/share-provider, else the host
	Operator string    `json:"operator,omitempty"` // legal name shown in the confirmation
	Origin   string    `json:"origin"`
	Service  string    `json:"service"`
	Account  string    `json:"account,omitempty"` // a label the person recognises, never an id
	Scopes   []string  `json:"scopes"`
	WorkerID int       `json:"workerId,omitempty"`
	State    string    `json:"state"`
	Name     string    `json:"name,omitempty"`    // what this computer is called there
	Paused   bool      `json:"paused,omitempty"`  // stops this connection's workers, nothing else
	Compute  bool      `json:"compute,omitempty"` // the local switch: off for every new connection
	Added    time.Time `json:"added"`
}

func (c connection) has(scope string) bool { return contains(c.Scopes, scope) }

type appConfig struct {
	SchemaVersion int           `json:"schemaVersion"`
	Device        deviceInfo    `json:"device"`
	Connections   []connection  `json:"connections"`
	NoDeepLink    bool          `json:"noDeepLink,omitempty"` // the person turned the lendspare:// handler off
	Compute       computeLimits `json:"compute,omitempty"`
	Language      string        `json:"language,omitempty"` // "" follows the system (internal/i18n)
}

// computeLimits are the owner's limits from the settings page; zero is the default (gpuGuard).
type computeLimits struct {
	MaxTempC    int      `json:"maxTempC,omitempty"`    // stop taking GPU work at this temperature
	BusyLoadPct int      `json:"busyLoadPct,omitempty"` // between jobs, other programs' load above this is the owner's
	OffGPUs     []string `json:"offGPUs,omitempty"`     // UUIDs of the NVIDIA cards LendSpare may not use
	From        string   `json:"from,omitempty"`        // computing hours, "HH:MM" local (schedule.go)
	Until       string   `json:"until,omitempty"`
}

// configDir is where the config, the settings, the log and the installed copy live.
func configDir() string {
	if d := os.Getenv("LENDSPARE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(userConfigBase(), "LendSpare")
}

func userConfigBase() string {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return base
}

func configPath() string { return filepath.Join(configDir(), "config.json") }

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// --- device identity -------------------------------------------------------------------

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

const secretDeviceKey = "device-key"

func secretToken(connID string) string { return "token-" + connID }

// ensureDevice creates the identity on first start. A config that names a device whose key is
// gone gets a new identity: tokens are bearer credentials and do not depend on the key.
func ensureDevice(cfg *appConfig, store secrets.Store) (bool, error) {
	if cfg.Device.ID != "" {
		if _, err := store.Get(secretDeviceKey); err == nil {
			return false, nil
		}
	}
	// The system keychain is shared by every config directory on this account: a key already
	// there is adopted, never overwritten - another config (the installed app) may depend on it.
	if priv, err := loadDeviceKey(store); err == nil {
		cfg.Device = deviceInfo{ID: newUUIDv4(), PublicKey: base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))}
		return true, nil
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return false, err
	}
	if err := store.Set(secretDeviceKey, base64.StdEncoding.EncodeToString(priv.Seed())); err != nil {
		return false, err
	}
	cfg.Device = deviceInfo{ID: newUUIDv4(), PublicKey: base64.StdEncoding.EncodeToString(pub)}
	return true, nil
}

func loadDeviceKey(store secrets.Store) (ed25519.PrivateKey, error) {
	s, err := store.Get(secretDeviceKey)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the device key is damaged")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// --- loading -----------------------------------------------------------------------------

func loadConfig() (appConfig, error) {
	cfg := appConfig{SchemaVersion: configSchema}
	b, err := os.ReadFile(configPath())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return cfg, nil
	case err != nil:
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", configPath(), err)
	}
	return cfg, nil
}

// machineName is the suggestion shown to a provider ("Gaming PC").
func machineName() string {
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return truncate(strings.TrimSpace(h), 60)
	}
	return ""
}
