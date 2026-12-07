package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/golden"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	var inputPath string
	var baseURL string
	var jsonOut string
	var methodsCSV string
	var redactContent bool
	var ignores multiFlag
	var headers multiFlag

	flag.StringVar(&inputPath, "input", "", "path to W4 http.jsonl recording")
	flag.StringVar(&baseURL, "base-url", "", "target daemon base URL")
	flag.StringVar(&jsonOut, "json-out", "", "optional file path for JSON report")
	flag.StringVar(&methodsCSV, "methods", "", "optional comma-separated HTTP methods filter (e.g. GET)")
	flag.BoolVar(&redactContent, "redact-content", true, "apply content redaction matching W4")
	flag.Var(&ignores, "ignore", "field name or dot-path to ignore (repeatable or comma-separated)")
	flag.Var(&headers, "header", "extra HTTP header 'Name: Value' (repeatable)")
	flag.Parse()

	if inputPath == "" || baseURL == "" {
		fmt.Fprintln(os.Stderr, "usage: golden-replay --input <http.jsonl> --base-url <url> [--ignore field] [--header 'K: V'] [--methods GET] [--json-out file]")
		os.Exit(2)
	}

	hdr := make(http.Header)
	for _, h := range headers {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			fmt.Fprintf(os.Stderr, "invalid --header %q (want 'Name: Value')\n", h)
			os.Exit(2)
		}
		hdr.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	var ignoreList []string
	for _, raw := range ignores {
		for _, part := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(part); t != "" {
				ignoreList = append(ignoreList, t)
			}
		}
	}

	var methods []string
	if methodsCSV != "" {
		for _, m := range strings.Split(methodsCSV, ",") {
			if t := strings.TrimSpace(m); t != "" {
				methods = append(methods, t)
			}
		}
	}

	rep, err := golden.Replay(context.Background(), golden.Options{
		InputPath:     inputPath,
		BaseURL:       baseURL,
		Headers:       hdr,
		IgnoreFields:  ignoreList,
		Methods:       methods,
		RedactContent: redactContent,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "golden-replay error: %v\n", err)
		os.Exit(2)
	}

	fmt.Fprint(os.Stderr, golden.FormatSummary(rep))

	encoded, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal report: %v\n", err)
		os.Exit(2)
	}
	encoded = append(encoded, '\n')

	if jsonOut != "" {
		if err := os.WriteFile(jsonOut, encoded, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write json-out: %v\n", err)
			os.Exit(2)
		}
	} else {
		_, _ = os.Stdout.Write(encoded)
	}

	if rep.Failed > 0 {
		os.Exit(1)
	}
}
