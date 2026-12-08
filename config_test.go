package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigDefaults(t *testing.T) {
	var cfg mailRelayConfig
	configDefaults(&cfg)

	assert.Equal(t, DefaultSMTPPort, cfg.SMTPPort)
	assert.Equal(t, false, cfg.SMTPStartTLS)
	assert.Equal(t, false, cfg.SMTPLoginAuthType)
	assert.Equal(t, int64(DefaultMaxEmailSize), cfg.MaxEmailSize)
	assert.Equal(t, false, cfg.SkipCertVerify)
	assert.Equal(t, DefaultLocalListenIP, cfg.LocalListenIP)
	assert.Equal(t, DefaultLocalListenPort, cfg.LocalListenPort)
	assert.Equal(t, []string{"*"}, cfg.AllowedHosts)
	assert.Equal(t, "*", cfg.AllowedSenders)
	assert.Equal(t, DefaultTimeoutSecs, cfg.TimeoutSecs)
	assert.Equal(t, DefaultSMTPTimeoutSecs, cfg.SMTPTimeoutSecs)
}

func TestValidateConfig(t *testing.T) {
	tests := []struct {
		name    string
		modify  func(cfg *mailRelayConfig)
		wantErr string
	}{
		{"defaults with server", func(_ *mailRelayConfig) {}, ""},
		{"missing smtp_server", func(cfg *mailRelayConfig) { cfg.SMTPServer = "" }, "smtp_server"},
		{"smtp_port too low", func(cfg *mailRelayConfig) { cfg.SMTPPort = 0 }, "smtp_port"},
		{"smtp_port too high", func(cfg *mailRelayConfig) { cfg.SMTPPort = 65536 }, "smtp_port"},
		{"local_listen_port too low", func(cfg *mailRelayConfig) { cfg.LocalListenPort = 0 }, "local_listen_port"},
		{"smtp_max_email_size too small", func(cfg *mailRelayConfig) { cfg.MaxEmailSize = MinEmailSizeBytes - 1 }, "smtp_max_email_size"},
		{"timeout_secs too low", func(cfg *mailRelayConfig) { cfg.TimeoutSecs = 0 }, "timeout_secs"},
		{"timeout_secs too high", func(cfg *mailRelayConfig) { cfg.TimeoutSecs = MaxTimeoutSecs + 1 }, "timeout_secs"},
		{"smtp_timeout_secs too low", func(cfg *mailRelayConfig) { cfg.SMTPTimeoutSecs = 0 }, "smtp_timeout_secs"},
		{"smtp_timeout_secs too high", func(cfg *mailRelayConfig) { cfg.SMTPTimeoutSecs = MaxTimeoutSecs + 1 }, "smtp_timeout_secs"},
		{"smtp_timeout_secs at max", func(cfg *mailRelayConfig) { cfg.SMTPTimeoutSecs = MaxTimeoutSecs }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg mailRelayConfig
			configDefaults(&cfg)
			cfg.SMTPServer = "smtp.test.com"
			tt.modify(&cfg)

			err := validateConfig(&cfg)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		wantErr  bool
		validate func(t *testing.T, cfg *mailRelayConfig)
	}{
		{
			name:     "valid config",
			filename: "testdata/valid.json",
			wantErr:  false,
			validate: func(t *testing.T, cfg *mailRelayConfig) {
				assert.Equal(t, "smtp.test.com", cfg.SMTPServer)
				assert.Equal(t, 587, cfg.SMTPPort)
				assert.Equal(t, true, cfg.SMTPStartTLS)
				assert.Equal(t, "testuser@test.com", cfg.SMTPUsername)
				assert.Equal(t, "testpassword", cfg.SMTPPassword)
				assert.Equal(t, "relay.test.com", cfg.SMTPHelo)
				assert.Equal(t, "127.0.0.1", cfg.LocalListenIP)
				assert.Equal(t, 2525, cfg.LocalListenPort)
				assert.Equal(t, []string{"test.com", "example.com"}, cfg.AllowedHosts)
				assert.Equal(t, 60, cfg.TimeoutSecs)
				assert.Equal(t, 45, cfg.SMTPTimeoutSecs)
			},
		},
		{
			name:     "minimal config with defaults",
			filename: "testdata/minimal.json",
			wantErr:  false,
			validate: func(t *testing.T, cfg *mailRelayConfig) {
				assert.Equal(t, "smtp.minimal.com", cfg.SMTPServer)
				assert.Equal(t, "user@minimal.com", cfg.SMTPUsername)
				assert.Equal(t, "password", cfg.SMTPPassword)
				// Check that defaults are applied
				assert.Equal(t, DefaultSMTPPort, cfg.SMTPPort)
				assert.Equal(t, DefaultLocalListenIP, cfg.LocalListenIP)
				assert.Equal(t, DefaultLocalListenPort, cfg.LocalListenPort)
				assert.Equal(t, []string{"*"}, cfg.AllowedHosts)
				assert.Equal(t, DefaultSMTPTimeoutSecs, cfg.SMTPTimeoutSecs)
			},
		},
		{
			name:     "invalid JSON",
			filename: "testdata/invalid.json",
			wantErr:  true,
			validate: nil,
		},
		{
			name:     "nonexistent file",
			filename: "testdata/nonexistent.json",
			wantErr:  true,
			validate: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadConfig(tt.filename)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Nil(t, cfg)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, cfg)

			if tt.validate != nil {
				tt.validate(t, cfg)
			}
		})
	}
}
