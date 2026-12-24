package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"net"
	netmail "net/mail"
	"net/smtp"
	"strings"
	"time"
)

const (
	modeStartTLS = "starttls"
	modeTLS      = "tls"
	modeNone     = "none"

	defaultSendTimeout = 15 * time.Second
)

type Message struct {
	To      string
	Subject string
	Body    string
}

type Sender interface {
	Send(ctx context.Context, m Message) error
}

type SMTP struct {
	address, host, mode, username, password string
	from                                    netmail.Address
	roots                                   *x509.CertPool
}

func FromEnv(getenv func(string) string) (*SMTP, error) {
	address := getenv("SMTP_ADDR")
	if address == "" {
		return nil, nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("SMTP_ADDR must be host:port: %w", err)
	}
	from, err := netmail.ParseAddress(getenv("MAIL_FROM"))
	if err != nil {
		return nil, fmt.Errorf("MAIL_FROM must be an email address: %w", err)
	}
	s := &SMTP{address: address, host: host, mode: getenv("SMTP_TLS"), from: *from, username: getenv("SMTP_USERNAME"), password: getenv("SMTP_PASSWORD")}
	if s.mode == "" {
		s.mode = modeStartTLS
	}
	switch {
	case s.mode != modeStartTLS && s.mode != modeTLS && s.mode != modeNone:
		return nil, fmt.Errorf("SMTP_TLS must be %s, %s or %s", modeStartTLS, modeTLS, modeNone)
	case (s.username == "") != (s.password == ""):
		return nil, errors.New("SMTP_USERNAME and SMTP_PASSWORD must be set together")
	case s.mode == modeNone && s.username != "":
		return nil, errors.New("SMTP credentials are never sent without TLS")
	}
	return s, nil
}

func (s *SMTP) Send(ctx context.Context, m Message) error {
	if strings.ContainsAny(m.To+m.Subject, "\r\n") {
		return errors.New("mail headers must not contain line breaks")
	}
	to, err := netmail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("recipient address: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, defaultSendTimeout)
	defer cancel()
	client, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	if err := client.Mail(s.from.Address); err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	if err := client.Rcpt(to.Address); err != nil {
		return fmt.Errorf("mail recipient: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("mail data: %w", err)
	}
	if _, err := w.Write(s.compose(*to, m)); err != nil {
		return fmt.Errorf("mail body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("mail delivery: %w", err)
	}
	return client.Quit()
}

func (s *SMTP) connect(ctx context.Context) (*smtp.Client, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		return nil, fmt.Errorf("mail server: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	secure := &tls.Config{ServerName: s.host, RootCAs: s.roots, MinVersion: tls.VersionTLS12}
	if s.mode == modeTLS {
		conn = tls.Client(conn, secure)
	}
	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("mail server: %w", err)
	}
	if err := s.secureAndAuthenticate(client, secure); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func (s *SMTP) secureAndAuthenticate(client *smtp.Client, secure *tls.Config) error {
	if s.mode == modeStartTLS {
		if offered, _ := client.Extension("STARTTLS"); !offered {
			return errors.New("mail server does not offer STARTTLS")
		}
		if err := client.StartTLS(secure); err != nil {
			return fmt.Errorf("mail STARTTLS: %w", err)
		}
	}
	if s.username == "" {
		return nil
	}
	if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
		return fmt.Errorf("mail authentication: %w", err)
	}
	return nil
}

func (s *SMTP) compose(to netmail.Address, m Message) []byte {
	body := strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n", "\r\n")
	return []byte("From: " + s.from.String() + "\r\n" +
		"To: " + to.String() + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", m.Subject) + "\r\n" +
		"Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n" +
		"\r\n" + body + "\r\n")
}
