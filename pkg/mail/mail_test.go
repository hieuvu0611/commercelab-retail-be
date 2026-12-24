package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type smtpServer struct {
	address  string
	startTLS *tls.Config

	mu       sync.Mutex
	commands []string
	data     string
}

func (s *smtpServer) record(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commands = append(s.commands, line)
}

func (s *smtpServer) log() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.commands, "\n"), s.data
}

func newSMTPServer(t *testing.T, startTLS, implicit *tls.Config) *smtpServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if implicit != nil {
		listener = tls.NewListener(listener, implicit)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &smtpServer{address: listener.Addr().String(), startTLS: startTLS}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *smtpServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	reply := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	reply("220 test")
	secured := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		s.record(line)
		switch verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0]); verb {
		case "EHLO", "HELO":
			if s.startTLS != nil && !secured {
				reply("250-test")
				reply("250 STARTTLS")
			} else {
				reply("250-test")
				reply("250 AUTH PLAIN")
			}
		case "STARTTLS":
			reply("220 go")
			upgraded := tls.Server(conn, s.startTLS)
			conn, reader, secured = upgraded, bufio.NewReader(upgraded), true
		case "AUTH":
			reply("235 ok")
		case "DATA":
			reply("354 go")
			var body strings.Builder
			for {
				part, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if part == ".\r\n" {
					break
				}
				body.WriteString(part)
			}
			s.mu.Lock()
			s.data = body.String()
			s.mu.Unlock()
			reply("250 queued")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("250 ok")
		}
	}
}

func testCertificate(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	web := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(web.Close)
	roots := x509.NewCertPool()
	roots.AddCert(web.Certificate())
	return &tls.Config{Certificates: web.TLS.Certificates, MinVersion: tls.VersionTLS12}, roots
}

func send(t *testing.T, sender *SMTP) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return sender.Send(ctx, Message{To: "buyer@example.com", Subject: "Đơn hàng", Body: "line one\nline two"})
}

func sender(t *testing.T, settings map[string]string) *SMTP {
	t.Helper()
	s, err := FromEnv(func(name string) string { return settings[name] })
	if err != nil || s == nil {
		t.Fatalf("FromEnv: %v %v", s, err)
	}
	return s
}

func TestAPlainConnectionDeliversWithoutCredentials(t *testing.T) {
	server := newSMTPServer(t, nil, nil)
	s := sender(t, map[string]string{"SMTP_ADDR": server.address, "SMTP_TLS": "none", "MAIL_FROM": "Shop <no-reply@shop.test>"})

	if err := send(t, s); err != nil {
		t.Fatal(err)
	}
	commands, data := server.log()
	if !strings.Contains(commands, "MAIL FROM:<no-reply@shop.test>") || !strings.Contains(commands, "RCPT TO:<buyer@example.com>") || strings.Contains(commands, "AUTH") {
		t.Fatalf("commands:\n%s", commands)
	}
	if !strings.Contains(data, "Subject: =?utf-8?") || !strings.Contains(data, "line one\r\nline two") || !strings.Contains(data, "charset=utf-8") {
		t.Fatalf("message:\n%s", data)
	}
}

func TestStartTLSAndImplicitTLSAuthenticateOnAnEncryptedConnection(t *testing.T) {
	certificate, roots := testCertificate(t)
	for mode, server := range map[string]*smtpServer{
		"starttls": newSMTPServer(t, certificate, nil),
		"tls":      newSMTPServer(t, nil, certificate),
	} {
		s := sender(t, map[string]string{"SMTP_ADDR": server.address, "SMTP_TLS": mode, "MAIL_FROM": "no-reply@shop.test", "SMTP_USERNAME": "user", "SMTP_PASSWORD": "secret"})
		s.roots = roots
		if err := send(t, s); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if commands, _ := server.log(); !strings.Contains(commands, "AUTH PLAIN") {
			t.Fatalf("%s: no authentication:\n%s", mode, commands)
		}
	}
}

func TestStartTLSIsRefusedWhenTheServerDoesNotOfferIt(t *testing.T) {
	server := newSMTPServer(t, nil, nil)
	s := sender(t, map[string]string{"SMTP_ADDR": server.address, "MAIL_FROM": "no-reply@shop.test", "SMTP_USERNAME": "user", "SMTP_PASSWORD": "secret"})

	if err := send(t, s); err == nil {
		t.Fatal("mail was sent without encryption")
	}
	if commands, _ := server.log(); strings.Contains(commands, "AUTH") || strings.Contains(commands, "MAIL FROM") {
		t.Fatalf("commands:\n%s", commands)
	}
}

func TestHeaderInjectionIsRefused(t *testing.T) {
	server := newSMTPServer(t, nil, nil)
	s := sender(t, map[string]string{"SMTP_ADDR": server.address, "SMTP_TLS": "none", "MAIL_FROM": "no-reply@shop.test"})
	for _, message := range []Message{
		{To: "a@example.com\r\nBcc: b@example.com", Subject: "x"},
		{To: "a@example.com", Subject: "x\r\nBcc: b@example.com"},
		{To: "not an address", Subject: "x"},
	} {
		if err := s.Send(context.Background(), message); err == nil {
			t.Fatalf("accepted %+v", message)
		}
	}
}

func TestMailIsOffWithoutAServerAndUnsafeSettingsAreRefused(t *testing.T) {
	read := func(settings map[string]string) (*SMTP, error) {
		return FromEnv(func(name string) string { return settings[name] })
	}
	if s, err := read(nil); s != nil || err != nil {
		t.Fatalf("unconfigured: %v %v", s, err)
	}
	for name, settings := range map[string]map[string]string{
		"no sender":            {"SMTP_ADDR": "mail:25"},
		"bad address":          {"SMTP_ADDR": "mail", "MAIL_FROM": "a@b.test"},
		"unknown mode":         {"SMTP_ADDR": "mail:25", "MAIL_FROM": "a@b.test", "SMTP_TLS": "maybe"},
		"password in clear":    {"SMTP_ADDR": "mail:25", "MAIL_FROM": "a@b.test", "SMTP_TLS": "none", "SMTP_USERNAME": "u", "SMTP_PASSWORD": "p"},
		"username no password": {"SMTP_ADDR": "mail:25", "MAIL_FROM": "a@b.test", "SMTP_USERNAME": "u"},
	} {
		if _, err := read(settings); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}
