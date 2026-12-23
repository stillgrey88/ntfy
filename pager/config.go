package main

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v2"
)

// Notify settings (see README.md)
const (
	NotifyModeTemp   = "temp"   // temporary toast: disappears automatically after Duration seconds
	NotifyModeSticky = "sticky" // stays on screen until the user closes it
)

// Config is the pager config file structure (default: %APPDATA%\ntfy\pager.yml)
type Config struct {
	BaseURL        string       `yaml:"base-url"`
	Topics         []string     `yaml:"topics"`
	User           string       `yaml:"user"`  // username[:password]
	Token          string       `yaml:"token"` // access token
	Since          string       `yaml:"since"`
	FilterPriority string       `yaml:"filter-priority"`
	Notify         NotifyConfig `yaml:"notify"`

}

// NotifyConfig describes how popup notifications are displayed
type NotifyConfig struct {
	Mode     string `yaml:"mode"`     // temp | sticky
	Duration int    `yaml:"duration"` // seconds, only used in temp mode
	Topmost  *bool  `yaml:"topmost"`  // display above all windows
}

// newDefaultConfig returns a config with sane defaults
func newDefaultConfig() *Config {
	topmost := true
	return &Config{
		BaseURL: "https://ntfy.sh",
		Topics:  nil,
		Since:   "all",
		Notify: NotifyConfig{
			Mode:     NotifyModeTemp,
			Duration: 10,
			Topmost:  &topmost,
		},
	}
}

// normalize fixes invalid/missing values
func (c *Config) normalize() {
	if c.BaseURL == "" {
		c.BaseURL = "https://ntfy.sh"
	}
	if c.Notify.Mode != NotifyModeTemp && c.Notify.Mode != NotifyModeSticky {
		c.Notify.Mode = NotifyModeTemp
	}
	if c.Notify.Duration <= 0 {
		c.Notify.Duration = 10
	}
	if c.Notify.Topmost == nil {
		t := true
		c.Notify.Topmost = &t
	}
	topics := make([]string, 0, len(c.Topics))
	for _, t := range c.Topics {
		if t = strings.TrimSpace(t); t != "" {
			topics = append(topics, t)
		}
	}
	c.Topics = topics
}

// isSticky returns whether notifications should stay until closed
func (c *Config) isSticky() bool {
	return c.Notify.Mode == NotifyModeSticky
}

// isTopmost returns whether notifications should be shown above all windows
func (c *Config) isTopmost() bool {
	return c.Notify.Topmost == nil || *c.Notify.Topmost
}

// priorityMin returns the numeric minimum priority for the filter (0 = off)
func (c *Config) priorityMin() int {
	switch strings.ToLower(strings.TrimSpace(c.FilterPriority)) {
	case "min", "minimum", "1":
		return 1
	case "low", "2":
		return 2
	case "default", "3":
		return 3
	case "high", "4":
		return 4
	case "urgent", "max", "5":
		return 5
	default:
		return 0
	}
}

// defaultConfigFilename returns %APPDATA%\ntfy\pager.yml (or a sensible fallback)
func defaultConfigFilename() string {
	dir, err := os.UserConfigDir() // %APPDATA% on Windows, ~/.config on Linux
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".ntfy")
	}
	return filepath.Join(dir, "ntfy", "pager.yml")
}

// loadConfigFile loads the YAML config file; a missing file is not an error
func loadConfigFile(filename string) (*Config, error) {
	c := newDefaultConfig()
	b, err := os.ReadFile(filename)
	if os.IsNotExist(err) {
		return c, nil
	} else if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, err
	}
	c.normalize()
	return c, nil
}

// save writes the config file, creating the directory if needed
func (c *Config) save(filename string) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return err
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(filename, b, 0600)
}
