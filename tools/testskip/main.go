// Command testskip validates test-level skip events emitted by go test -json.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

type allowlistedSkip struct {
	packagePath string
	testPattern *regexp.Regexp
}

type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

func main() {
	allowlistPath := flag.String("allowlist", "", "tab-separated package/test-regexp allowlist")
	flag.Parse()
	if *allowlistPath == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: testskip -allowlist PATH < go-test.json")
		os.Exit(2)
	}

	allowlist, err := readAllowlist(*allowlistPath, runtime.GOOS)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testskip: %v\n", err)
		os.Exit(2)
	}
	unexpected, err := unexpectedSkips(os.Stdin, os.Stdout, allowlist)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testskip: %v\n", err)
		os.Exit(2)
	}
	if len(unexpected) != 0 {
		fmt.Fprintln(os.Stderr, "testskip: unallowlisted test skips:")
		for _, skipped := range unexpected {
			fmt.Fprintln(os.Stderr, skipped)
		}
		os.Exit(1)
	}
}

func readAllowlist(path, goos string) ([]allowlistedSkip, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read allowlist: %w", err)
	}

	var result []allowlistedSkip
	scanner := bufio.NewScanner(strings.NewReader(string(contents)))
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := scanner.Text()
		if trimmed := strings.TrimSpace(line); trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Preserve leading and trailing tabs. Trimming the entire row can
		// silently turn an empty GOOS column into a global exception.
		fields := strings.Split(line, "\t")
		if len(fields) > 4 {
			return nil, fmt.Errorf("allowlist line %d has unexpected columns", lineNumber)
		}
		if len(fields) < 2 || strings.TrimSpace(fields[0]) == "" || strings.TrimSpace(fields[1]) == "" {
			return nil, fmt.Errorf("allowlist line %d must contain package and test regexp separated by a tab", lineNumber)
		}
		pattern, err := regexp.Compile(strings.TrimSpace(fields[1]))
		if err != nil {
			return nil, fmt.Errorf("allowlist line %d test regexp: %w", lineNumber, err)
		}
		if len(fields) == 4 {
			platform := strings.TrimSpace(fields[3])
			if platform == "" {
				return nil, fmt.Errorf("allowlist line %d has an empty GOOS column", lineNumber)
			}
			if platform != goos {
				continue
			}
		}
		result = append(result, allowlistedSkip{
			packagePath: strings.TrimSpace(fields[0]),
			testPattern: pattern,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read allowlist: %w", err)
	}
	return result, nil
}

func unexpectedSkips(input io.Reader, output io.Writer, allowlist []allowlistedSkip) ([]string, error) {
	decoder := json.NewDecoder(input)
	unexpected := make(map[string]struct{})
	testOutput := make(map[string]*strings.Builder)
	// pending keeps first-seen order so unfinished tests print deterministically.
	var pending []string
	// A test binary that panics or times out never ends its running tests:
	// go test -json attributes the panic and goroutine dump to the last
	// running test and then reports only the package failure. Print every
	// unfinished test's output so that diagnosis survives.
	flushUnfinished := func(packagePath string, all bool) error {
		kept := pending[:0]
		for _, key := range pending {
			buffer := testOutput[key]
			if buffer == nil {
				continue
			}
			if !all && !strings.HasPrefix(key, packagePath+"\x00") {
				kept = append(kept, key)
				continue
			}
			if _, err := io.WriteString(output, buffer.String()); err != nil {
				return fmt.Errorf("write go test output: %w", err)
			}
			delete(testOutput, key)
		}
		pending = kept
		return nil
	}
	for {
		var event testEvent
		if err := decoder.Decode(&event); err != nil {
			if errors.Is(err, io.EOF) {
				if err := flushUnfinished("", true); err != nil {
					return nil, err
				}
				break
			}
			return nil, fmt.Errorf("decode go test JSON: %w", err)
		}
		key := event.Package + "\x00" + event.Test
		if event.Output != "" {
			if event.Test == "" {
				if _, err := io.WriteString(output, event.Output); err != nil {
					return nil, fmt.Errorf("write go test output: %w", err)
				}
			} else {
				buffer := testOutput[key]
				if buffer == nil {
					buffer = &strings.Builder{}
					testOutput[key] = buffer
					pending = append(pending, key)
				}
				buffer.WriteString(event.Output)
			}
		}
		if event.Test == "" && event.Action == "fail" {
			if err := flushUnfinished(event.Package, false); err != nil {
				return nil, err
			}
		}
		if event.Test != "" && (event.Action == "fail" || event.Action == "skip") {
			if buffer := testOutput[key]; buffer != nil {
				if _, err := io.WriteString(output, buffer.String()); err != nil {
					return nil, fmt.Errorf("write go test output: %w", err)
				}
			}
			delete(testOutput, key)
		} else if event.Test != "" && event.Action == "pass" {
			delete(testOutput, key)
		}
		// Package-level Action=skip is how go test reports packages with no
		// test files. Only named test and subtest skips are policy events.
		if event.Action != "skip" || event.Test == "" {
			continue
		}
		allowed := false
		for _, entry := range allowlist {
			if entry.packagePath == event.Package && entry.testPattern.MatchString(event.Test) {
				allowed = true
				break
			}
		}
		if !allowed {
			unexpected[event.Package+"\t"+event.Test] = struct{}{}
		}
	}

	result := make([]string, 0, len(unexpected))
	for skipped := range unexpected {
		result = append(result, skipped)
	}
	sort.Strings(result)
	return result, nil
}
