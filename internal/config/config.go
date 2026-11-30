package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Duration time.Duration

func (d Duration) AsDuration() time.Duration { return time.Duration(d) }

func (d *Duration) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

type SSHDefaults struct {
	User         string   `yaml:"user"`
	IdentityFile string   `yaml:"identity_file"`
	Port         int      `yaml:"port"`
	Timeout      Duration `yaml:"timeout"`
	// ClientVersion is the SSH identification string swtop sends. Some
	// intrusion filters reset connections from the Go SSH library's default
	// ("SSH-2.0-Go"), so swtop identifies itself instead.
	ClientVersion string `yaml:"client_version"`
}

// DefaultClientVersion is the SSH identification string used unless
// overridden by ssh.client_version or a host's client_version.
const DefaultClientVersion = "SSH-2.0-swtop"

type NodeConfig struct {
	Name         string `yaml:"name"`
	Address      string `yaml:"address"`
	Role         string `yaml:"role"`
	User         string `yaml:"user"`
	IdentityFile string `yaml:"identity_file"`
	Port         int    `yaml:"port"`
	// ClientVersion overrides ssh.client_version for this host.
	ClientVersion string `yaml:"client_version"`

	Docker bool `yaml:"-"`
}

type Config struct {
	PollInterval Duration     `yaml:"poll_interval"`
	SSH          SSHDefaults  `yaml:"ssh"`
	Nodes        []NodeConfig `yaml:"nodes"`
	Servers      []NodeConfig `yaml:"servers"`
}

func defaults() Config {
	return Config{
		PollInterval: Duration(2 * time.Second),
		SSH: SSHDefaults{
			User:          "root",
			Port:          22,
			Timeout:       Duration(5 * time.Second),
			ClientVersion: DefaultClientVersion,
		},
	}
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	cfg := defaults()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	if len(cfg.Nodes) == 0 && len(cfg.Servers) == 0 {
		return nil, fmt.Errorf("config must define at least one host under 'nodes' or 'servers'")
	}

	if err := applyDefaults(cfg.Nodes, cfg.SSH, true); err != nil {
		return nil, err
	}
	if err := applyDefaults(cfg.Servers, cfg.SSH, false); err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(cfg.Nodes)+len(cfg.Servers))
	for _, n := range cfg.Nodes {
		seen[n.Name] = true
	}
	for _, n := range cfg.Servers {
		if seen[n.Name] {
			return nil, fmt.Errorf("duplicate host name %q across 'nodes'/'servers'", n.Name)
		}
		seen[n.Name] = true
	}

	if cfg.SSH.Timeout.AsDuration() <= 0 {
		cfg.SSH.Timeout = Duration(5 * time.Second)
	}
	if cfg.PollInterval.AsDuration() <= 0 {
		cfg.PollInterval = Duration(2 * time.Second)
	}

	return &cfg, nil
}

func applyDefaults(nodes []NodeConfig, ssh SSHDefaults, docker bool) error {
	for i := range nodes {
		n := &nodes[i]
		if n.Name == "" {
			n.Name = n.Address
		}
		if n.Address == "" {
			return fmt.Errorf("host %q is missing an address", n.Name)
		}
		// Accept "host:port" (or "[v6]:port") in address as a shorthand for
		// the port field.
		if host, portStr, err := net.SplitHostPort(n.Address); err == nil {
			p, err := strconv.Atoi(portStr)
			if err != nil || p <= 0 || p > 65535 {
				return fmt.Errorf("host %q has an invalid port in address %q", n.Name, n.Address)
			}
			if n.Port != 0 && n.Port != p {
				return fmt.Errorf("host %q sets port %d but address %q says %d", n.Name, n.Port, n.Address, p)
			}
			n.Address, n.Port = host, p
		}
		if n.User == "" {
			n.User = ssh.User
		}
		if n.Port == 0 {
			n.Port = ssh.Port
		}
		if n.Port <= 0 || n.Port > 65535 {
			return fmt.Errorf("host %q has an invalid port %d", n.Name, n.Port)
		}
		if n.IdentityFile == "" {
			n.IdentityFile = ssh.IdentityFile
		}
		if n.ClientVersion == "" {
			n.ClientVersion = ssh.ClientVersion
		}
		if n.ClientVersion == "" {
			n.ClientVersion = DefaultClientVersion
		}
		if !strings.HasPrefix(n.ClientVersion, "SSH-2.0-") || strings.ContainsAny(n.ClientVersion, "\r\n") ||
			len(n.ClientVersion) > 253 {
			return fmt.Errorf("host %q: client_version %q must start with \"SSH-2.0-\" and fit on one line",
				n.Name, n.ClientVersion)
		}
		n.Docker = docker
	}
	return nil
}
