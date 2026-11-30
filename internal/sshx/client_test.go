package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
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
