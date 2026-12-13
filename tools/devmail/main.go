// devmail is a loopback-only SMTP sink and inbox for local development.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
)

const (
	maxMessageBytes = 64 << 10
	maxMessages     = 100
)

func main() {
	smtpAddress := flag.String("smtp", "127.0.0.1:1025", "loopback SMTP address")
	httpAddress := flag.String("http", "127.0.0.1:8025", "loopback inbox address")
	directory := flag.String("dir", ".local/pgbase/mail", "private inbox directory")
	flag.Parse()
	for _, address := range []string{*smtpAddress, *httpAddress} {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			log.Fatal("devmail addresses must be loopback IP addresses")
		}
	}
	if err := os.MkdirAll(*directory, 0700); err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", *smtpAddress)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	inbox := &mailInbox{directory: *directory}
	server := &http.Server{Addr: *httpAddress, Handler: inbox, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = listener.Close()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Print("devmail inbox stopped")
			stop()
		}
	}()
	slots := make(chan struct{}, 16)
	for {
		connection, err := listener.Accept()
		if err != nil {
			break
		}
		select {
		case slots <- struct{}{}:
			go func() { defer func() { <-slots }(); inbox.receive(connection) }()
		default:
			_ = connection.Close()
		}
	}
}

type mailInbox struct {
	directory string
	mu        sync.Mutex
}

func (inbox *mailInbox) receive(connection net.Conn) {
	defer func() { _ = connection.Close() }()
	_ = connection.SetDeadline(time.Now().Add(30 * time.Second))
	inbox.smtpSession(connection, connection)
}

func (inbox *mailInbox) smtpSession(input io.Reader, reply io.Writer) {
	reader := bufio.NewReaderSize(input, maxMessageBytes+4)
	_, _ = fmt.Fprint(reply, "220 PgBase local inbox\r\n")
	var data strings.Builder
	size := 0
	receiving := false
	hasSender, hasRecipient := false, false
	for {
		wire, err := reader.ReadSlice('\n')
		if receiving && err == bufio.ErrBufferFull {
			// Discard the entire physical line. Its last fragment may look
			// like a terminator even though it isn't at the start of a line.
			size = maxMessageBytes + 1
			for err == bufio.ErrBufferFull {
				_, err = reader.ReadSlice('\n')
			}
			if err != nil {
				return
			}
			continue
		}
		// Preserve the final command at EOF, but never accept an
		// unterminated DATA line (in particular a bare dot).
		if err != nil && (receiving || err != io.EOF || len(wire) == 0) {
			return
		}
		line := strings.TrimSuffix(strings.TrimSuffix(string(wire), "\n"), "\r")
		if receiving {
			if line == "." {
				if size > maxMessageBytes {
					_, _ = fmt.Fprint(reply, "552 Message too large\r\n")
				} else if err := inbox.save(data.String()); err != nil {
					_, _ = fmt.Fprint(reply, "451 Unable to save message\r\n")
				} else {
					_, _ = fmt.Fprint(reply, "250 Message saved locally\r\n")
				}
				data.Reset()
				size = 0
				receiving = false
				hasSender, hasRecipient = false, false
				continue
			}
			// SIZE includes CRLF but excludes dot stuffing. Drain an oversized
			// message through its terminator before accepting another envelope.
			if size > maxMessageBytes {
				continue
			}
			line = strings.TrimPrefix(line, ".")
			size += len(line) + 2
			if size <= maxMessageBytes {
				data.WriteString(line)
				data.WriteByte('\n')
			}
			continue
		}
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO "):
			hasSender, hasRecipient = false, false
			_, _ = fmt.Fprintf(reply, "250-localhost\r\n250 SIZE %d\r\n", maxMessageBytes)
		case strings.HasPrefix(upper, "HELO "):
			hasSender, hasRecipient = false, false
			_, _ = fmt.Fprint(reply, "250 localhost\r\n")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			hasSender, hasRecipient = true, false
			_, _ = fmt.Fprint(reply, "250 OK\r\n")
		case strings.HasPrefix(upper, "RCPT TO:") && hasSender:
			hasRecipient = true
			_, _ = fmt.Fprint(reply, "250 OK\r\n")
		case upper == "DATA" && hasRecipient:
			receiving = true
			_, _ = fmt.Fprint(reply, "354 End with a dot\r\n")
		case upper == "DATA" || strings.HasPrefix(upper, "RCPT TO:"):
			_, _ = fmt.Fprint(reply, "503 Bad sequence of commands\r\n")
		case upper == "RSET":
			hasSender, hasRecipient = false, false
			_, _ = fmt.Fprint(reply, "250 OK\r\n")
		case upper == "NOOP":
			_, _ = fmt.Fprint(reply, "250 OK\r\n")
		case upper == "QUIT":
			_, _ = fmt.Fprint(reply, "221 Bye\r\n")
			return
		default:
			_, _ = fmt.Fprint(reply, "502 Command unavailable\r\n")
		}
	}
}

func isMessageFile(entry os.DirEntry) bool {
	return entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".txt")
}

// Filenames determine both display and eviction order. Check the persisted
// sequence under the delivery lock, including on the first save after restart.
func (inbox *mailInbox) nextMessageStamp() (uint64, error) {
	entries, err := os.ReadDir(inbox.directory)
	if err != nil {
		return 0, err
	}
	stamp := uint64(max(time.Now().UnixNano(), 0))
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		name := entry.Name()
		if !isMessageFile(entry) || len(name) <= 19 || (name[19] != '-' && name[19] != '.') {
			continue
		}
		last, err := strconv.ParseUint(name[:19], 10, 64)
		if err != nil {
			continue
		}
		if last == 9_999_999_999_999_999_999 {
			return 0, fmt.Errorf("devmail message sequence exhausted")
		}
		return max(stamp, last+1), nil
	}
	return stamp, nil
}

func (inbox *mailInbox) save(message string) error {
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	stamp, err := inbox.nextMessageStamp()
	if err != nil {
		return err
	}
	entropy := make([]byte, 8)
	if _, err := rand.Read(entropy); err != nil {
		return err
	}
	name := fmt.Sprintf("%019d-%s.txt", stamp, hex.EncodeToString(entropy))
	if err := durablefile.WriteExclusive(filepath.Join(inbox.directory, name), 0600, func(file *os.File) error {
		_, err := file.WriteString(message)
		return err
	}, func(_ string, err error) error { return err }); err != nil {
		return err
	}
	// A message is already committed. A temporary deletion failure (e.g. a
	// Windows reader holding a file open) must not trigger a duplicate send.
	if err := inbox.prune(); err != nil {
		log.Print("devmail cleanup deferred until the next delivery: ", err)
	}
	return nil
}

func (inbox *mailInbox) prune() error {
	entries, err := os.ReadDir(inbox.directory)
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		if isMessageFile(entry) {
			names = append(names, entry.Name())
		}
	}
	// os.ReadDir returns filenames in ascending order. One locked file
	// must not prevent us from cleaning up every other expired message.
	var firstErr error
	for _, name := range names[:max(0, len(names)-maxMessages)] {
		if err := os.Remove(filepath.Join(inbox.directory, name)); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (inbox *mailInbox) messages() ([]string, error) {
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	entries, err := os.ReadDir(inbox.directory)
	if err != nil {
		return nil, err
	}
	messages := make([]string, 0, min(maxMessages, len(entries)))
	for index := len(entries) - 1; index >= 0 && len(messages) < maxMessages; index-- {
		entry := entries[index]
		if !isMessageFile(entry) {
			continue
		}
		body, err := os.ReadFile(filepath.Join(inbox.directory, entry.Name()))
		if err == nil {
			messages = append(messages, string(body))
		}
	}
	return messages, nil
}

func (inbox *mailInbox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != "GET" {
		http.Error(w, "Method not allowed", 405)
		return
	}
	if r.URL.Path == "/messages" {
		messages, err := inbox.messages()
		if err != nil {
			http.Error(w, "Inbox unavailable", 503)
			return
		}
		if r.URL.Query().Get("view") == "text" {
			for i, message := range messages {
				messages[i] = textPreview(message)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(messages)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	_, _ = fmt.Fprint(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>PgBase local inbox</title><style>body{font:16px system-ui;max-width:64rem;margin:3rem auto;padding:1rem}article{border:1px solid #ccc;border-radius:.6rem;padding:1rem;margin:1rem 0}pre{white-space:pre-wrap;overflow-wrap:anywhere}button{font:inherit;padding:.5rem}</style><h1>PgBase local inbox</h1><p>Messages stay on this computer. The latest 100 messages are retained.</p><button>Refresh</button><main></main><script>async function refresh(){const response=await fetch('/messages?view=text');if(!response.ok)return;const messages=await response.json();const main=document.querySelector('main');main.replaceChildren();for(const message of messages){const article=document.createElement('article');const pre=document.createElement('pre');pre.textContent=message;article.append(pre);for(const match of message.matchAll(/`+confirmationURLPattern+`/g)){const a=document.createElement('a');a.href=match[0];a.textContent='Open confirmation';a.rel='noreferrer';article.append(a)}main.append(article)}}document.querySelector('button').onclick=refresh;refresh();</script></html>`)
}
