package runtimesettings

import (
	"context"
	"encoding/json"
	"fmt"
)

// Only the revision stored beside the ciphertext participates in concurrency
// control. The JSON revision stays zero, including on an update.
type settingsDocument struct {
	ciphertext []byte
	revision   int64
}

func encodeSettings(key [32]byte, value Settings) ([]byte, error) {
	value.Revision = 0
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return encryptDocument(key, raw)
}

func (d settingsDocument) decode(key [32]byte) (Settings, error) {
	raw, err := decryptDocument(key, d.ciphertext)
	if err != nil {
		return Settings{}, fmt.Errorf("decrypt runtime settings: %w", err)
	}
	// Missing fields in a legacy document inherit the current defaults.
	// Explicit zero values still go through the stored-settings checks.
	value := Default()
	if err := json.Unmarshal(raw, &value); err != nil {
		return Settings{}, fmt.Errorf("decode runtime settings: %w", err)
	}
	value.Revision = d.revision
	if err := validateStored(value); err != nil {
		return Settings{}, err
	}
	return value, nil
}

// readDocument runs under notifyMu. Convert a plaintext row in place only
// if its revision and contents still match the row we read.
func (c *Controller) readDocument(ctx context.Context) (settingsDocument, error) {
	var d settingsDocument
	var legacy []byte
	err := c.pool.QueryRow(ctx, `select document_ciphertext,document,revision from pgbase_meta.runtime_settings where singleton`).
		Scan(&d.ciphertext, &legacy, &d.revision)
	if err != nil || len(d.ciphertext) > 0 {
		return d, err
	}
	if len(legacy) == 0 {
		return settingsDocument{}, ErrInvalid
	}
	encrypted, err := encryptDocument(c.key, legacy)
	if err != nil {
		return settingsDocument{}, err
	}
	if _, err := c.pool.Exec(ctx, `update pgbase_meta.runtime_settings
		set document_ciphertext=$1,document=null
		where singleton and document_ciphertext is null and document=$2::jsonb and revision=$3`,
		encrypted, string(legacy), d.revision); err != nil {
		return settingsDocument{}, err
	}
	// Another process may have won the conversion with different ciphertext.
	// Read back both columns together for this controller's next update.
	err = c.pool.QueryRow(ctx, `select document_ciphertext,revision from pgbase_meta.runtime_settings where singleton`).
		Scan(&d.ciphertext, &d.revision)
	return d, err
}
