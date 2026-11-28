// Package runtimesettings persists the administrator-controlled operational
// settings that can safely change while a PgBase process is serving traffic.
package runtimesettings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
	"github.com/yakisoba0728/PgBase/internal/jobs"
	"github.com/yakisoba0728/PgBase/internal/validation"
)

var ErrConflict = errors.New("runtime settings changed")
var ErrInvalid = errors.New("invalid runtime settings")

// invalidSetting stays ErrInvalid while naming the rejected settings path.
func invalidSetting(path string) error {
	return errors.Join(ErrInvalid, &validation.Error{Details: []validation.Detail{{Field: path, Code: "invalid"}}})
}

type Batch struct {
	Enabled      bool  `json:"enabled"`
	MaxRequests  int   `json:"maxRequests"`
	MaxBodyBytes int64 `json:"maxBodyBytes"`
	TimeoutMS    int   `json:"timeoutMs"`
}
type Logs struct {
	RetentionDays int    `json:"retentionDays"`
	Level         string `json:"level"`
	IncludeIP     bool   `json:"includeIP"`
	IncludeAuth   bool   `json:"includeAuth"`
}
type Proxy struct {
	TrustedProxyCIDRs []string `json:"trustedProxyCIDRs"`
}
type Backups struct {
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone"`
	Enabled  bool   `json:"enabled"`
	Keep     int    `json:"keep"`
}
type Application struct {
	Theme    string `json:"theme"`
	Accent   string `json:"accent"`
	Branding string `json:"branding"`
}
type AuthRatePolicy struct {
	AccountMaxFailures int `json:"accountMaxFailures"`
	NetworkMaxFailures int `json:"networkMaxFailures"`
	WindowSeconds      int `json:"windowSeconds"`
	BlockSeconds       int `json:"blockSeconds"`
}
type UserRatePolicy struct {
	AccountMaxFailures             int `json:"accountMaxFailures"`
	NetworkMaxFailures             int `json:"networkMaxFailures"`
	RegistrationNetworkMaxFailures int `json:"registrationNetworkMaxFailures"`
	WindowSeconds                  int `json:"windowSeconds"`
	BlockSeconds                   int `json:"blockSeconds"`
}
type RateLimits struct {
	Admin       AuthRatePolicy `json:"admin"`
	User        UserRatePolicy `json:"user"`
	Enabled     bool           `json:"enabled"`
	Rules       []APIRateRule  `json:"rules"`
	ExcludedIPs []string       `json:"excludedIPs"`
}

// APIRateRule matches a registered route pattern, optionally prefixed by an
// uppercase method. A trailing slash matches a route-pattern prefix. When
// several rules match, the most specific one applies regardless of list order:
// an exact label beats any prefix (a method-qualified exact label first), the
// longest prefix beats shorter ones, and remaining ties go to a
// method-qualified rule, then to one naming the caller's audience.
type APIRateRule struct {
	Label       string `json:"label"`
	Audience    string `json:"audience"`
	Duration    int64  `json:"duration"`
	MaxRequests int    `json:"maxRequests"`
}
type Settings struct {
	Batch       Batch       `json:"batch"`
	Logs        Logs        `json:"logs"`
	Proxy       Proxy       `json:"proxy"`
	Backups     Backups     `json:"backups"`
	Application Application `json:"application"`
	RateLimits  RateLimits  `json:"rateLimits"`
	Revision    int64       `json:"revision"`
}

// MaximumBatchBodyBytes preserves the existing 100 MiB file plus 48 MiB
// escaped record document allowance, including the JSON framing reserve.
const MaximumBatchBodyBytes int64 = 148<<20 + 4<<10

func Default() Settings {
	return Settings{Batch: Batch{Enabled: true, MaxRequests: 50, MaxBodyBytes: MaximumBatchBodyBytes, TimeoutMS: 30000}, Logs: Logs{RetentionDays: 7, Level: "info"}, Backups: Backups{Schedule: "@every 24h", Timezone: "UTC"}, Application: Application{Theme: "system"}, RateLimits: RateLimits{Admin: AuthRatePolicy{AccountMaxFailures: 5, NetworkMaxFailures: 20, WindowSeconds: 900, BlockSeconds: 900}, User: UserRatePolicy{AccountMaxFailures: 5, NetworkMaxFailures: 20, RegistrationNetworkMaxFailures: 5, WindowSeconds: 900, BlockSeconds: 900}}}
}

func validate(v Settings) error {
	if err := validateStored(v); err != nil {
		return err
	}
	if _, err := jobs.ParseScheduleInLocation(v.Backups.Schedule, v.Backups.Timezone); err != nil {
		return invalidSetting("backups")
	}
	for _, rule := range v.RateLimits.Rules {
		if !validAPIRateLabel(rule.Label) {
			return invalidSetting("rateLimits.rules")
		}
	}
	return nil
}

// Preserve reload compatibility with previously accepted labels. New writes
// must repair them, but upgrading must leave settings readable to operators.
func validateStored(v Settings) error {
	if v.Batch.MaxRequests < 1 || v.Batch.MaxRequests > 100 || v.Batch.MaxBodyBytes < 1024 || v.Batch.MaxBodyBytes > MaximumBatchBodyBytes || v.Batch.TimeoutMS < 100 || v.Batch.TimeoutMS > 300000 {
		return invalidSetting("batch")
	}
	if v.Logs.RetentionDays < 1 || v.Logs.RetentionDays > 3650 || (v.Logs.Level != "debug" && v.Logs.Level != "info" && v.Logs.Level != "warn" && v.Logs.Level != "error") {
		return invalidSetting("logs")
	}
	if v.Backups.Keep < 0 || v.Backups.Keep > 10000 || strings.TrimSpace(v.Backups.Timezone) == "" || strings.TrimSpace(v.Backups.Schedule) == "" {
		return invalidSetting("backups")
	}
	if v.Application.Theme != "system" && v.Application.Theme != "light" && v.Application.Theme != "dark" {
		return invalidSetting("application.theme")
	}
	if v.RateLimits.Admin.AccountMaxFailures < 1 || v.RateLimits.Admin.AccountMaxFailures > 10000 || v.RateLimits.Admin.NetworkMaxFailures < 1 || v.RateLimits.Admin.NetworkMaxFailures > 10000 || v.RateLimits.Admin.WindowSeconds < 1 || v.RateLimits.Admin.WindowSeconds > 86400 || v.RateLimits.Admin.BlockSeconds < 1 || v.RateLimits.Admin.BlockSeconds > 604800 || v.RateLimits.User.AccountMaxFailures < 1 || v.RateLimits.User.AccountMaxFailures > 10000 || v.RateLimits.User.NetworkMaxFailures < 1 || v.RateLimits.User.NetworkMaxFailures > 10000 || v.RateLimits.User.RegistrationNetworkMaxFailures < 1 || v.RateLimits.User.RegistrationNetworkMaxFailures > 10000 || v.RateLimits.User.WindowSeconds < 1 || v.RateLimits.User.WindowSeconds > 86400 || v.RateLimits.User.BlockSeconds < 1 || v.RateLimits.User.BlockSeconds > 604800 {
		return invalidSetting("rateLimits")
	}
	if len(v.RateLimits.Rules) > 100 || len(v.RateLimits.ExcludedIPs) > 100 {
		return invalidSetting("rateLimits")
	}
	seen := make(map[string]bool, len(v.RateLimits.Rules))
	for _, rule := range v.RateLimits.Rules {
		if len(rule.Label) == 0 || len(rule.Label) > 256 || (rule.Audience != "" && rule.Audience != "@guest" && rule.Audience != "@auth") || rule.Duration < 1 || rule.Duration > 86400 || rule.MaxRequests < 1 || rule.MaxRequests > 100000 || seen[rule.Label+"\x00"+rule.Audience] {
			return invalidSetting("rateLimits.rules")
		}
		seen[rule.Label+"\x00"+rule.Audience] = true
	}
	for _, raw := range v.RateLimits.ExcludedIPs {
		if _, err := netip.ParsePrefix(raw); err != nil {
			if _, err := netip.ParseAddr(raw); err != nil {
				return invalidSetting("rateLimits.excludedIPs")
			}
		}
	}
	for _, raw := range v.Proxy.TrustedProxyCIDRs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p != p.Masked() || p.Bits() == 0 {
			return invalidSetting("proxy.trustedProxyCIDRs")
		}
	}
	return nil
}

type Controller struct {
	pool       *database.Pool
	key        [32]byte
	ciphertext []byte // ciphertext for the locally published snapshot
	mu         sync.RWMutex
	notifyMu   sync.Mutex
	value      Settings
	// trustedProxies is value.Proxy.TrustedProxyCIDRs parsed once when value is
	// published, so per-request address resolution neither clones the settings
	// nor reparses CIDRs. It changes only together with value, under mu.
	trustedProxies []netip.Prefix
	listeners      []func(Settings)
}

const encryptionDomain = "pgbase-runtime-settings-v1"

func New(ctx context.Context, pool *database.Pool, encryptionKey []byte) (*Controller, error) {
	return NewWithTrustedProxies(ctx, pool, encryptionKey, nil)
}

// Startup proxies seed only a missing document; saved empty lists remain authoritative.
func NewWithTrustedProxies(ctx context.Context, pool *database.Pool, encryptionKey []byte, proxies []netip.Prefix) (*Controller, error) {
	if pool == nil || len(encryptionKey) < 32 {
		return nil, ErrInvalid
	}
	c := &Controller{pool: pool, key: deriveKey(encryptionKey)}
	v := Default()
	for _, prefix := range proxies {
		if !prefix.IsValid() {
			return nil, invalidSetting("proxy")
		}
		v.Proxy.TrustedProxyCIDRs = append(v.Proxy.TrustedProxyCIDRs, prefix.String())
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	ciphertext, err := encryptDocument(c.key, raw)
	if err != nil {
		return nil, err
	}
	if _, err = pool.Exec(ctx, `insert into pgbase_meta.runtime_settings(singleton,document_ciphertext) values(true,$1) on conflict(singleton) do nothing`, ciphertext); err != nil {
		return nil, err
	}
	if err = c.Reload(ctx); err != nil {
		return nil, err
	}
	return c, nil
}
func (c *Controller) Get() Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v := c.value
	return clone(v)
}

// LogRetention returns the retention and its revision from the same snapshot.
func (c *Controller) LogRetention() (time.Duration, int64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return time.Duration(c.value.Logs.RetentionDays) * 24 * time.Hour, c.value.Revision
}

// PinRevision checks that the transaction is using this controller's database
// and pins the settings row until the caller's transaction ends.
func (c *Controller) PinRevision(ctx context.Context, tx pgx.Tx, revision int64) (bool, error) {
	_, _, err := c.pool.BorrowedTransaction(database.WithTransaction(ctx, tx))
	if errors.Is(err, database.ErrTransactionDatabaseMismatch) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var pinned int64
	err = tx.QueryRow(ctx, `select revision from pgbase_meta.runtime_settings where singleton and revision=$1 for share`, revision).Scan(&pinned)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Refresh publishes settings committed by another instance.
func (c *Controller) Refresh(ctx context.Context) error {
	return c.reload(ctx, true)
}

func (c *Controller) Reload(ctx context.Context) error {
	return c.reload(ctx, false)
}

func (c *Controller) reload(ctx context.Context, onlyNewer bool) error {
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()
	if onlyNewer {
		var revision int64
		if err := c.pool.QueryRow(ctx, `select revision from pgbase_meta.runtime_settings where singleton`).Scan(&revision); err != nil {
			return err
		}
		c.mu.RLock()
		unchanged := revision <= c.value.Revision
		c.mu.RUnlock()
		if unchanged {
			return nil
		}
	}
	var ciphertext, legacy []byte
	v := Default()
	var revision int64
	if err := c.pool.QueryRow(ctx, `select document_ciphertext,document,revision from pgbase_meta.runtime_settings where singleton`).Scan(&ciphertext, &legacy, &revision); err != nil {
		return err
	}
	if len(ciphertext) == 0 {
		if len(legacy) == 0 {
			return ErrInvalid
		}
		// Not ciphertext: shadowing it left the re-read below unused, so the
		// first start after the encryption migration failed to decrypt.
		encrypted, err := encryptDocument(c.key, legacy)
		if err != nil {
			return err
		}
		_, err = c.pool.Exec(ctx, `update pgbase_meta.runtime_settings set document_ciphertext=$1,document=null where singleton and document_ciphertext is null and document=$2::jsonb and revision=$3`, encrypted, string(legacy), revision)
		if err != nil {
			return err
		}
		// A concurrent process may have completed the one-time conversion with a
		// different ciphertext. Read the authoritative encrypted row below.
		if err := c.pool.QueryRow(ctx, `select document_ciphertext,revision from pgbase_meta.runtime_settings where singleton`).Scan(&ciphertext, &revision); err != nil {
			return err
		}
	}
	raw, err := decryptDocument(c.key, ciphertext)
	if err != nil {
		return fmt.Errorf("decrypt runtime settings: %w", err)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("decode runtime settings: %w", err)
	}
	// The database revision is the concurrency authority.  A document copied
	// from an older process must never overwrite it during JSON decoding.
	v.Revision = revision
	if err := validateStored(v); err != nil {
		return err
	}
	c.mu.RLock()
	stale := v.Revision < c.value.Revision
	c.mu.RUnlock()
	if stale {
		return nil
	}
	c.mu.Lock()
	c.ciphertext = append(c.ciphertext[:0], ciphertext...)
	c.mu.Unlock()
	c.publish(v)
	return nil
}
func (c *Controller) Update(ctx context.Context, candidate Settings) (Settings, error) {
	// Serialize local commits through listener publication. Without this, two
	// successful PATCHes can commit in order but complete their asynchronous
	// runtime reconfiguration callbacks in reverse order.
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()
	current := c.Get()
	currentCiphertext := append([]byte(nil), c.ciphertext...)
	if candidate.Revision != current.Revision {
		return Settings{}, ErrConflict
	}
	if err := validate(candidate); err != nil {
		return Settings{}, err
	}
	if candidate.Backups.Schedule != current.Backups.Schedule || candidate.Backups.Timezone != current.Backups.Timezone {
		if err := jobs.ValidateExplicitScheduleLocation(candidate.Backups.Schedule, candidate.Backups.Timezone); err != nil {
			return Settings{}, invalidSetting("backups")
		}
	}
	candidate.Revision = 0
	raw, err := json.Marshal(candidate)
	if err != nil {
		return Settings{}, err
	}
	ciphertext, err := encryptDocument(c.key, raw)
	if err != nil {
		return Settings{}, err
	}
	var next int64
	err = c.pool.QueryRow(ctx, `update pgbase_meta.runtime_settings set document_ciphertext=$1,document=null,revision=revision+1,updated_at=now() where singleton and revision=$2 and document_ciphertext=$3 returning revision`, ciphertext, current.Revision, currentCiphertext).Scan(&next)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Settings{}, ErrConflict
		}
		return Settings{}, err
	}
	candidate.Revision = next
	c.mu.Lock()
	if candidate.Revision >= c.value.Revision {
		c.ciphertext = append(c.ciphertext[:0], ciphertext...)
	}
	c.mu.Unlock()
	return c.publish(candidate), nil
}

// RotateKey re-encrypts the durable document without changing its revision or
// republishing it. Callers must distribute the replacement key to every
// process before any old-key process reloads the row.
func (c *Controller) RotateKey(ctx context.Context, encryptionKey []byte) error {
	if len(encryptionKey) < 32 {
		return ErrInvalid
	}
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()
	nextKey := deriveKey(encryptionKey)
	var reencrypted []byte
	err := c.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var ciphertext []byte
		if err := tx.QueryRow(ctx, `select document_ciphertext from pgbase_meta.runtime_settings where singleton for update`).Scan(&ciphertext); err != nil {
			return err
		}
		raw, err := decryptDocument(c.key, ciphertext)
		if err != nil {
			return fmt.Errorf("decrypt runtime settings for rotation: %w", err)
		}
		reencrypted, err = encryptDocument(nextKey, raw)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `update pgbase_meta.runtime_settings set document_ciphertext=$1,document=null where singleton`, reencrypted); err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		c.key = nextKey
		c.ciphertext = append(c.ciphertext[:0], reencrypted...)
	}
	return err
}

func deriveKey(secret []byte) [32]byte {
	return sha256.Sum256(append(append([]byte(nil), secret...), []byte("\x00"+encryptionDomain)...))
}

func encryptDocument(key [32]byte, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plaintext, []byte(encryptionDomain)), nil
}

func decryptDocument(key [32]byte, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < aead.NonceSize() {
		return nil, ErrInvalid
	}
	return aead.Open(nil, ciphertext[:aead.NonceSize()], ciphertext[aead.NonceSize():], []byte(encryptionDomain))
}

// clone also turns absent lists into [] so a GET document can be PATCHed back.
func clone(v Settings) Settings {
	v.Proxy.TrustedProxyCIDRs = append([]string{}, v.Proxy.TrustedProxyCIDRs...)
	v.RateLimits.Rules = append([]APIRateRule{}, v.RateLimits.Rules...)
	v.RateLimits.ExcludedIPs = append([]string{}, v.RateLimits.ExcludedIPs...)
	return v
}

// publish installs an owned settings snapshot, then gives every listener and
// caller its own copy. The caller must hold notifyMu so publications retain
// their durable commit order.
func (c *Controller) publish(v Settings) Settings {
	c.mu.Lock()
	c.value = clone(v)
	c.trustedProxies = parseTrustedProxies(c.value.Proxy.TrustedProxyCIDRs)
	listeners := append([]func(Settings){}, c.listeners...)
	c.mu.Unlock()
	for _, listener := range listeners {
		listener(clone(v))
	}
	return clone(v)
}

// TrustedProxies returns the validated runtime snapshot in the representation
// consumed by HTTP address resolution.
// Each caller receives its own slice of the prefixes parsed at publication.
func (c *Controller) TrustedProxies() []netip.Prefix {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append(make([]netip.Prefix, 0, len(c.trustedProxies)), c.trustedProxies...)
}

func parseTrustedProxies(values []string) []netip.Prefix {
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err == nil {
			result = append(result, prefix)
		}
	}
	return result
}

// Subscribe receives committed settings snapshots. Listeners must return
// promptly; a process restart reconciles a transient runtime failure.
func (c *Controller) Subscribe(listener func(Settings)) {
	if listener == nil {
		return
	}
	c.mu.Lock()
	c.listeners = append(c.listeners, listener)
	c.mu.Unlock()
}
