package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"time"

	"github.com/yakisoba0728/PgBase/internal/config"
	"github.com/yakisoba0728/PgBase/internal/jsvm"
	"github.com/yakisoba0728/PgBase/internal/observability"
	"github.com/yakisoba0728/PgBase/pgbase"
)

type watchedJavaScriptSnapshot struct {
	directory string
	digest    string
}

var errWatchedApplicationStopped = errors.New("watched PgBase application stopped without an error")

func runJavaScriptWatch(ctx context.Context, args []string, env environment, streams IO) error {
	flags := flag.NewFlagSet("js serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	watch := flags.Bool("watch", false, "")
	directory := flags.String("dir", "", "")
	poll := flags.Duration("poll", 250*time.Millisecond, "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || !*watch || *poll < 50*time.Millisecond || *poll > 5*time.Second {
		return configurationError{err: errors.New("invalid JavaScript watch usage"), message: javaScriptUsage}
	}
	options, err := config.LoadEnv(javaScriptEnvironment(env, *directory))
	if err != nil {
		return invalidConfiguration(err)
	}
	if options.Backups.Directory != "" {
		return configurationError{err: errors.New("JavaScript watch does not support managed backup mode"), message: "disable managed backup mode for js serve --watch"}
	}
	if options.JavaScript == nil {
		options.JavaScript = &pgbase.JavaScriptOptions{}
	}
	if options.JavaScript.Directory == "" {
		return configurationError{err: errors.New("JavaScript directory is required"), message: javaScriptUsage}
	}
	options.Logger = observability.NewJSONLogger(streams.stderr())
	return superviseJavaScript(ctx, options, *poll, streams)
}

func superviseJavaScript(ctx context.Context, sourceOptions pgbase.Options, poll time.Duration, streams IO) (resultErr error) {
	sourceDirectory := sourceOptions.JavaScript.Directory
	snapshot, err := createJavaScriptSnapshot(ctx, sourceOptions.JavaScript)
	if err != nil {
		return configurationError{err: err, message: "JavaScript bundle is invalid: " + err.Error()}
	}
	defer func() {
		if removeErr := os.RemoveAll(snapshot.directory); removeErr != nil {
			resultErr = errors.Join(resultErr, removeErr)
		}
	}()
	currentOptions := sourceOptions
	currentJavaScript := *sourceOptions.JavaScript
	currentJavaScript.Directory = snapshot.directory
	currentOptions.JavaScript = &currentJavaScript
	app, result, err := startWatchedApplication(ctx, currentOptions)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(streams.stdout(), "JavaScript generation %s running\n", snapshot.digest); err != nil {
		shutdown, cancel := context.WithTimeout(context.Background(), currentOptions.ShutdownTimeout)
		closeErr := app.Close(shutdown)
		cancel()
		runErr := <-result
		return errors.Join(fmt.Errorf("write JavaScript generation status: %w", err), closeErr, runErr)
	}
	var rejectedDigest, lastRejection, retryDigest string
	var retryAt time.Time
	var retryDelay time.Duration
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), currentOptions.ShutdownTimeout)
			defer cancel()
			closeErr := app.Close(shutdown)
			runErr := <-result
			return errors.Join(closeErr, runErr)
		case runErr := <-result:
			return fmtWatchedApplicationStopped(ctx, runErr)
		case <-ticker.C:
			candidateOptions := *sourceOptions.JavaScript
			candidateOptions.Directory = sourceDirectory
			var waitingDigest string
			if time.Now().Before(retryAt) {
				waitingDigest = retryDigest
			}
			candidate, candidateErr := createJavaScriptSnapshot(ctx, &candidateOptions, snapshot.digest, rejectedDigest, waitingDigest)
			if candidateErr != nil {
				if candidate.digest != "" {
					rejectedDigest = candidate.digest
				}
				if candidate.digest != "" || candidateErr.Error() != lastRejection {
					_, _ = fmt.Fprintf(streams.stderr(), "pgbase: JavaScript reload rejected: %v\n", candidateErr)
				}
				lastRejection = candidateErr.Error()
				continue
			}
			lastRejection = ""
			if candidate.directory == "" {
				if candidate.digest == snapshot.digest {
					rejectedDigest, retryDigest, retryDelay = "", "", 0
				}
				continue
			}
			rejectedDigest = ""
			if candidate.digest != retryDigest {
				retryDigest, retryDelay = candidate.digest, 0
			}
			candidateRunOptions := sourceOptions
			candidateOptions.Directory = candidate.directory
			candidateRunOptions.JavaScript = &candidateOptions
			shutdown, cancel := context.WithTimeout(context.Background(), currentOptions.ShutdownTimeout)
			closeErr := app.Close(shutdown)
			cancel()
			runErr := <-result
			if closeErr != nil || runErr != nil {
				_ = os.RemoveAll(candidate.directory)
				return errors.Join(closeErr, runErr)
			}
			newApp, newResult, startErr := startWatchedApplication(ctx, candidateRunOptions)
			if startErr != nil {
				_ = os.RemoveAll(candidate.directory)
				if ctx.Err() != nil {
					return startErr
				}
				restoredApp, restoredResult, restoreErr := startWatchedApplication(ctx, currentOptions)
				if restoreErr != nil {
					return errors.Join(fmt.Errorf("start JavaScript generation: %w", startErr), fmt.Errorf("restore previous generation: %w", restoreErr))
				}
				app, result = restoredApp, restoredResult
				retryDelay = min(max(retryDelay*2, max(poll, time.Second)), 30*time.Second)
				retryAt = time.Now().Add(retryDelay)
				_, _ = fmt.Fprintf(streams.stderr(), "pgbase: JavaScript restart failed; previous generation restored: %v (retry in %s)\n", startErr, retryDelay)
				continue
			}
			_ = os.RemoveAll(snapshot.directory)
			snapshot, currentOptions, app, result = candidate, candidateRunOptions, newApp, newResult
			_, _ = fmt.Fprintf(streams.stdout(), "JavaScript generation %s running\n", snapshot.digest)
		}
	}
}

func fmtWatchedApplicationStopped(ctx context.Context, runErr error) error {
	if runErr == nil {
		if ctx.Err() != nil {
			return nil
		}
		return errWatchedApplicationStopped
	}
	return fmt.Errorf("watched PgBase application stopped: %w", runErr)
}

func createJavaScriptSnapshot(ctx context.Context, options *pgbase.JavaScriptOptions, ignoredDigests ...string) (watchedJavaScriptSnapshot, error) {
	if options == nil {
		return watchedJavaScriptSnapshot{}, errors.New("JavaScript options are unavailable")
	}
	bundle, err := jsvm.LoadBundle(options.Directory)
	if err != nil {
		return watchedJavaScriptSnapshot{}, err
	}
	digest := bundle.SnapshotDigest()
	if slices.Contains(ignoredDigests, digest) {
		return watchedJavaScriptSnapshot{digest: digest}, nil
	}
	directory, err := bundle.WriteSnapshot("")
	if err != nil {
		return watchedJavaScriptSnapshot{}, err
	}
	validated := *options
	validated.Directory = directory
	if _, err := pgbase.ValidateJavaScript(ctx, validated); err != nil {
		_ = os.RemoveAll(directory)
		return watchedJavaScriptSnapshot{digest: digest}, err
	}
	return watchedJavaScriptSnapshot{directory: directory, digest: digest}, nil
}

func startWatchedApplication(ctx context.Context, options pgbase.Options) (*pgbase.App, <-chan error, error) {
	if options.Hooks == nil {
		options.Hooks = &pgbase.HookRegistry{}
	}
	started := make(chan struct{})
	remove, err := options.Hooks.On(pgbase.HookAppServe, pgbase.Hook{
		// Application serve completion runs after the listener is bound and
		// activated. Signal before other after-hooks can consume their budget.
		Priority: math.MinInt,
		After: func(_ context.Context, event *pgbase.HookEvent) {
			if event.Err == nil {
				close(started)
			}
		},
	})
	if err != nil {
		return nil, nil, err
	}
	defer remove()

	app, err := pgbase.New(ctx, options)
	if err != nil {
		return nil, nil, fmt.Errorf("construct watched PgBase application: %w", err)
	}
	result := make(chan error, 1)
	go func() { result <- app.Run(ctx) }()

	select {
	case <-started:
		return app, result, nil
	case runErr := <-result:
		err = fmtWatchedApplicationStopped(ctx, runErr)
		if err == nil {
			err = ctx.Err()
		}
	case <-ctx.Done():
		err = ctx.Err()
	}
	shutdown, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
	defer cancel()
	return nil, nil, errors.Join(err, app.Close(shutdown))
}
