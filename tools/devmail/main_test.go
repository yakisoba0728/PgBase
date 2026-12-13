package main

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/yakisoba0728/PgBase/tests/testsupport"
)

// Exercise the same filter even when the host cannot create native symlinks.
func TestMessageFileFilter(t *testing.T) {
	files := fstest.MapFS{
		"message.txt": {},
		"linked.txt":  {Mode: os.ModeSymlink, Data: []byte("message.txt")},
		"folder.txt":  {Mode: os.ModeDir},
		"stream.txt":  {Mode: os.ModeNamedPipe},
		"socket.txt":  {Mode: os.ModeSocket},
		"other.log":   {},
	}
	entries, err := files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if isMessageFile(entry) != (entry.Name() == "message.txt") {
			t.Errorf("unexpected message selection for %s", entry.Name())
		}
	}
}

const envelope = "MAIL FROM:<from@example.test>\r\nRCPT TO:<to@example.test>\r\n"

func TestSMTPClearsRecipientsBeforeTheNextEnvelope(t *testing.T) {
	for _, command := range []string{"HELO host", "EHLO host", "RSET", "MAIL FROM:<>"} {
		t.Run(command, func(t *testing.T) {
			inbox := &mailInbox{directory: t.TempDir()}
			var replies strings.Builder
			input := envelope + command + "\r\nDATA\r\n" + envelope + "DATA\r\n..one\r\n...two\r\n.\r\nDATA\r\nQUIT\r\n"
			inbox.smtpSession(strings.NewReader(input), &replies)
			if strings.Count(replies.String(), "503 ") != 2 || !strings.HasSuffix(replies.String(), "221 Bye\r\n") {
				t.Fatalf("unexpected replies: %q", replies.String())
			}
			messages, err := inbox.messages()
			if err != nil || len(messages) != 1 || messages[0] != ".one\n..two\n" {
				t.Fatalf("messages=%q error=%v", messages, err)
			}
		})
	}
}

func TestSMTPSizeCountsCRLFButNotDotStuffingAndResumesAfterRejection(t *testing.T) {
	inbox := &mailInbox{directory: t.TempDir()}
	// After dot removal each line is 510 bytes plus CRLF.
	exact := strings.Repeat(".."+strings.Repeat("x", 509)+"\r\n", maxMessageBytes/512)
	input := "EHLO host\r\n" + envelope + "DATA\r\n" + exact + ".\r\n" +
		envelope + "DATA\r\n" + exact + "\r\nQUIT\r\n.\r\n" +
		envelope + "DATA\r\nnext\r\n.\r\nQUIT\r\n"
	var replies strings.Builder
	inbox.smtpSession(strings.NewReader(input), &replies)
	if strings.Count(replies.String(), "552 ") != 1 || strings.Count(replies.String(), "250 Message saved") != 2 {
		t.Fatalf("unexpected replies: %q", replies.String())
	}
	messages, err := inbox.messages()
	if err != nil || len(messages) != 2 {
		t.Fatalf("stored %d messages: %v", len(messages), err)
	}
	if messages[0] != "next\n" && messages[1] != "next\n" {
		t.Fatal("next message missing after oversized message")
	}
}

func TestSMTPDrainsOversizedSingleLineAndAcceptsNextMessage(t *testing.T) {
	inbox := &mailInbox{directory: t.TempDir()}
	// A dot at the start of the final buffer fragment is still part of this
	// line. QUIT must also be discarded until the actual terminator.
	oversized := strings.Repeat("x", 2*(maxMessageBytes+4)) + ".\r\nQUIT\r\n"
	body := ".확인" + strings.Repeat("x", maxMessageBytes-2-len(".확인"))
	input := envelope + "DATA\r\n" + oversized + ".\r\nDATA\r\n" +
		envelope + "DATA\r\n." + body + "\r\n.\r\nQUIT"
	var replies strings.Builder
	inbox.smtpSession(strings.NewReader(input), &replies)
	const ready = "250 OK\r\n250 OK\r\n354 End with a dot\r\n"
	want := "220 PgBase local inbox\r\n" + ready +
		"552 Message too large\r\n503 Bad sequence of commands\r\n" + ready +
		"250 Message saved locally\r\n221 Bye\r\n"
	if replies.String() != want {
		t.Fatalf("unexpected replies: %q", replies.String())
	}
	messages, err := inbox.messages()
	if err != nil || len(messages) != 1 || messages[0] != body+"\n" {
		t.Fatalf("expected only the exact-size UTF-8 message, got %d messages: %v", len(messages), err)
	}
}

func TestSMTPRequiresCompleteDATATerminator(t *testing.T) {
	for _, end := range []string{"", ".", ".\r"} {
		inbox := &mailInbox{directory: t.TempDir()}
		var replies strings.Builder
		inbox.smtpSession(strings.NewReader(envelope+"DATA\r\nbody\r\n"+end), &replies)
		if !strings.HasSuffix(replies.String(), "354 End with a dot\r\n") {
			t.Errorf("unexpected replies at EOF after %q: %q", end, replies.String())
		}
		messages, err := inbox.messages()
		if err != nil || len(messages) != 0 {
			t.Errorf("EOF after %q: messages=%q error=%v", end, messages, err)
		}
	}
}

func TestInboxRetainsDeliveriesAfterClockRollback(t *testing.T) {
	directory := t.TempDir()
	const future int64 = 8_000_000_000_000_000_000
	for i := 0; i < maxMessages; i++ {
		name := fmt.Sprintf("%019d-%016x.txt", future+int64(i), i)
		if err := os.WriteFile(filepath.Join(directory, name), []byte(fmt.Sprint(i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Reopen for each delivery so ordering has to survive a restart.
	for _, body := range []string{"first", "second"} {
		inbox := &mailInbox{directory: directory}
		var replies strings.Builder
		inbox.smtpSession(strings.NewReader(envelope+"DATA\r\n"+body+"\r\n.\r\nQUIT\r\n"), &replies)
		if !strings.HasSuffix(replies.String(), "250 Message saved locally\r\n221 Bye\r\n") {
			t.Fatalf("unexpected replies: %q", replies.String())
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != maxMessages {
		t.Fatalf("retained %d files: %v", len(entries), err)
	}
	messages, err := (&mailInbox{directory: directory}).messages()
	if err != nil || len(messages) != maxMessages || messages[0] != "second\n" || messages[1] != "first\n" ||
		messages[2] != fmt.Sprint(maxMessages-1) || messages[maxMessages-1] != "2" {
		t.Fatalf("unexpected delivery order: %q, error=%v", messages, err)
	}
}

func TestSMTPRejectsDeliveryWhenMessageSequenceIsExhausted(t *testing.T) {
	inbox := &mailInbox{directory: t.TempDir()}
	last := filepath.Join(inbox.directory, "9999999999999999999-0000000000000000.txt")
	if err := os.WriteFile(last, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	var replies strings.Builder
	inbox.smtpSession(strings.NewReader(envelope+"DATA\r\nnew\r\n.\r\nQUIT\r\n"), &replies)
	if !strings.HasSuffix(replies.String(), "451 Unable to save message\r\n221 Bye\r\n") {
		t.Fatalf("unexpected replies: %q", replies.String())
	}
	messages, err := inbox.messages()
	if err != nil || len(messages) != 1 || messages[0] != "previous" {
		t.Fatalf("messages=%q error=%v", messages, err)
	}
}

func TestInboxBoundsListingWhileCleanupIsPending(t *testing.T) {
	inbox := &mailInbox{directory: t.TempDir()}
	for i := 0; i <= maxMessages; i++ {
		name := fmt.Sprintf("%019d.txt", i)
		if err := os.WriteFile(filepath.Join(inbox.directory, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := inbox.messages()
	if err != nil || len(messages) != maxMessages || messages[0] != fmt.Sprintf("%019d.txt", maxMessages) {
		t.Fatalf("unexpected pending listing of %d messages: %v", len(messages), err)
	}
	if err := inbox.prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(inbox.directory, "0000000000000000000.txt")); !os.IsNotExist(err) {
		t.Fatalf("oldest message was not pruned: %v", err)
	}
}

func TestInboxPreviewDecodesConfirmationLinksAndPreservesRawMessages(t *testing.T) {
	headers := "Subject: " + mime.QEncoding.Encode("utf-8", "확인") + "\n"
	plain := "Content-Type: text/plain; charset=UTF-8\nContent-Transfer-Encoding: quoted-printable\n\n" +
		"=ED=99=95=EC=9D=B8 https://example.test/confirm?token=3Dab=\ncd\n"
	for name, raw := range map[string]string{
		"plain": headers + plain,
		"multipart": headers + "Content-Type: multipart/alternative; boundary=part\n\n--part\n" +
			plain + "--part\nContent-Type: text/html\n\n<p>HTML</p>\n--part--\n",
	} {
		t.Run(name, func(t *testing.T) {
			inbox := &mailInbox{directory: t.TempDir()}
			if err := inbox.save(raw); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"/messages?view=text", "/messages"} {
				response := httptest.NewRecorder()
				inbox.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
				var messages []string
				if err := json.Unmarshal(response.Body.Bytes(), &messages); err != nil || len(messages) != 1 {
					t.Fatalf("unexpected response %q: %v", response.Body.String(), err)
				}
				if path == "/messages" {
					if messages[0] != raw {
						t.Fatalf("raw message was changed: %q", messages[0])
					}
				} else if strings.TrimSpace(messages[0]) != "Subject: 확인\n\n확인 https://example.test/confirm?token=abcd" {
					t.Fatalf("unexpected preview: %q", messages[0])
				}
			}
		})
	}
}

func TestInboxConfirmationLinksExcludeSurroundingPunctuation(t *testing.T) {
	response := httptest.NewRecorder()
	(&mailInbox{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(response.Body.String(), "matchAll(/"+confirmationURLPattern+"/g)") {
		t.Fatal("inbox does not use the tested URL pattern")
	}
	pattern := regexp.MustCompile(confirmationURLPattern)
	const link = "https://example.test/confirm?token=ab.cd_1-2&next=%2Fdone%3Fa%3D1"
	for _, text := range []string{
		"확인 " + link + ".", "(" + link + ").", "<" + link + ">", "“" + link + "”。",
		"'" + link + "',", "[" + link + "]!", link + "; continue", link + "\r\n",
		"\"" + link + "\"", link + ",", link + "?", link + "…",
	} {
		if got := pattern.FindAllString(text, -1); len(got) != 1 || got[0] != link {
			t.Errorf("links in %q = %q, want %q", text, got, link)
		}
	}
}

func TestMessagesListsOnlyInboxTextFiles(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "message.txt"), []byte("safe message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "debug.log"), []byte("other text"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("outside inbox secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !testsupport.TrySymlink(t, secret, filepath.Join(directory, "linked.txt")) {
		t.Log("native symlink unavailable, link filtering covered by TestMessageFileFilter")
	}

	request := httptest.NewRequest(http.MethodGet, "/messages", nil)
	response := httptest.NewRecorder()
	(&mailInbox{directory: directory}).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
	var messages []string
	if err := json.Unmarshal(response.Body.Bytes(), &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0] != "safe message" {
		t.Fatalf("messages=%q", messages)
	}
}
