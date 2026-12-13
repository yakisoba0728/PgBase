package main

import (
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
)

// This pattern is embedded in the inbox's JavaScript regexp literal. Keep
// punctuation within the URL, but exclude quotes and trailing prose delimiters.
const confirmationURLPattern = `https?:\/\/[^\s<>"'“”‘’]*[^\s<>"'“”‘’.,;:!?…。，、！？：；)\]}）】》]`

// textPreview mirrors the plain text and multipart formats sent by PgBase.
// A quoted-printable soft line break can split a confirmation link, and
// query parameters otherwise appear with literal "=3D" in the inbox.
// Keep the original content for unfamiliar messages and the raw JSON API.
func textPreview(raw string) string {
	message, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	kind, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil {
		return raw
	}
	body := message.Body
	encoding := message.Header.Get("Content-Transfer-Encoding")
	switch kind {
	case "multipart/alternative", "multipart/mixed":
		parts := multipart.NewReader(body, params["boundary"])
		for {
			part, err := parts.NextRawPart()
			if err != nil {
				return raw
			}
			content, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if content == "text/plain" && part.FileName() == "" {
				body = part
				encoding = part.Header.Get("Content-Transfer-Encoding")
				break
			}
		}
	case "text/plain":
	default:
		return raw
	}
	switch strings.ToLower(encoding) {
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	case "7bit", "8bit", "":
	default:
		return raw
	}
	text, err := io.ReadAll(body)
	if err != nil {
		return raw
	}
	var preview strings.Builder
	var decoder mime.WordDecoder
	for _, field := range []string{"Date", "From", "To", "Subject"} {
		if value := message.Header.Get(field); value != "" {
			if decoded, err := decoder.DecodeHeader(value); err == nil {
				value = decoded
			}
			preview.WriteString(field + ": " + value + "\n")
		}
	}
	preview.WriteByte('\n')
	preview.Write(text)
	return preview.String()
}
