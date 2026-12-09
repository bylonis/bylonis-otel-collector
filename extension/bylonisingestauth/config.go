package bylonisingestauth

import (
	"errors"
)

// Config of the bylonis_ingest_auth extension.
type Config struct {
	// Filename is the key file (see docs/msp-ingesta-org.md). Watched and reloaded on change.
	Filename string `mapstructure:"filename"`
	// Header carrying the credential. Default Authorization.
	Header string `mapstructure:"header"`
	// Scheme prefix of the credential. Default Bearer.
	Scheme string `mapstructure:"scheme"`
	// RequireOrg rejects keys that do not belong to an org (msp tenants).
	RequireOrg bool `mapstructure:"require_org"`
}

// Validate implements xconfmap.Validator.
func (c *Config) Validate() error {
	if c.Filename == "" {
		return errors.New("filename is required")
	}
	if c.Header == "" {
		return errors.New("header must not be empty")
	}
	return nil
}
