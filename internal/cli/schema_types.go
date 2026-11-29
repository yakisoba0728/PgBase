package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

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
	language, err := schematypes.ParseLanguage(*languageName)
	if err != nil {
		return configurationError{err: err, message: schemaUsage}
	}

	var contents []byte
	if *documentFile != "" {
		document, err := readSchemaDocument(*documentFile, streams)
		if err != nil {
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
	if err := os.WriteFile(filename, contents, 0o644); err != nil {
		return fmt.Errorf("write schema types: %w", err)
	}
	_, err = fmt.Fprintln(streams.stdout(), filename)
	return err
}

// readSchemaDocument reads an exported pgbase.schema/v1 document from a file,
// or from standard input when the name is "-". Unknown members are rejected,
// as the import endpoint rejects them.
func readSchemaDocument(name string, streams IO) (schema.SchemaDocument, error) {
	var source io.Reader = streams.stdin()
	if name != "-" {
		file, err := os.Open(filepath.Clean(name))
		if err != nil {
			return schema.SchemaDocument{}, err
		}
		defer func() { _ = file.Close() }()
		source = file
	}
	raw, err := io.ReadAll(io.LimitReader(source, maximumSchemaDocumentBytes+1))
	if err != nil {
		return schema.SchemaDocument{}, err
	}
	if len(raw) > maximumSchemaDocumentBytes {
		return schema.SchemaDocument{}, errors.New("schema document is too large")
	}
	var document schema.SchemaDocument
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return schema.SchemaDocument{}, err
	}
	if decoder.More() {
		return schema.SchemaDocument{}, errors.New("schema document has trailing data")
	}
	return document, nil
}
