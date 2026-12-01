package cfg

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   Server   `yaml:"server"`
	Database Database `yaml:"database"`
	Auth     Auth     `yaml:"auth"`
	Workers  Workers  `yaml:"workers"`
	S3       S3       `yaml:"s3"`
	Sites    Sites    `yaml:"sites"`
}

// Sites configures the translation sites the "From site" import reads (§3.9).
//
// Cookies holds one Cookie header per site, keyed by the transfetcher site ID
// (e.g. "ifreedom"). This is a single-operator app: the cookie belongs to the
// operator's own logged-in session, not to a user account, so it lives in the
// (gitignored) config file — a DB reset must not lose it and nobody pastes it
// into a form. A site without an entry here cannot be fetched: the import says
// which key to set instead of falling back to an anonymous (paywalled) fetch.
type Sites struct {
	Cookies map[string]string `yaml:"cookies"`
}

type S3 struct {
	Endpoint       string `yaml:"endpoint"`
	AccessKeyID    string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	UseSSL         bool   `yaml:"use_ssl"`
}

type Workers struct {
	Count              int `yaml:"count"`
	PollIntervalMs     int `yaml:"poll_interval_ms"`
	CancelPollMs       int `yaml:"cancel_poll_ms"`
	ReapIntervalSec    int `yaml:"reap_interval_sec"`
}

type Server struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

type Database struct {
	URL           string `yaml:"url"`
	MaxOpenConns  int    `yaml:"max_open_conns"`
	MaxIdleConns  int    `yaml:"max_idle_conns"`
	MigrationsDir string `yaml:"migrations_dir"`
}

type Auth struct {
	JWTSecret          string        `yaml:"jwt_secret"`
	SessionTTL         time.Duration `yaml:"session_ttl"`
	RegistrationOpen   bool          `yaml:"registration_open"`
	GoogleClientID     string        `yaml:"google_client_id"`
	GoogleClientSecret string        `yaml:"google_client_secret"`
	YandexClientID     string        `yaml:"yandex_client_id"`
	YandexClientSecret string        `yaml:"yandex_client_secret"`
	BaseURL            string        `yaml:"base_url"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	return &c, nil
}

func (c *Config) validate() error {
	if c.Database.URL == "" {
		return fmt.Errorf("database.url is required")
	}
	if c.Auth.JWTSecret == "" {
		return fmt.Errorf("auth.jwt_secret is required")
	}
	return nil
}

func (c *Config) Addr() string {
	return fmt.Sprintf("%s:%d", c.Server.Host, c.Server.Port)
}
