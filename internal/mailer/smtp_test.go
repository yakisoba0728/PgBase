package mailer

import (
	"bufio"
	"context"
	"errors"
	"github.com/yakisoba0728/PgBase/internal/validation"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestSMTPRequiresTLSUnlessExplicitlyAllowed(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", ServerName: "localhost", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.Send(context.Background(), Message{To: "user@example.test", Subject: "subject", Text: "body"}); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("Send without TLS = %v", err)
	}
	select {
	case <-messages:
		t.Fatal("server received message despite TLS refusal")
	default:
	}
}

func TestSMTPCancellationInterruptsTheProtocolAfterConnect(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if connection, err := listener.Accept(); err == nil {
			accepted <- connection
		}
	}()
	sender, err := NewSMTP(SMTPConfig{Address: listener.Addr().String(), From: "sender@example.test", AllowInsecure: true, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- sender.Send(ctx, Message{To: "user@example.test", Subject: "subject", Text: "body"}) }()
	select {
	case connection := <-accepted:
		defer connection.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP did not connect")
	}
	// The server sends no greeting, so only cancellation can finish the call.
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SMTP cancellation = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP protocol ignored caller cancellation")
	}
}

func TestSMTPRejectsInsecureRemoteServer(t *testing.T) {
	if _, err := NewSMTP(SMTPConfig{Address: "smtp.example.com:25", From: "sender@example.test", AllowInsecure: true}); err == nil {
		t.Fatal("NewSMTP accepted insecure remote server")
	}
}

func TestSMTPDeliversBoundedMessageToLocalInsecureFixture(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", ServerName: "localhost", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.Send(context.Background(), Message{To: "user@example.test", Subject: "Verify", Text: "http://localhost/token"}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-messages:
		for _, expected := range []string{"From: sender@example.test", "To: user@example.test", "Subject: Verify", "http://localhost/token"} {
			if !strings.Contains(message, expected) {
				t.Fatalf("message missing %q: %q", expected, message)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
}

func TestSMTPUsesMailboxAddressesForTheEnvelope(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "PgBase <sender@example.test>", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.Send(context.Background(), Message{To: "Recipient <user@example.test>", Subject: "Verify", Text: "body"}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-messages:
		for _, header := range []string{"From: \"PgBase\" <sender@example.test>", "To: \"Recipient\" <user@example.test>"} {
			if !strings.Contains(message, header) {
				t.Fatalf("message missing %q: %q", header, message)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
}

func TestSMTPRejectsHeaderInjectionAndQuotesBodyTerminators(t *testing.T) {
	address, messages := startSMTPFixture(t)
	if _, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test\r\nBcc: attacker@example.test", AllowInsecure: true}); err == nil {
		t.Fatal("sender header injection accepted")
	}
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range []Message{
		{To: "user@example.test\r\nBcc: attacker@example.test", Subject: "Verify", Text: "body"},
		{To: "user@example.test", Subject: "Verify\nBcc: attacker@example.test", Text: "body"},
		{To: "user@example.test", Subject: "Verify\rBcc: attacker@example.test", Text: "body"},
	} {
		if err := sender.Send(t.Context(), message); err == nil {
			t.Fatal("recipient or subject header injection accepted")
		}
	}
	select {
	case <-messages:
		t.Fatal("rejected header reached the SMTP server")
	default:
	}
	const text = "first\r\n.\r\nRCPT TO:<attacker@example.test>\r\nDATA\r\nstill body"
	if err := sender.Send(t.Context(), Message{To: "user@example.test", Subject: "Verify", Text: text}); err != nil {
		t.Fatal(err)
	}
	select {
	case delivered := <-messages:
		// The fixture retains wire dot-stuffing, unlike a real MTA. The
		// attacker-supplied terminator must remain inside this single DATA.
		if !strings.Contains(delivered, "first\r\n..\r\nRCPT TO:<attacker@example.test>\r\nDATA\r\nstill body") {
			t.Fatalf("SMTP body escaped its DATA command: %q", delivered)
		}
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
}

func TestSMTPDeliversMultipartAlternative(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", ServerName: "localhost", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.Send(context.Background(), Message{To: "user@example.test", Subject: "Verify", Text: "Open https://example.test", HTML: "<p>Open <a href=\"https://example.test\">this link</a>.</p>"}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-messages:
		for _, expected := range []string{"multipart/alternative", "Content-Type: text/plain", "Content-Type: text/html", "<a href=\"https://example.test\">"} {
			if !strings.Contains(message, expected) {
				t.Fatalf("message missing %q: %q", expected, message)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
}

func TestSMTPDeliversAttachment(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", ServerName: "localhost", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	message := Message{To: "user@example.test", Subject: "Report", Text: "attached", Attachments: []Attachment{{Filename: "report.txt", ContentType: "text/plain", Data: []byte("hello")}}}
	if err := sender.Send(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	select {
	case delivered := <-messages:
		for _, expected := range []string{"multipart/mixed", `filename=report.txt`, "aGVsbG8="} {
			if !strings.Contains(delivered, expected) {
				t.Fatalf("message missing %q: %q", expected, delivered)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
}

func startSMTPFixture(t *testing.T) (string, <-chan string) {
	t.Helper()
	address, messages, _ := startSMTPGreetingFixture(t)
	return address, messages
}

// startSMTPGreetingFixture also reports the name each client sent with EHLO.
func startSMTPGreetingFixture(t *testing.T) (string, <-chan string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	messages, greetings := make(chan string, 4), make(chan string, 4)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go serveSMTPFixture(connection, messages, greetings)
		}
	}()
	return listener.Addr().String(), messages, greetings
}

func serveSMTPFixture(connection net.Conn, messages, greetings chan<- string) {
	defer connection.Close()
	reader, writer := bufio.NewReader(connection), bufio.NewWriter(connection)
	write := func(value string) { _, _ = writer.WriteString(value); _ = writer.Flush() }
	write("220 localhost fixture\r\n")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		command := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(command, "EHLO"):
			select {
			case greetings <- strings.TrimSpace(strings.TrimSpace(line)[4:]):
			default:
			}
			write("250-localhost\r\n250 8BITMIME\r\n")
		case strings.HasPrefix(command, "HELO"):
			write("250 ok\r\n")
		case strings.HasPrefix(command, "MAIL FROM:"), strings.HasPrefix(command, "RCPT TO:"):
			_, path, _ := strings.Cut(strings.TrimSpace(line), ":")
			end := strings.IndexByte(path, '>')
			if !strings.HasPrefix(path, "<") || end < 1 {
				write("501 invalid mailbox\r\n")
				continue
			}
			address, err := mail.ParseAddress(path[1:end])
			if err != nil || address.Address != path[1:end] {
				write("501 invalid mailbox\r\n")
				continue
			}
			write("250 ok\r\n")
		case command == "DATA":
			write("354 continue\r\n")
			var body strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				body.WriteString(line)
			}
			messages <- body.String()
			write("250 queued\r\n")
		case command == "QUIT":
			write("221 bye\r\n")
			return
		default:
			write("502 unsupported\r\n")
		}
	}
}

func TestSMTPValidationIdentifiesFieldWithoutEchoingInput(t *testing.T) {
	for _, test := range []struct {
		config SMTPConfig
		field  string
	}{
		{SMTPConfig{Address: "bad-address", From: "sender@example.test"}, "address"},
		{SMTPConfig{Address: "localhost:25", From: "not a mailbox"}, "from"},
		{SMTPConfig{Address: "remote.example:25", From: "sender@example.test", AllowInsecure: true}, "allowInsecureLoopback"},
	} {
		_, err := NewSMTP(test.config)
		var invalid *validation.Error
		if !errors.As(err, &invalid) || len(invalid.Details) != 1 || invalid.Details[0].Field != test.field {
			t.Fatalf("validation=%v field=%s", err, test.field)
		}
	}
}

func TestSMTPMessageHeadersAreRFC5322AndEncodeNonASCII(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "피지베이스 <no-reply@example.test>", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	const subject = "이메일 인증"
	if err := sender.Send(t.Context(), Message{To: "받는 사람 <user@example.test>", Subject: subject, Text: "인증 링크: https://example.test/verify?token=abc"}); err != nil {
		t.Fatal(err)
	}
	var raw string
	select {
	case raw = <-messages:
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
	headerBlock, _, _ := strings.Cut(raw, "\r\n\r\n")
	for index := range len(headerBlock) {
		if headerBlock[index] >= 0x80 {
			t.Fatalf("raw 8-bit header byte: %q", headerBlock)
		}
	}
	parsed, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parsed.Header.Date(); err != nil {
		t.Fatalf("Date header: %v in %q", err, headerBlock)
	}
	if id := parsed.Header.Get("Message-ID"); !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.test>") {
		t.Fatalf("Message-ID = %q", id)
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil || decoded != subject {
		t.Fatalf("Subject = %q (%v)", decoded, err)
	}
	from, err := parsed.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != "피지베이스" || from[0].Address != "no-reply@example.test" {
		t.Fatalf("From = %v (%v)", from, err)
	}
	to, err := parsed.Header.AddressList("To")
	if err != nil || len(to) != 1 || to[0].Name != "받는 사람" {
		t.Fatalf("To = %v (%v)", to, err)
	}
	if parsed.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
		t.Fatalf("non-ASCII body encoding = %q", parsed.Header.Get("Content-Transfer-Encoding"))
	}
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	if err != nil || strings.TrimSuffix(string(body), "\r\n") != "인증 링크: https://example.test/verify?token=abc" {
		t.Fatalf("body = %q (%v)", body, err)
	}
}

func TestSMTPLongHTMLLinesStayWithinTheLineLimit(t *testing.T) {
	address, messages := startSMTPFixture(t)
	sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", AllowInsecure: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	html := "<p>" + strings.Repeat("<span>long</span>", 300) + "</p>"
	if err := sender.Send(t.Context(), Message{To: "user@example.test", Subject: "Long", Text: "plain", HTML: html}); err != nil {
		t.Fatal(err)
	}
	var raw string
	select {
	case raw = <-messages:
	case <-time.After(time.Second):
		t.Fatal("SMTP fixture received no message")
	}
	for _, line := range strings.Split(raw, "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line of %d octets exceeds the SMTP limit", len(line))
		}
	}
	parsed, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(parsed.Body, params["boundary"])
	var parts []string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, string(content))
	}
	if len(parts) != 2 || parts[0] != "plain" || parts[1] != html {
		t.Fatalf("parts did not round-trip: %d parts", len(parts))
	}
}

func TestSMTPGreetsWithAQualifiedName(t *testing.T) {
	address, _, greetings := startSMTPGreetingFixture(t)
	for _, test := range []struct {
		localName string
		want      func(string) bool
	}{
		{"mail.example.test", func(name string) bool { return name == "mail.example.test" }},
		{"", func(name string) bool { return name != "localhost" && strings.Contains(name, ".") }},
	} {
		sender, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", LocalName: test.localName, AllowInsecure: true, Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if err := sender.Send(t.Context(), Message{To: "user@example.test", Subject: "Hello", Text: "body"}); err != nil {
			t.Fatal(err)
		}
		select {
		case name := <-greetings:
			if !test.want(name) {
				t.Fatalf("EHLO %q with LocalName %q", name, test.localName)
			}
		case <-time.After(time.Second):
			t.Fatal("SMTP fixture received no EHLO")
		}
	}
	for _, name := range []string{"bad name", "-bad.example", "bad..example", "mail.example\r\nMAIL FROM:<x@example.test>"} {
		_, err := NewSMTP(SMTPConfig{Address: address, From: "sender@example.test", LocalName: name, AllowInsecure: true})
		var invalid *validation.Error
		if !errors.As(err, &invalid) || invalid.Details[0].Field != "localName" {
			t.Fatalf("LocalName %q accepted: %v", name, err)
		}
	}
}
