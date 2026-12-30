package mailer

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yakisoba0728/PgBase/internal/validation"
)

type SMTPConfig struct {
	Address       string
	From          string
	Username      string
	Password      string
	ServerName    string
	ImplicitTLS   bool
	AllowInsecure bool
	Timeout       time.Duration
	// LocalName is the EHLO name. When empty, a fully qualified host name
	// is used, or else the sender address's domain, never "localhost".
	LocalName string
}

type SMTP struct {
	config SMTPConfig
	from   *mail.Address
}

func NewSMTP(config SMTPConfig) (*SMTP, error) {
	if config.Address == "" || config.From == "" || strings.ContainsAny(config.From, "\r\n") {
		field := "from"
		if config.Address == "" {
			field = "address"
		}
		return nil, &validation.Error{Details: []validation.Detail{{Field: field, Code: "invalid"}}}
	}
	from, err := mail.ParseAddress(config.From)
	if err != nil {
		return nil, &validation.Error{Details: []validation.Detail{{Field: "from", Code: "invalid"}}}
	}
	if config.Timeout <= 0 {
		config.Timeout = 10 * time.Second
	}
	host, _, err := net.SplitHostPort(config.Address)
	if err != nil {
		return nil, &validation.Error{Details: []validation.Detail{{Field: "address", Code: "invalid"}}}
	}
	if config.AllowInsecure && !localSMTPHost(host) {
		return nil, &validation.Error{Details: []validation.Detail{{Field: "allowInsecureLoopback", Code: "loopback_required"}}}
	}
	if config.ServerName == "" {
		config.ServerName = host
	}
	if config.LocalName == "" {
		config.LocalName = defaultLocalName(from.Address)
	} else if !validLocalName(config.LocalName) {
		return nil, &validation.Error{Details: []validation.Detail{{Field: "localName", Code: "invalid"}}}
	}
	return &SMTP{config: config, from: from}, nil
}

// defaultLocalName prefers a fully qualified host name. Container and
// workstation host names are often single labels, which strict relays reject
// as an EHLO name, so the sender's domain is the fallback.
func defaultLocalName(sender string) string {
	if host, err := os.Hostname(); err == nil && strings.Contains(strings.Trim(host, "."), ".") && validLocalName(host) {
		return strings.TrimSuffix(host, ".")
	}
	if _, domain, ok := strings.Cut(sender, "@"); ok && validLocalName(domain) {
		return domain
	}
	return "localhost"
}

func validLocalName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	if strings.HasPrefix(name, "[") && strings.HasSuffix(name, "]") {
		literal := strings.TrimPrefix(name[1:len(name)-1], "IPv6:")
		return net.ParseIP(literal) != nil
	}
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-') {
				return false
			}
		}
	}
	return true
}

func localSMTPHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	address := net.ParseIP(host)
	return address != nil && address.IsLoopback()
}

func (s *SMTP) Send(ctx context.Context, message Message) (err error) {
	if s == nil || message.To == "" || strings.ContainsAny(message.To+message.Subject, "\r\n") || len(message.Text)+len(message.HTML) > 64<<10 || message.Text == "" {
		return errors.New("invalid email message")
	}
	to, err := mail.ParseAddress(message.To)
	if err != nil {
		return errors.New("invalid email recipient")
	}
	messageID, err := newMessageID(s.from.Address)
	if err != nil {
		return err
	}
	body, err := encodeMessage(s.from, to, time.Now(), messageID, message)
	if err != nil {
		return err
	}
	return s.deliver(ctx, to.Address, body)
}

// Only transport errors are replaced by cancellation. A malformed message
// still fails validation before dialing, even if its caller already stopped.
func (s *SMTP) deliver(ctx context.Context, recipient, body string) (err error) {
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	deadline := time.Now().Add(s.config.Timeout)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	dialer := net.Dialer{Deadline: deadline}
	connection, err := dialer.DialContext(ctx, "tcp", s.config.Address)
	if err != nil {
		return fmt.Errorf("connect SMTP server: %w", err)
	}
	defer func() { _ = connection.Close() }()
	stopCancellation := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stopCancellation()
	if err := connection.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set SMTP deadline: %w", err)
	}
	return s.exchange(connection, recipient, body)
}

// The caller owns the raw socket and can interrupt the greeting, TLS
// handshake or DATA phase by closing it. Protocol wrappers stay local here.
func (s *SMTP) exchange(connection net.Conn, recipient, body string) error {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: s.config.ServerName}
	if s.config.AllowInsecure {
		tlsConfig.InsecureSkipVerify = true // Explicit local-test/development policy.
	}
	if s.config.ImplicitTLS {
		connection = tls.Client(connection, tlsConfig)
	}
	client, err := smtp.NewClient(connection, s.config.ServerName)
	if err != nil {
		return fmt.Errorf("start SMTP client: %w", err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Hello(s.config.LocalName); err != nil {
		return fmt.Errorf("greet SMTP server: %w", err)
	}
	if !s.config.ImplicitTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsConfig); err != nil {
				return fmt.Errorf("start SMTP TLS: %w", err)
			}
		} else if !s.config.AllowInsecure {
			return errors.New("SMTP server does not offer STARTTLS")
		}
	}
	if s.config.Username != "" {
		auth := smtp.PlainAuth("", s.config.Username, s.config.Password, s.config.ServerName)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("authenticate SMTP client: %w", err)
		}
	}
	if err := client.Mail(s.from.Address); err != nil {
		return fmt.Errorf("set SMTP sender: %w", err)
	}
	if err := client.Rcpt(recipient); err != nil {
		return fmt.Errorf("set SMTP recipient: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("start SMTP message: %w", err)
	}
	if err := writeSMTPData(w, body); err != nil {
		return err
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("quit SMTP client: %w", err)
	}
	return nil
}

// Closing DATA reads the server's final response. Always close exactly
// once, keeping an earlier write or flush failure as the primary error.
func writeSMTPData(w io.WriteCloser, body string) (err error) {
	defer func() {
		if closeErr := w.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("finish SMTP message: %w", closeErr)
		}
	}()
	writer := bufio.NewWriter(w)
	if _, err := writer.WriteString(body); err != nil {
		return fmt.Errorf("write SMTP message: %w", err)
	}
	if err := writer.Flush(); err != nil {
		return fmt.Errorf("flush SMTP message: %w", err)
	}
	return nil
}

func newMessageID(sender string) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	_, domain, _ := strings.Cut(sender, "@")
	if !validLocalName(domain) {
		domain = "localhost"
	}
	return "<" + hex.EncodeToString(random[:]) + "@" + domain + ">", nil
}

// formatAddress keeps a bare address unchanged and encodes a display name
// with RFC 2047 when it is not ASCII.
func formatAddress(address *mail.Address) string {
	if address.Name == "" {
		return address.Address
	}
	return address.String()
}

func encodeMessage(from, to *mail.Address, date time.Time, messageID string, message Message) (string, error) {
	headers := "Date: " + date.Format(time.RFC1123Z) + "\r\nMessage-ID: " + messageID +
		"\r\nFrom: " + formatAddress(from) + "\r\nTo: " + formatAddress(to) +
		"\r\nSubject: " + mime.QEncoding.Encode("utf-8", message.Subject) + "\r\nMIME-Version: 1.0\r\n"
	if message.HTML == "" && len(message.Attachments) == 0 {
		encoding, text, err := encodeTextBody(message.Text)
		if err != nil {
			return "", err
		}
		return headers + "Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: " + encoding + "\r\n\r\n" + text, nil
	}
	var body strings.Builder
	writer := multipart.NewWriter(&body)
	subtype := "multipart/mixed"
	if len(message.Attachments) == 0 {
		subtype = "multipart/alternative"
	}
	body.WriteString(headers + "Content-Type: " + subtype + "; boundary=\"" + writer.Boundary() + "\"\r\n\r\n")
	if err := writeMailPart(writer, "text/plain; charset=UTF-8", "", []byte(message.Text), false); err != nil {
		return "", err
	}
	if message.HTML != "" {
		if err := writeMailPart(writer, "text/html; charset=UTF-8", "", []byte(message.HTML), false); err != nil {
			return "", err
		}
	}
	total := 0
	for _, attachment := range message.Attachments {
		if attachment.Filename == "" || strings.ContainsAny(attachment.Filename, "\r\n/\\") || strings.ContainsAny(attachment.ContentType, "\r\n") {
			return "", errors.New("invalid email attachment")
		}
		total += len(attachment.Data)
		if total > 8<<20 {
			return "", errors.New("email attachments exceed 8 MiB")
		}
		contentType := attachment.ContentType
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		if err := writeMailPart(writer, contentType, attachment.Filename, attachment.Data, true); err != nil {
			return "", err
		}
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	return body.String(), nil
}

// encodeTextBody sends plain ASCII with short lines unchanged as 7bit. Any
// other text is quoted-printable, which needs no 8BITMIME support and keeps
// every line within the SMTP line limit.
func encodeTextBody(text string) (string, string, error) {
	if sevenBitSafe(text) {
		return "7bit", text, nil
	}
	var encoded strings.Builder
	writer := quotedprintable.NewWriter(&encoded)
	if _, err := writer.Write([]byte(text)); err != nil {
		return "", "", err
	}
	if err := writer.Close(); err != nil {
		return "", "", err
	}
	return "quoted-printable", encoded.String(), nil
}

func sevenBitSafe(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	line := 0
	for index := 0; index < len(text); index++ {
		character := text[index]
		switch {
		case character == '\n':
			line = 0
			continue
		case character == '\r':
			if index+1 >= len(text) || text[index+1] != '\n' {
				return false
			}
			continue
		case character == 0 || character >= 0x80:
			return false
		}
		line++
		if line > 998 {
			return false
		}
	}
	return true
}

func writeMailPart(writer *multipart.Writer, contentType, filename string, data []byte, encoded bool) error {
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", contentType)
	if !encoded {
		encoding, text, err := encodeTextBody(string(data))
		if err != nil {
			return err
		}
		header.Set("Content-Transfer-Encoding", encoding)
		data = []byte(text)
	} else {
		header.Set("Content-Transfer-Encoding", "base64")
		header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		return err
	}
	if !encoded {
		_, err = part.Write(data)
		return err
	}
	return writeBase64Lines(part, data)
}

// 57 input bytes produce one complete 76-character MIME line. Only the
// final chunk can need padding. Reuse one line instead of allocating a
// second full-size copy of an attachment while building the message.
func writeBase64Lines(w io.Writer, data []byte) error {
	const lineLength = 76
	const chunkSize = lineLength / 4 * 3
	var line [lineLength + 2]byte
	for len(data) > 0 {
		n := min(chunkSize, len(data))
		base64.StdEncoding.Encode(line[:], data[:n])
		size := base64.StdEncoding.EncodedLen(n)
		line[size], line[size+1] = '\r', '\n'
		if _, err := w.Write(line[:size+2]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}
