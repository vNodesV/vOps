package ssh

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// testSSHServer starts a minimal in-process SSH server on 127.0.0.1:0 that
// accepts any public key and handles "exec" requests by writing canned
// stdout/stderr bytes (or erroring) based on the requested command string.
// It returns the listener's host and port; the listener is closed
// automatically via t.Cleanup.
func testSSHServer(t *testing.T) (host string, port int) {
	t.Helper()

	hostKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil // accept any key for this test
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go handleTestConn(nc, cfg)
		}
	}()

	h, p, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split addr: %v", err)
	}
	portNum, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return h, portNum
}

func handleTestConn(nc net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)

	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go handleTestSession(ch, chReqs)
	}
}

type execRequest struct {
	Command string
}

func handleTestSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		var er execRequest
		_ = ssh.Unmarshal(req.Payload, &er)
		if req.WantReply {
			_ = req.Reply(true, nil)
		}

		exitCode := 0
		switch {
		case strings.Contains(er.Command, "ok-binary"):
			_, _ = ch.Write(bytes.Repeat([]byte{0x00, 0x01, 0x02, 0xFF}, 1024))
		case strings.Contains(er.Command, "fail"):
			_, _ = ch.Stderr().Write([]byte("boom: something went wrong"))
			exitCode = 1
		default:
			_, _ = ch.Write([]byte("default-output"))
		}

		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(exitCode)}))
		_ = ch.Close()
		return
	}
}

// dialTestClient connects to the in-process test server, bypassing the
// production known_hosts logic (equivalent to the "no known_hosts
// configured" insecure fallback path) since the test server's host key is
// ephemeral and never persisted anywhere.
func dialTestClient(t *testing.T, host string, port int) *Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	cfg := &ssh.ClientConfig{
		User:            "test",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec // test-only
	}
	conn, err := ssh.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)), cfg)
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	return &Client{c: conn}
}

func TestRunBinary_StreamsBinaryStdout(t *testing.T) {
	host, port := testSSHServer(t)
	c := dialTestClient(t, host, port)
	defer c.Close()

	var buf bytes.Buffer
	if err := c.RunBinary("ok-binary", "", &buf); err != nil {
		t.Fatalf("RunBinary: %v", err)
	}
	want := bytes.Repeat([]byte{0x00, 0x01, 0x02, 0xFF}, 1024)
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("stdout mismatch: got %d bytes, want %d bytes", buf.Len(), len(want))
	}
}

func TestRunBinary_NonZeroExitReturnsErrorWithStderr(t *testing.T) {
	host, port := testSSHServer(t)
	c := dialTestClient(t, host, port)
	defer c.Close()

	var buf bytes.Buffer
	err := c.RunBinary("fail", "", &buf)
	if err == nil {
		t.Fatal("expected error on non-zero exit, got nil")
	}
	if !strings.Contains(err.Error(), "boom: something went wrong") {
		t.Fatalf("expected stderr context in error, got: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected no stdout bytes on failure, got %d", buf.Len())
	}
}

func TestBoundedBuffer_RetainsOnlyTail(t *testing.T) {
	b := newBoundedBuffer(8)
	_, _ = b.Write([]byte("0123456789ABCDEF"))
	if got := b.String(); got != "89ABCDEF" {
		t.Fatalf("bounded buffer = %q, want %q", got, "89ABCDEF")
	}
}
