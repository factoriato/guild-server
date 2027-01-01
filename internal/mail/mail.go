// Package mail sends transactional email. v1 sends only to a development
// mailbox (Mailpit in Compose) or the log; it never emails real people
// unless an operator points GUILD_SMTP_URL at a real server.
package mail

import (
	"fmt"
	"log/slog"
	"net/smtp"
	"net/url"
	"strings"
)

// Mailer sends messages.
type Mailer struct {
	smtpURL string // smtp://host:port, empty = log only
	from    string
	log     *slog.Logger
}

// New returns a Mailer. An empty smtpURL logs messages instead of sending.
func New(smtpURL, from string, log *slog.Logger) *Mailer {
	return &Mailer{smtpURL: smtpURL, from: from, log: log}
}

// Send delivers a plain-text message, logging it as well.
func (m *Mailer) Send(to, subject, body string) error {
	m.log.Info("email", "to", to, "subject", subject, "body", body)
	if m.smtpURL == "" {
		return nil
	}
	u, err := url.Parse(m.smtpURL)
	if err != nil {
		return fmt.Errorf("GUILD_SMTP_URL: %w", err)
	}
	var auth smtp.Auth
	if u.User != nil {
		pw, _ := u.User.Password()
		auth = smtp.PlainAuth("", u.User.Username(), pw, u.Hostname())
	}
	if strings.ContainsAny(to, "\r\n") || strings.ContainsAny(subject, "\r\n") {
		return fmt.Errorf("invalid header")
	}
	msg := "From: " + m.from + "\r\nTo: " + to + "\r\nSubject: " + subject +
		"\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body
	return smtp.SendMail(u.Host, auth, m.from, []string{to}, []byte(msg))
}
