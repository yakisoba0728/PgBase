// Package runtimesettings persists the administrator-controlled operational
// settings that can safely change while a PgBase process is serving traffic.
package runtimesettings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
)

var ErrConflict = errors.New("runtime settings changed")
var ErrInvalid = errors.New("invalid runtime settings")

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
	const (
		accountFailures = 5
		networkFailures = 20
		windowSeconds   = 15 * 60
		blockSeconds    = 15 * 60
	)
	return Settings{
		Batch:       Batch{Enabled: true, MaxRequests: 50, MaxBodyBytes: MaximumBatchBodyBytes, TimeoutMS: 30000},
		Logs:        Logs{RetentionDays: 7, Level: "info"},
		Backups:     Backups{Schedule: "@every 24h", Timezone: "UTC"},
		Application: Application{Theme: "system"},
		RateLimits: RateLimits{
			Admin: AuthRatePolicy{
				AccountMaxFailures: accountFailures,
				NetworkMaxFailures: networkFailures,
				WindowSeconds:      windowSeconds,
				BlockSeconds:       blockSeconds,
			},
			User: UserRatePolicy{
				AccountMaxFailures:             accountFailures,
				NetworkMaxFailures:             networkFailures,
				RegistrationNetworkMaxFailures: 5,
				WindowSeconds:                  windowSeconds,
				BlockSeconds:                   blockSeconds,
			},
		},
	}
}

type Controller struct {
	pool *database.Pool
	// Serialize durable changes and the ensuing notifications. No database
	// call or listener runs while the snapshot lock mu is held.
	notifyMu sync.Mutex
	key      [32]byte

	mu         sync.RWMutex
	value      Settings
	ciphertext []byte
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
	ciphertext, err := encodeSettings(c.key, v)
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
	return clone(c.value)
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
	document, err := c.readDocument(ctx)
	if err != nil {
		return err
	}
	value, err := document.decode(c.key)
	if err != nil {
		return err
	}
	c.publish(value, document.ciphertext)
	return nil
}

func (c *Controller) Update(ctx context.Context, candidate Settings) (Settings, error) {
	// Serialize local commits through listener publication. Without this, two
	// successful PATCHes can commit in order but complete their asynchronous
	// runtime reconfiguration callbacks in reverse order.
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()
	// Only the concurrency token and prior backup configuration are needed
	// here. notifyMu keeps the ciphertext stable until the update finishes.
	c.mu.RLock()
	revision, backups, previous := c.value.Revision, c.value.Backups, c.ciphertext
	c.mu.RUnlock()
	if candidate.Revision != revision {
		return Settings{}, ErrConflict
	}
	if err := validateUpdate(candidate, backups); err != nil {
		return Settings{}, err
	}
	ciphertext, err := encodeSettings(c.key, candidate)
	if err != nil {
		return Settings{}, err
	}
	err = c.pool.QueryRow(ctx, `update pgbase_meta.runtime_settings
		set document_ciphertext=$1,document=null,revision=revision+1,updated_at=now()
		where singleton and revision=$2 and document_ciphertext=$3 returning revision`,
		ciphertext, revision, previous).Scan(&candidate.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return Settings{}, ErrConflict
	}
	if err != nil {
		return Settings{}, err
	}
	return c.publish(candidate, ciphertext), nil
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
		c.mu.Lock()
		c.ciphertext = append(c.ciphertext[:0], reencrypted...)
		c.mu.Unlock()
	}
	return err
}

func deriveKey(secret []byte) [32]byte {
	return sha256.Sum256(append(append([]byte(nil), secret...), []byte("\x00"+encryptionDomain)...))
}

func documentAEAD(key [32]byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func encryptDocument(key [32]byte, plaintext []byte) ([]byte, error) {
	aead, err := documentAEAD(key)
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
	aead, err := documentAEAD(key)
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
func (c *Controller) publish(v Settings, ciphertext []byte) Settings {
	owned := clone(v)
	proxies := parseTrustedProxies(owned.Proxy.TrustedProxyCIDRs)
	c.mu.Lock()
	if owned.Revision < c.value.Revision {
		current := c.value
		c.mu.Unlock()
		return clone(current)
	}
	c.value = owned
	c.trustedProxies = proxies
	c.ciphertext = append(c.ciphertext[:0], ciphertext...)
	listeners := append([]func(Settings){}, c.listeners...)
	c.mu.Unlock()

	// A listener can also hold the caller's original Settings. Always derive
	// subsequent copies from the committed snapshot, even if that input changes.
	for _, listener := range listeners {
		listener(clone(owned))
	}
	return clone(owned)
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
