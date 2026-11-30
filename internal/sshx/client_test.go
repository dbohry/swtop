package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func startServer(t *testing.T, clientPub ssh.PublicKey) (ssh.PublicKey, int) {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if string(k.Marshal()) == string(clientPub.Marshal()) {
				return nil, nil
			}
			return nil, os.ErrPermission
		},
	}
	cfg.AddHostKey(hostSigner)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, creqs, _ := nc.Accept()
					go func() {
						for r := range creqs {
							if r.Type == "exec" {
								r.Reply(true, nil)
								ch.Write([]byte("ok\n"))
								ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								ch.Close()
							}
						}
					}()
				}
			}()
		}
	}()
	return hostSigner.PublicKey(), ln.Addr().(*net.TCPAddr).Port
}

func setupHome(t *testing.T, knownHostsLine string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(knownHostsLine+"\n"), 0o600)
	return home
}

func clientKey(t *testing.T, dir string) (string, ssh.PublicKey) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "id")
	os.WriteFile(path, pem.EncodeToMemory(block), 0o600)
	signer, _ := ssh.NewSignerFromKey(priv)
	return path, signer.PublicKey()
}

func TestNonStandardPort(t *testing.T) {
	idDir := t.TempDir()
	idPath, pub := clientKey(t, idDir)
	hostKey, port := startServer(t, pub)

	addr := "127.0.0.1:" + strconv.Itoa(port)
	setupHome(t, knownhosts.Line([]string{knownhosts.Normalize(addr)}, hostKey))

	c := New(Config{Host: "127.0.0.1", Port: port, User: "u", IdentityFile: idPath, Timeout: 2 * time.Second})
	defer c.Close()
	out, err := c.Run("true")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.TrimSpace(out) != "ok" {
		t.Fatalf("out=%q", out)
	}
}

func TestNonStandardPortUnknownHostHint(t *testing.T) {
	idDir := t.TempDir()
	idPath, pub := clientKey(t, idDir)
	hostKey, port := startServer(t, pub)
	// Recorded without the port: OpenSSH would not match it either.
	setupHome(t, knownhosts.Line([]string{"127.0.0.1"}, hostKey))

	c := New(Config{Host: "127.0.0.1", Port: port, User: "u", IdentityFile: idPath, Timeout: 2 * time.Second})
	defer c.Close()
	_, err := c.Run("true")
	if err == nil {
		t.Fatal("expected error")
	}
	want := "`ssh -p " + strconv.Itoa(port) + " u@127.0.0.1`"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error should suggest %s, got: %v", want, err)
	}
}

func TestNonStandardPortChangedKeyHint(t *testing.T) {
	idDir := t.TempDir()
	idPath, pub := clientKey(t, idDir)
	_, port := startServer(t, pub)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(otherPriv)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	setupHome(t, knownhosts.Line([]string{knownhosts.Normalize(addr)}, otherSigner.PublicKey()))

	c := New(Config{Host: "127.0.0.1", Port: port, User: "u", IdentityFile: idPath, Timeout: 2 * time.Second})
	defer c.Close()
	_, err := c.Run("true")
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{
		"`ssh-keygen -R '[127.0.0.1]:" + strconv.Itoa(port) + "'",
		"`ssh -p " + strconv.Itoa(port) + " u@127.0.0.1`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should contain %s, got: %v", want, err)
		}
	}
}

func TestSSHCommandDefaultPort(t *testing.T) {
	cfg := Config{Host: "10.0.0.1", Port: 22, User: "root"}
	if got := sshCommand(cfg); got != "ssh root@10.0.0.1" {
		t.Fatalf("got %q", got)
	}
	if got := knownHostsEntry(cfg); got != "'10.0.0.1'" {
		t.Fatalf("got %q", got)
	}
}

// dropServer accepts TCP connections and behaves per mode, then closes.
func dropServer(t *testing.T, mode string, hostSigner ssh.Signer) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				switch mode {
				case "before-banner":
					if tc, ok := c.(*net.TCPConn); ok {
						tc.SetLinger(0) // RST, like a blocklist would
					}
				case "after-banner":
					c.Write([]byte("SSH-2.0-OpenSSH_7.4\r\n"))
					buf := make([]byte, 4096)
					c.Read(buf)
				case "during-auth":
					cfg := &ssh.ServerConfig{
						ServerVersion: "SSH-2.0-OpenSSH_7.4",
						PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
							c.Close()
							return nil, os.ErrPermission
						},
					}
					cfg.AddHostKey(hostSigner)
					ssh.NewServerConn(c, cfg)
				}
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestHandshakeDropIsExplained(t *testing.T) {
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)

	cases := map[string]string{
		"before-banner": "before its SSH banner was received",
		"after-banner":  `"SSH-2.0-OpenSSH_7.4" dropped the connection during key exchange`,
		"during-auth":   `"SSH-2.0-OpenSSH_7.4" dropped the connection during authentication`,
	}
	for mode, want := range cases {
		t.Run(mode, func(t *testing.T) {
			idPath, _ := clientKey(t, t.TempDir())
			port := dropServer(t, mode, hostSigner)
			addr := "127.0.0.1:" + strconv.Itoa(port)
			setupHome(t, knownhosts.Line([]string{knownhosts.Normalize(addr)}, hostSigner.PublicKey()))

			c := New(Config{Host: "127.0.0.1", Port: port, User: "u", IdentityFile: idPath, Timeout: 2 * time.Second})
			defer c.Close()
			_, err := c.Run("true")
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("want error containing %q, got: %v", want, err)
			}
		})
	}
}

// goFilterProxy mimics an intrusion filter: it peeks at the client's SSH
// identification and resets the connection if it is the Go default,
// otherwise it forwards to backend.
func goFilterProxy(t *testing.T, backend int) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var line []byte
				b := make([]byte, 1)
				for len(line) < 256 {
					if _, err := c.Read(b); err != nil {
						return
					}
					line = append(line, b[0])
					if b[0] == '\n' {
						break
					}
				}
				if strings.HasPrefix(string(line), "SSH-2.0-Go") {
					c.(*net.TCPConn).SetLinger(0)
					return
				}
				up, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(backend))
				if err != nil {
					return
				}
				defer up.Close()
				up.Write(line)
				done := make(chan struct{}, 2)
				go func() { io.Copy(up, c); done <- struct{}{} }()
				go func() { io.Copy(c, up); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestClientVersionAvoidsGoFilter(t *testing.T) {
	idPath, pub := clientKey(t, t.TempDir())
	hostKey, backend := startServer(t, pub)
	port := goFilterProxy(t, backend)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	setupHome(t, knownhosts.Line([]string{knownhosts.Normalize(addr)}, hostKey))

	base := Config{Host: "127.0.0.1", Port: port, User: "u", IdentityFile: idPath, Timeout: 2 * time.Second}

	goDefault := New(base)
	defer goDefault.Close()
	if _, err := goDefault.Run("true"); err == nil {
		t.Fatal("expected the filter to reset the Go-default client")
	}

	withVersion := base
	withVersion.ClientVersion = "SSH-2.0-swtop"
	c := New(withVersion)
	defer c.Close()
	out, err := c.Run("true")
	if err != nil {
		t.Fatalf("run with client version: %v", err)
	}
	if strings.TrimSpace(out) != "ok" {
		t.Fatalf("out=%q", out)
	}
}
