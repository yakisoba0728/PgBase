package config

import (
	"fmt"
	"strconv"
	"time"

	"github.com/yakisoba0728/PgBase/pgbase"
)

func loadEmail(lookup func(string) (string, bool), opts *pgbase.Options) error {
	for _, item := range []struct {
		name   string
		target *string
	}{
		{"ADDRESS", &opts.SMTP.Address}, {"FROM", &opts.SMTP.From}, {"USERNAME", &opts.SMTP.Username},
		{"PASSWORD", &opts.SMTP.Password}, {"SERVER_NAME", &opts.SMTP.ServerName},
	} {
		if raw, ok := value(lookup, "PGBASE_SMTP_"+item.name); ok {
			*item.target = raw
		}
	}
	for _, item := range []struct {
		name   string
		target *bool
	}{{"IMPLICIT_TLS", &opts.SMTP.ImplicitTLS}, {"ALLOW_INSECURE", &opts.SMTP.AllowInsecure}} {
		if err := parseSetting(lookup, "PGBASE_SMTP_"+item.name, item.target, strconv.ParseBool); err != nil {
			return fmt.Errorf("PGBASE_SMTP_%s: invalid boolean", item.name)
		}
	}
	return parseSetting(lookup, "PGBASE_SMTP_TIMEOUT", &opts.SMTP.Timeout, time.ParseDuration)
}
