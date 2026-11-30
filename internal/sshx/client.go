package sshx

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

type Config struct {
	Host         string
	Port         int
	User         string
	IdentityFile string
	Timeout      time.Duration
	// ClientVersion is the SSH identification string; empty means the Go
	// library default ("SSH-2.0-Go").
	ClientVersion string
}

type Client struct {
	cfg    Config
	client *ssh.Client
}

func New(cfg Config) *Client {
	return &Client{cfg: cfg}
}

func expandHome(path string) string {
	if path == "" || path[0] != '~' {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~"))
}

func hostKeyCallback(cfg Config) (ssh.HostKeyCallback, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	known := filepath.Join(home, ".ssh", "known_hosts")
	if _, err := os.Stat(known); err != nil {
		return nil, fmt.Errorf("known_hosts not found at %s (connect once with `ssh` manually to trust the host): %w", known, err)
	}
	cb, err := knownhosts.New(known)
	if err != nil {
		return nil, err
	}
	return wrapHostKeyCallback(cb, known, cfg), nil
}

// sshCommand returns the plain `ssh` invocation that reaches the same host/port
// as cfg, so users can trust/verify a host by copy-pasting it.
func sshCommand(cfg Config) string {
	target := cfg.Host
	if cfg.User != "" {
		target = cfg.User + "@" + cfg.Host
	}
	if cfg.Port != 0 && cfg.Port != 22 {
		return fmt.Sprintf("ssh -p %d %s", cfg.Port, target)
	}
	return "ssh " + target
}

// knownHostsEntry returns the known_hosts name for cfg's host, i.e. `host` on
// port 22 or `[host]:port` otherwise, quoted so shells don't glob the brackets.
func knownHostsEntry(cfg Config) string {
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	return "'" + knownhosts.Normalize(net.JoinHostPort(cfg.Host, strconv.Itoa(port))) + "'"
}

func wrapHostKeyCallback(inner ssh.HostKeyCallback, knownHostsFile string, cfg Config) ssh.HostKeyCallback {
	sshCmd := sshCommand(cfg)
	entry := knownHostsEntry(cfg)
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := inner(hostname, remote, key)
		if err == nil {
			return nil
		}
		var keyErr *knownhosts.KeyError
		if !errors.As(err, &keyErr) {
			return err
		}
		if len(keyErr.Want) == 0 {
			return fmt.Errorf(
				"host %s is not yet trusted in %s — run `%s` once, verify the fingerprint, and accept it, then retry: %w",
				hostname, knownHostsFile, sshCmd, err)
		}
		return fmt.Errorf(
			"host key for %s has CHANGED since it was last trusted (previously recorded at %s) — this can "+
				"mean the host was reinstalled or its IP was reassigned to a different machine, or it can mean "+
				"a man-in-the-middle attack. Verify the new key's fingerprint with the node's owner/console "+
				"first; if it's expected, remove the stale entry (`ssh-keygen -R %s -f %s`) and run `%s` "+
				"once to accept and trust the new key, then retry: %w",
			hostname, keyErr.Want[0].String(), entry, knownHostsFile, sshCmd, err)
	}
}

func recordedHostKeyAlgorithms(err error) []string {
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) || len(keyErr.Want) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(keyErr.Want))
	var algos []string
	for _, want := range keyErr.Want {
		t := want.Key.Type()
		if !seen[t] {
			seen[t] = true
			algos = append(algos, t)
		}
	}
	return algos
}

func authMethods(identityFile string) ([]ssh.AuthMethod, error) {
	var signers []ssh.Signer

	if identityFile != "" {
		path := expandHome(identityFile)
		key, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading identity file %s: %w", path, err)
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			if _, _, _, _, pubErr := ssh.ParseAuthorizedKey(key); pubErr == nil {
				return nil, fmt.Errorf(
					"identity_file %s contains a public key, not a private key — point it at the "+
						"matching private key instead (usually the same filename without .pub): %w", path, err)
			}
			return nil, fmt.Errorf("parsing identity file %s: %w", path, err)
		}
		signers = append(signers, signer)
	}

	// Agent keys come after the configured identity_file, so the key the user
	// explicitly chose is tried first; servers cap auth attempts (OpenSSH's
	// MaxAuthTries defaults to 6) and a full agent can exhaust them otherwise.
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			if agentSigners, err := agent.NewClient(conn).Signers(); err == nil {
				for _, as := range agentSigners {
					dup := false
					for _, s := range signers {
						if bytes.Equal(s.PublicKey().Marshal(), as.PublicKey().Marshal()) {
							dup = true
							break
						}
					}
					if !dup {
						signers = append(signers, as)
					}
				}
			}
		}
	}

	if len(signers) == 0 {
		return nil, fmt.Errorf("no SSH auth available: set identity_file or run an ssh-agent with SSH_AUTH_SOCK")
	}
	return []ssh.AuthMethod{ssh.PublicKeys(signers...)}, nil
}

var defaultHostKeyAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSA,
}

func hostKeyAlgorithms(preferred []string) []string {
	if len(preferred) == 0 {
		return defaultHostKeyAlgorithms
	}
	seen := make(map[string]bool, len(preferred))
	algos := make([]string, 0, len(preferred)+len(defaultHostKeyAlgorithms))
	for _, a := range preferred {
		if !seen[a] {
			seen[a] = true
			algos = append(algos, a)
		}
	}
	for _, a := range defaultHostKeyAlgorithms {
		if !seen[a] {
			seen[a] = true
			algos = append(algos, a)
		}
	}
	return algos
}

func buildConfig(cfg Config, preferredHostKeyAlgos []string) (*ssh.ClientConfig, error) {
	methods, err := authMethods(cfg.IdentityFile)
	if err != nil {
		return nil, err
	}
	hkcb, err := hostKeyCallback(cfg)
	if err != nil {
		return nil, err
	}

	return &ssh.ClientConfig{
		User:              cfg.User,
		Auth:              methods,
		HostKeyCallback:   hkcb,
		HostKeyAlgorithms: hostKeyAlgorithms(preferredHostKeyAlgos),
		Timeout:           cfg.Timeout,
		ClientVersion:     cfg.ClientVersion,
	}, nil
}

func (c *Client) dial(addr string, preferredHostKeyAlgos []string) (*ssh.Client, error) {
	cfg, err := buildConfig(c.cfg, preferredHostKeyAlgos)
	if err != nil {
		return nil, err
	}
	raw, err := net.DialTimeout("tcp", addr, cfg.Timeout)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	trace := &handshakeTrace{}
	inner := cfg.HostKeyCallback
	cfg.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		trace.markHostKey()
		return inner(hostname, remote, key)
	}
	if cfg.Timeout > 0 {
		// ssh.Dial's Timeout only covers the TCP connect; bound the handshake too.
		_ = raw.SetDeadline(time.Now().Add(cfg.Timeout))
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(&tracingConn{Conn: raw, trace: trace}, addr, cfg)
	if err != nil {
		raw.Close()
		if isConnDrop(err) {
			err = trace.explain(err, c.cfg)
		}
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	_ = raw.SetDeadline(time.Time{})
	return ssh.NewClient(sshConn, chans, reqs), nil
}

func (c *Client) ensure() (*ssh.Client, error) {
	if c.client != nil {
		return c.client, nil
	}

	addr := net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port))

	conn, err := c.dial(addr, nil)
	if err != nil {
		if preferred := recordedHostKeyAlgorithms(err); len(preferred) > 0 {
			if retryConn, retryErr := c.dial(addr, preferred); retryErr == nil {
				conn, err = retryConn, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}

	c.client = conn
	return conn, nil
}

func (c *Client) Run(cmd string) (string, error) {
	conn, err := c.ensure()
	if err != nil {
		return "", err
	}

	session, err := conn.NewSession()
	if err != nil {
		c.drop()
		return "", fmt.Errorf("new session: %w", err)
	}
	defer session.Close()

	var stdout bytes.Buffer
	session.Stdout = &stdout
	if err := session.Run(cmd); err != nil {
		if _, ok := err.(*ssh.ExitError); !ok {
			c.drop()
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}

func (c *Client) drop() {
	if c.client != nil {
		_ = c.client.Close()
		c.client = nil
	}
}

func (c *Client) Close() error {
	if c.client == nil {
		return nil
	}
	err := c.client.Close()
	c.client = nil
	return err
}
