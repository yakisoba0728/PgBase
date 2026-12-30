package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/yakisoba0728/PgBase/internal/config"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/internal/selfupdate"
	"github.com/yakisoba0728/PgBase/pgbase"
)

func runServe(ctx context.Context, args []string, env environment, streams IO) (runErr error) {
	options, err := parseServeOptions(args, env)
	if err != nil {
		return err
	}
	options.Logger = observability.NewJSONLogger(streams.stderr())
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate pgbase executable: %w", err)
	}
	serveLock, err := selfupdate.AcquireServeLock(executable)
	if err != nil {
		return fmt.Errorf("lock pgbase executable: %w", err)
	}
	defer func() {
		if err := serveLock.Close(); err != nil && runErr == nil {
			runErr = fmt.Errorf("unlock pgbase executable: %w", err)
		}
	}()
	// The command owns the application even if a startup hook vetoes serving.
	err = pgbase.RunManaged(ctx, options)
	if err != nil && options.Backups.Directory == "" {
		options.Logger.Error("run pgbase application", "error", err)
		return fmt.Errorf("run pgbase application: %w", err)
	}
	return err
}

// Parse and layer overrides before acquiring the executable lock. Explicit
// empty strings and false values must be distinguished from omitted flags.
func parseServeOptions(args []string, env environment) (pgbase.Options, error) {
	flags := commandFlags("serve")
	publicDir := flags.String("public-dir", "", "")
	publicSPAFallback := flags.Bool("public-spa-fallback", false, "")
	javaScriptDirectory := flags.String("js-dir", "", "")
	encryptionEnv := flags.String("encryption-env", "", "")
	tlsFlags := map[string]func(*pgbase.TLSOptions, string){
		"https-address":     func(t *pgbase.TLSOptions, value string) { t.Address = value },
		"https-cert":        func(t *pgbase.TLSOptions, value string) { t.CertificateFile = value },
		"https-key":         func(t *pgbase.TLSOptions, value string) { t.KeyFile = value },
		"acme-cache-dir":    func(t *pgbase.TLSOptions, value string) { t.ACMECacheDirectory = value },
		"acme-http-address": func(t *pgbase.TLSOptions, value string) { t.HTTPChallengeAddress = value },
		"acme-hosts": func(t *pgbase.TLSOptions, value string) {
			t.ACMEHosts = nil
			if value != "" {
				t.ACMEHosts = strings.Split(value, ",")
			}
		},
	}
	for name := range tlsFlags {
		flags.String(name, "", "")
	}
	if !parseFlagsOnly(flags, args) {
		return pgbase.Options{}, configurationError{err: errors.New("invalid serve usage"), message: "usage: pgbase serve [--public-dir DIR] [--public-spa-fallback] [--js-dir DIR] [--encryption-env NAME] [--https-address ADDR --https-cert FILE --https-key FILE | --https-address ADDR --acme-hosts HOSTS --acme-cache-dir DIR --acme-http-address ADDR]"}
	}
	set := make(map[string]bool)
	flags.Visit(func(item *flag.Flag) { set[item.Name] = true })

	// These selectors affect validation of dependent environment values.
	env = javaScriptEnvironment(env, *javaScriptDirectory)
	var options pgbase.Options
	var err error
	if set["encryption-env"] {
		options, err = config.LoadEnvWithRuntimeSettingsEncryptionEnv(env, *encryptionEnv)
	} else {
		options, err = config.LoadEnv(env)
	}
	if err != nil {
		return pgbase.Options{}, invalidConfiguration(err)
	}
	if set["public-dir"] {
		options.PublicDir = *publicDir
	}
	if set["public-spa-fallback"] {
		options.PublicSPAFallback = *publicSPAFallback
	}
	if set["js-dir"] {
		if options.JavaScript == nil {
			options.JavaScript = &pgbase.JavaScriptOptions{}
		}
		options.JavaScript.Directory = *javaScriptDirectory
	}
	for name, apply := range tlsFlags {
		if !set[name] {
			continue
		}
		if options.TLS == nil {
			options.TLS = &pgbase.TLSOptions{}
		}
		apply(options.TLS, flags.Lookup(name).Value.String())
	}
	return options, nil
}
