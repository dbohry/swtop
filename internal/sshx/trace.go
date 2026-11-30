package sshx

import (
	"bytes"
	"fmt"
	"net"
	"strings"
	"sync"
)

// handshakeTrace records how far an SSH handshake got, so a bare
// "connection reset by peer" can be turned into an actionable message.
type handshakeTrace struct {
	mu          sync.Mutex
	banner      []byte // server identification line, once complete
	partial     []byte
	bannerDone  bool
	hostKeySeen bool // key exchange finished; host key was presented
}

func (t *handshakeTrace) observe(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.bannerDone {
		return
	}
	t.partial = append(t.partial, p...)
	// The server may send other lines before "SSH-"; keep the SSH- one.
	for {
		i := bytes.IndexByte(t.partial, '\n')
		if i < 0 {
			if len(t.partial) > 8192 {
				t.partial = t.partial[len(t.partial)-255:]
			}
			return
		}
		line := bytes.TrimRight(t.partial[:i], "\r")
		t.partial = t.partial[i+1:]
		if bytes.HasPrefix(line, []byte("SSH-")) {
			t.banner = append([]byte(nil), line...)
			t.bannerDone = true
			t.partial = nil
			return
		}
	}
}

func (t *handshakeTrace) markHostKey() {
	t.mu.Lock()
	t.hostKeySeen = true
	t.mu.Unlock()
}

// explain annotates a handshake error with the stage it failed in.
func (t *handshakeTrace) explain(err error, cfg Config) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !t.bannerDone:
		ident := cfg.ClientVersion
		if ident == "" {
			ident = "SSH-2.0-Go"
		}
		return fmt.Errorf("%w (the server dropped the connection before its SSH banner was received, "+
			"i.e. on connect or right after reading swtop's identification %q. If `%s` works from this "+
			"same machine, a filter on the host is likely rejecting that identification: try setting "+
			"client_version (e.g. to an OpenSSH-style string). Otherwise look for an IP block/auto-blacklist "+
			"(e.g. ASUSTOR ADM Defender, fail2ban), a firewall, hosts.deny, or sshd MaxStartups)",
			err, ident, sshCommand(cfg))
	case !t.hostKeySeen:
		return fmt.Errorf("%w (server %q dropped the connection during key exchange — usually no "+
			"common key-exchange/cipher/host-key algorithm with this client; `%s -vv` shows what the "+
			"server offers)", err, string(t.banner), sshCommand(cfg))
	default:
		return fmt.Errorf("%w (server %q dropped the connection during authentication as %q — check "+
			"that the key is in that user's authorized_keys and the server's auth log)",
			err, string(t.banner), cfg.User)
	}
}

type tracingConn struct {
	net.Conn
	trace *handshakeTrace
}

func (c *tracingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.trace.observe(p[:n])
	}
	return n, err
}

func isConnDrop(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	for _, m := range []string{"connection reset", "EOF", "broken pipe", "connection closed", "use of closed network connection"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}
