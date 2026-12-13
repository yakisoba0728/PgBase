package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/yakisoba0728/PgBase/internal/durablefile"
	"github.com/yakisoba0728/PgBase/internal/schema"
	"github.com/yakisoba0728/PgBase/internal/schematypes"
)

const schemaUsage = "usage: pgbase schema types --lang ts|dart [--out FILE] [--schema FILE]"

// maximumSchemaDocumentBytes matches the admin import body cap, so any
// document the server can export or import can also be turned into types.
const maximumSchemaDocumentBytes = 16 << 20

// runSchema generates client types from the live schema, or from an exported
// schema document when --schema names one (no database is needed then). The
// output goes to standard output unless --out names a file.
func runSchema(ctx context.Context, args []string, env environment, streams IO) error {
	if len(args) == 0 || args[0] != "types" {
		return configurationError{err: errors.New("invalid schema usage"), message: schemaUsage}
	}
	flags := flag.NewFlagSet("schema types", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	languageName := flags.String("lang", "", "")
	output := flags.String("out", "", "")
	documentFile := flags.String("schema", "", "")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return configurationError{err: errors.New("invalid schema types usage"), message: schemaUsage}
	}
	// An empty shell variable passed as --schema must not silently switch
	// from an offline export to the live database.
	emptyPath := false
	flags.Visit(func(f *flag.Flag) {
		if (f.Name == "schema" || f.Name == "out") && f.Value.String() == "" {
			emptyPath = true
		}
	})
	if emptyPath {
		return configurationError{err: errors.New("empty schema file path"), message: schemaUsage}
	}
	language, err := schematypes.ParseLanguage(*languageName)
	if err != nil {
		return configurationError{err: err, message: schemaUsage}
	}

	var contents []byte
	if *documentFile != "" {
		document, err := readSchemaDocument(*documentFile, *output, streams)
		if err != nil {
			if errors.Is(err, errSchemaOutputIsInput) {
				return configurationError{err: err, message: err.Error()}
			}
			return configurationError{err: err, message: "invalid schema document"}
		}
		if contents, err = schematypes.Generate(document, language); err != nil {
			return configurationError{err: err, message: "invalid schema document"}
		}
	} else {
		runtime, err := openDatabase(ctx, env, streams)
		if err != nil {
			return err
		}
		defer runtime.Close()
		document, err := schema.NewService(runtime.pool, &schema.Cache{}, nil).ExportSchema(ctx)
		if err != nil {
			return operationError(runtime.logger, "export schema", err)
		}
		if contents, err = schematypes.Generate(document, language); err != nil {
			return operationError(runtime.logger, "generate schema types", err)
		}
	}

	if *output == "" || *output == "-" {
		_, err := streams.stdout().Write(contents)
		return err
	}
	filename := filepath.Clean(*output)
	// Compare before replacing the directory entry. A redirected stdout
	// will still refer to the previous file after a successful rename.
	info, statErr := os.Stat(filename)
	redirected := statErr == nil && streamMatchesFile(streams.stdout(), info)
	if err := writeSchemaOutput(filename, bytes.NewReader(contents)); err != nil {
		if redirected {
			return fmt.Errorf("write schema types (use --out without redirecting stdout to the same file): %w", err)
		}
		return fmt.Errorf("write schema types: %w", err)
	}
	if redirected {
		return nil
	}
	_, err = fmt.Fprintln(streams.stdout(), filename)
	return err
}

// Stage generated code beside its target so a short write, sync or close
// failure leaves the previous output intact. Keep existing symlinks intact.
func writeSchemaOutput(filename string, contents io.Reader) error {
	info, err := os.Lstat(filename)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		filename, err = filepath.EvalSymlinks(filename)
		if err != nil {
			return err
		}
		info, err = os.Stat(filename)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	mode := os.FileMode(0o644)
	if info != nil {
		// Retain the old write-access check even if the directory is writable.
		output, err := os.OpenFile(filename, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			// Pipes and devices must be streamed to, never replaced.
			_, err := io.Copy(output, contents)
			return errors.Join(err, output.Close())
		}
		if err := output.Close(); err != nil {
			return err
		}
		mode = info.Mode().Perm()
	}
	tmp := filepath.Join(filepath.Dir(filename), ".pgbase-types-"+rand.Text())
	err = durablefile.WriteExclusive(tmp, mode, func(file *os.File) error {
		if _, err := io.Copy(file, contents); err != nil {
			return err
		}
		if info != nil {
			return file.Chmod(mode)
		}
		return nil
	}, func(_ string, err error) error { return err })
	if err != nil {
		return err
	}
	if err := durablefile.Rename(tmp, filename); err != nil {
		// A directory sync can fail after the rename has consumed the temporary file.
		if cleanupErr := os.Remove(tmp); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			return errors.Join(err, cleanupErr)
		}
		return err
	}
	return nil
}

var errSchemaOutputIsInput = errors.New("--out and --schema must refer to different files, including redirected streams")

func checkSchemaOutput(source *os.File, output string, stdout io.Writer) error {
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	// Even with --out, the CLI writes the generated path to stdout.
	if streamMatchesFile(stdout, info) {
		return errSchemaOutputIsInput
	}
	if output != "" && output != "-" {
		if target, err := os.Stat(filepath.Clean(output)); err == nil && os.SameFile(info, target) {
			return errSchemaOutputIsInput
		}
	}
	return nil
}

// readSchemaDocument reads an exported pgbase.schema/v1 document from a file,
// or from standard input when the name is "-". Unknown members are rejected,
// as the import endpoint rejects them.
func readSchemaDocument(name, output string, streams IO) (schema.SchemaDocument, error) {
	var source io.Reader = streams.stdin()
	if name != "-" {
		file, err := os.Open(filepath.Clean(name))
		if err != nil {
			return schema.SchemaDocument{}, err
		}
		defer func() { _ = file.Close() }()
		source = file
	}
	// Different path spellings, including case variants on Windows, can
	// still identify the same file. Also cover redirected standard input.
	if file, ok := source.(*os.File); ok {
		if err := checkSchemaOutput(file, output, streams.stdout()); err != nil {
			return schema.SchemaDocument{}, err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(source, maximumSchemaDocumentBytes+1))
	if err != nil {
		return schema.SchemaDocument{}, err
	}
	if len(raw) > maximumSchemaDocumentBytes {
		return schema.SchemaDocument{}, errors.New("schema document is too large")
	}
	raw, err = utf8JSONInput(raw)
	if err != nil {
		return schema.SchemaDocument{}, err
	}
	var document schema.SchemaDocument
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return schema.SchemaDocument{}, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return schema.SchemaDocument{}, errors.New("schema document has trailing data")
	}
	return document, nil
}
