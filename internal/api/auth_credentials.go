package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/responseprojection"
	"github.com/yakisoba0728/PgBase/internal/userauth"
)

func sessionBearerToken(header http.Header) (string, bool) {
	values := header.Values("Authorization")
	if len(values) != 1 || len(values[0]) > 256 {
		return "", false
	}
	return parseBearer(values)
}

func parseBearer(values []string) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	parts := strings.Fields(values[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	return parts[1], true
}

type passwordCredentials struct {
	Email    string          `json:"email"`
	Password string          `json:"password"`
	Fields   json.RawMessage `json:"fields"`
}

// Both default and named realms resolve their registration policy before
// reading the same payload. Only a signup may supply profile fields.
func (d Dependencies) readCredentials(w http.ResponseWriter, r *http.Request, register bool) (passwordCredentials, string, bool) {
	var input passwordCredentials
	if decodeStrictJSON(r, &input) != nil || !register && input.Fields != nil {
		writeUserAuthError(w, r, userauth.ErrValidation)
		return passwordCredentials{}, "", false
	}
	address, ok := clientAddress(r, d.trustedProxies())
	if !ok {
		writeUserAuthError(w, r, userauth.ErrValidation)
		return passwordCredentials{}, "", false
	}
	return input, address, true
}

func writeCredentialSession(w http.ResponseWriter, r *http.Request, projection responseprojection.Projection, register bool, session userauth.Session, err error) {
	if err != nil {
		writeUserAuthError(w, r, err)
		return
	}
	status := http.StatusOK
	if register {
		status = http.StatusCreated
	}
	writeAuthProjectedJSON(w, status, projection, signInSession(session))
}
