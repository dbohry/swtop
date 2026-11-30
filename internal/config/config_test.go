package config

import (
	"os"
	"testing"
)

func TestServersSectionLoads(t *testing.T) {
	yaml := `
poll_interval: 2s
ssh:
  user: pi
  identity_file: ~/.ssh/id_rsa
  port: 22

servers:
  - name: server-1
    address: 10.0.1.1
  - name: server-2
    address: 10.0.1.2

nodes:
  - name: saturn
    address: 192.168.178.10
    role: manager
`
	f, err := os.CreateTemp("", "swtop-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(yaml)
	f.Close()

	cfg, err := Load(f.Name())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if len(cfg.Nodes) != 1 || !cfg.Nodes[0].Docker {
		t.Fatalf("expected 1 docker-enabled node, got %+v", cfg.Nodes)
	}
	if len(cfg.Servers) != 2 {
		t.Fatalf("expected 2 servers, got %+v", cfg.Servers)
	}
	for _, s := range cfg.Servers {
		if s.Docker {
			t.Errorf("server %q should not be docker-enabled", s.Name)
		}
		if s.User != "pi" || s.Port != 22 {
			t.Errorf("server %q did not inherit ssh defaults: %+v", s.Name, s)
		}
	}
}

func TestDuplicateNameAcrossNodesAndServers(t *testing.T) {
	yaml := `
nodes:
  - name: dup
    address: 10.0.0.1
servers:
  - name: dup
    address: 10.0.0.2
`
	f, err := os.CreateTemp("", "swtop-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(yaml)
	f.Close()

	if _, err := Load(f.Name()); err == nil {
		t.Fatal("expected error for duplicate name across nodes/servers")
	}
}

func TestPerServerPortOverride(t *testing.T) {
	yaml := `
ssh:
  user: pi
  port: 22
servers:
  - name: server-1
    address: 10.0.1.1
  - name: asustor
    address: 192.168.178.9
    user: dbohry
    port: 38833
`
	f, err := os.CreateTemp(t.TempDir(), "swtop-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(yaml)
	f.Close()

	cfg, err := Load(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Servers[0]; got.Port != 22 || got.User != "pi" {
		t.Fatalf("server-1: port=%d user=%q, want 22/pi", got.Port, got.User)
	}
	if got := cfg.Servers[1]; got.Port != 38833 || got.User != "dbohry" {
		t.Fatalf("asustor: port=%d user=%q, want 38833/dbohry", got.Port, got.User)
	}
}

func loadString(t *testing.T, yaml string) (*Config, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "swtop-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(yaml)
	f.Close()
	return Load(f.Name())
}

func TestAddressWithPort(t *testing.T) {
	cfg, err := loadString(t, `
servers:
  - name: asustor
    address: 192.168.178.9:38833
  - name: v6
    address: "[fe80::1]:2222"
  - name: plain-v6
    address: "fe80::2"
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		addr string
		port int
	}{{"192.168.178.9", 38833}, {"fe80::1", 2222}, {"fe80::2", 22}}
	for i, w := range want {
		if got := cfg.Servers[i]; got.Address != w.addr || got.Port != w.port {
			t.Fatalf("server %d: %s:%d, want %s:%d", i, got.Address, got.Port, w.addr, w.port)
		}
	}
}

func TestAddressPortConflict(t *testing.T) {
	_, err := loadString(t, `
servers:
  - name: asustor
    address: 192.168.178.9:38833
    port: 22
`)
	if err == nil {
		t.Fatal("expected conflicting port error")
	}
}

func TestSSHTimeoutDefault(t *testing.T) {
	cfg, err := loadString(t, "servers:\n  - address: 10.0.0.1\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SSH.Timeout.AsDuration().Seconds() != 5 {
		t.Fatalf("timeout = %v", cfg.SSH.Timeout.AsDuration())
	}
}

func TestClientVersion(t *testing.T) {
	cfg, err := loadString(t, `
ssh:
  user: pi
servers:
  - name: a
    address: 10.0.0.1
  - name: b
    address: 10.0.0.2
    client_version: SSH-2.0-OpenSSH_9.6
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Servers[0].ClientVersion; got != DefaultClientVersion {
		t.Fatalf("a: %q", got)
	}
	if got := cfg.Servers[1].ClientVersion; got != "SSH-2.0-OpenSSH_9.6" {
		t.Fatalf("b: %q", got)
	}
	if _, err := loadString(t, "servers:\n  - address: 10.0.0.1\n    client_version: swtop\n"); err == nil {
		t.Fatal("expected invalid client_version error")
	}
}
