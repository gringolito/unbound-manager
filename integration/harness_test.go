//go:build integration

// Package integration_test drives the service against a real Unbound. run.sh runs it as root in a
// throwaway container, because it rewrites /etc/unbound.
package integration_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"
)

const (
	mainConfig  = "/etc/unbound/unbound.conf"
	extraConfig = "/etc/unbound/unbound.conf.d/zz-integration.conf"
	managedDir  = "/etc/unbound/unbound-manager.d"
	zonesFile   = managedDir + "/stub-zones.conf"

	serviceBinary = "/it/unbound-manager"
	serviceURL    = "https://127.0.0.1:8443/api/v1"
)

func TestMain(m *testing.M) {
	if err := prepare(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	os.Exit(m.Run())
}

func prepare() error {
	version, err := exec.CommandContext(context.Background(), "unbound", "-V").Output()
	if err != nil {
		return fmt.Errorf("unbound -V: %w", err)
	}

	first, _, _ := strings.Cut(string(version), "\n")
	fmt.Println("Unbound", first)

	main, err := os.OpenFile(mainConfig, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(main, "include-toplevel: \"%s/*.conf\"\n", managedDir)
	if err != nil {
		return err
	}

	return main.Close()
}

type env struct {
	t       *testing.T
	dir     string
	unbound *supervisor
	service *service
	key     *ecdsa.PrivateKey
	client  *http.Client
}

// setup starts a fresh Unbound and service. Every test ends by checking that the service left
// alone the files it doesn't own, and kept its token and the TLS key out of its log.
func setup(t *testing.T) *env {
	t.Helper()

	writeFile(t, extraConfig, "server:\n  interface: 127.0.0.1\n  interface: ::1\n  module-config: \"iterator\"\n"+
		"  do-not-query-localhost: no\n  use-syslog: no\n", 0o644)

	uid, _ := account(t, "unbound-manager")
	_, gid := account(t, "unbound")

	require.NoError(t, os.RemoveAll(managedDir))
	require.NoError(t, os.Mkdir(managedDir, 0o755)) //nolint:gosec // Unbound reads it
	require.NoError(t, os.Chown(managedDir, uid, gid))
	require.NoError(t, os.Chmod(managedDir, 0o755)) //nolint:gosec // Unbound reads it

	// t.TempDir's parent is closed to the service's user.
	dir, err := os.MkdirTemp("", "it") //nolint:usetesting // see above
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
	require.NoError(t, os.Chmod(dir, 0o755)) //nolint:gosec // the service reads it
	require.NoError(t, os.Chown(dir, uid, gid))

	e := &env{t: t, dir: dir, unbound: &supervisor{t: t}}
	e.writeCredentials()
	e.unbound.start()
	t.Cleanup(e.unbound.stop)

	return e
}

func account(t *testing.T, name string) (uid, gid int) {
	t.Helper()

	u, err := user.Lookup(name)
	require.NoError(t, err)
	uid, err = strconv.Atoi(u.Uid)
	require.NoError(t, err)
	gid, err = strconv.Atoi(u.Gid)
	require.NoError(t, err)

	return uid, gid
}

func writeFile(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()

	require.NoError(t, os.WriteFile(path, []byte(content), mode))
	require.NoError(t, os.Chmod(path, mode))
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // the test's own paths
	require.NoError(t, err)

	return string(data)
}

func (e *env) writeCredentials() {
	t := e.t
	t.Helper()

	tlsKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &tlsKey.PublicKey, tlsKey)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(tlsKey)
	require.NoError(t, err)

	e.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	publicDER, err := x509.MarshalPKIXPublicKey(&e.key.PublicKey)
	require.NoError(t, err)

	for name, block := range map[string]*pem.Block{
		"tls.crt":   {Type: "CERTIFICATE", Bytes: certificate},
		"tls.key":   {Type: "EC PRIVATE KEY", Bytes: keyDER},
		"token.pub": {Type: "PUBLIC KEY", Bytes: publicDER},
	} {
		writeFile(t, filepath.Join(e.dir, name), string(pem.EncodeToMemory(block)), 0o644)
	}

	parsed, err := x509.ParseCertificate(certificate)
	require.NoError(t, err)

	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	e.client = &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DisableKeepAlives: true},
		Timeout:   time.Minute,
	}
}

func (e *env) flags() map[string]string {
	return map[string]string{
		"listen":    "127.0.0.1:8443",
		"tls-cert":  filepath.Join(e.dir, "tls.crt"),
		"tls-key":   filepath.Join(e.dir, "tls.key"),
		"token-key": filepath.Join(e.dir, "token.pub"),
		"debug":     "true",
	}
}

// command runs the service as its own user, with a umask that would hide new files from Unbound.
func (e *env) command(flags map[string]string) *exec.Cmd {
	e.t.Helper()

	args := make([]string, 0, 3+len(flags))
	args = append(args, "-c", `umask 077; exec "$0" "$@"`, serviceBinary)

	for name, value := range flags {
		args = append(args, "-"+name+"="+value)
	}

	uid, gid := account(e.t, "unbound-manager")
	_, unbound := account(e.t, "unbound")
	// The service outlives the test's context until its cleanup stops it.
	cmd := exec.CommandContext(context.WithoutCancel(e.t.Context()), "sh", args...) //nolint:gosec // the test's own arguments
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{ //nolint:gosec // small system IDs
			Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{uint32(unbound)}, //nolint:gosec // small IDs
		},
	}

	return cmd
}

type service struct {
	cmd    *exec.Cmd
	log    *syncBuffer
	exited chan struct{}
}

type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

func (e *env) startService(overrides ...func(map[string]string)) {
	t := e.t
	t.Helper()

	flags := e.flags()
	for _, override := range overrides {
		override(flags)
	}

	s := &service{cmd: e.command(flags), log: &syncBuffer{}, exited: make(chan struct{})}
	s.cmd.Stderr = s.log
	require.NoError(t, s.cmd.Start())

	go func() {
		defer close(s.exited)

		_ = s.cmd.Wait()
	}()

	e.service = s
	foreign := foreignFiles(t)

	t.Cleanup(func() {
		e.stopService()
		assert.Equal(t, foreign, foreignFiles(t), "files the service doesn't own")
		assert.NotContains(t, s.log.String(), "eyJ", "a token in the log")
		assert.NotContains(t, s.log.String(), "PRIVATE KEY")

		if t.Failed() {
			t.Log("service log:\n" + s.log.String())
		}
	})

	require.Eventually(t, func() bool {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", flags["listen"])
		if err != nil {
			return false
		}

		return conn.Close() == nil
	}, 10*time.Second, 20*time.Millisecond, "the service didn't start: %s", s.log)
}

func (e *env) stopService() {
	select {
	case <-e.service.exited:
		return
	default:
	}

	require.NoError(e.t, e.service.cmd.Process.Signal(syscall.SIGTERM))

	select {
	case <-e.service.exited:
		assert.True(e.t, e.service.cmd.ProcessState.Success(), "the service's exit: %s", e.service.cmd.ProcessState)
	case <-time.After(10 * time.Second):
		e.t.Error("the service didn't shut down", e.service.cmd.Process.Kill())
	}
}

// foreignFiles hashes everything under /etc/unbound that the service doesn't own.
func foreignFiles(t *testing.T) map[string]string {
	t.Helper()

	files := map[string]string{}

	require.NoError(t, filepath.WalkDir("/etc/unbound", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == managedDir {
			if path == managedDir {
				return fs.SkipDir
			}

			return err
		}

		if d.IsDir() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		data, err := os.ReadFile(path) //nolint:gosec // walking /etc/unbound
		if err != nil {
			return err
		}

		files[path] = fmt.Sprintf("%s %x", info.Mode(), sha256.Sum256(data))

		return nil
	}))

	return files
}

func (e *env) token() string {
	e.t.Helper()

	token, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"sub": "ci-runner", "scope": "unbound:write", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(e.key)
	require.NoError(e.t, err)

	return token
}

func (e *env) call(method, path, body string) (int, string) {
	e.t.Helper()

	status, data, err := e.send(method, path, body, e.token())
	require.NoError(e.t, err)

	return status, data
}

// send makes one request without failing the test, so that it can run on any goroutine.
func (e *env) send(method, path, body, token string) (int, string, error) {
	request, err := http.NewRequestWithContext(e.t.Context(), method, serviceURL+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}

	request.Header.Set("Authorization", "Bearer "+token)

	response, err := e.client.Do(request)
	if err != nil {
		return 0, "", err
	}

	data, err := io.ReadAll(response.Body)

	return response.StatusCode, string(data), errors.Join(err, response.Body.Close())
}

// supervisor restarts Unbound when it fails, as systemd does with Ubuntu's unit.
type supervisor struct {
	t        *testing.T
	log      syncBuffer
	mu       sync.Mutex
	cmd      *exec.Cmd
	stopping bool
	restarts int
	done     chan struct{}
}

func (s *supervisor) start() {
	s.t.Helper()

	s.mu.Lock()
	s.stopping = false
	s.mu.Unlock()

	s.done = make(chan struct{})

	go s.run()

	s.waitUntilAnswering()
}

func (s *supervisor) run() {
	defer close(s.done)

	for {
		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			return
		}

		cmd := exec.CommandContext(context.WithoutCancel(s.t.Context()), "unbound", "-d")
		cmd.Stdout, cmd.Stderr = &s.log, &s.log
		err := cmd.Start()
		s.cmd = cmd
		s.mu.Unlock()

		if err != nil {
			s.t.Error(err)
			return
		}

		if err := cmd.Wait(); err == nil {
			return
		}

		s.mu.Lock()
		if !s.stopping {
			s.restarts++
		}
		s.mu.Unlock()

		// Ubuntu's unit leaves systemd's default restart delay.
		time.Sleep(100 * time.Millisecond)
	}
}

func (s *supervisor) restartCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.restarts
}

func (s *supervisor) waitUntilAnswering() {
	s.t.Helper()

	require.Eventually(s.t, func() bool {
		return exec.CommandContext(s.t.Context(), "unbound-control", "status").Run() == nil
	}, 10*time.Second, 50*time.Millisecond, "Unbound didn't start: %s", &s.log)
}

func (s *supervisor) stop() {
	s.mu.Lock()
	s.stopping = true
	// Fails when Unbound has already exited, which is as good as stopped.
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	s.mu.Unlock()

	<-s.done

	if s.t.Failed() {
		s.t.Log("unbound log:\n" + s.log.String())
	}
}

// stubServer answers every A query with its own answer and counts the queries it gets.
type stubServer struct {
	mu      sync.Mutex
	queries map[string]int
}

func startStub(t *testing.T, address, answer string) *stubServer {
	t.Helper()

	conn, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", address+":53")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })

	stub := &stubServer{queries: map[string]int{}}
	ip := netip.MustParseAddr(answer).As4()

	go func() {
		buffer := make([]byte, 1500)

		for {
			n, from, err := conn.ReadFrom(buffer)
			if err != nil {
				return
			}

			var query dnsmessage.Message
			if query.Unpack(buffer[:n]) != nil || len(query.Questions) != 1 {
				continue
			}

			question := query.Questions[0]

			stub.mu.Lock()
			stub.queries[question.Name.String()]++
			stub.mu.Unlock()

			reply := dnsmessage.Message{
				ID:            query.ID,
				Response:      true,
				Authoritative: true,
				Questions:     query.Questions,
			}
			if question.Type == dnsmessage.TypeA {
				reply.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: question.Name, Class: question.Class, TTL: 3600},
					Body:   &dnsmessage.AResource{A: ip},
				}}
			}

			packed, err := reply.Pack()
			if err == nil {
				_, _ = conn.WriteTo(packed, from)
			}
		}
	}()

	return stub
}

func (s *stubServer) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.queries[name]
}

// lookup asks Unbound for the name's IPv4 address, and returns "" when it has none.
func lookup(t *testing.T, name string) string {
	t.Helper()

	resolver := net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, "127.0.0.1:53")
		},
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	addresses, err := resolver.LookupNetIP(ctx, "ip4", name)
	if err != nil {
		return ""
	}

	require.Len(t, addresses, 1)

	return addresses[0].Unmap().String()
}
