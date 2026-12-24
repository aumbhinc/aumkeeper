// Command menueval measures how well Aum reads real menus (#1103): what it
// got right, how long it took and what it cost, against a list of what is
// printed. It uses the app's own page fetch, prompt and checks, calls the
// model once per menu, and touches no database.
//
//	ANTHROPIC_API_KEY=… go run ./cmd/menueval cmd/menueval/testdata/*.json
//
// Set AI_PRICES as the app does (docs/assistant.md); without it the cost is at
// the app's high fallback price, and the report says so.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/menufetch"
	"aumkeeper/internal/services"
)

// menuCase is one menu and what is printed on it.
type menuCase struct {
	Name string `json:"name"`
	// Source is a web address, or files next to the case.
	URL   string   `json:"url"`
	Files []string `json:"files"`
	// Items are "name | size | price"; size and price may be empty.
	Items []string `json:"items"`
}

// score compares a reading with what is printed.
type score struct {
	Want, Found        int
	Missed, Extra      []string
	Prices, PriceRight int // printed prices, and those read right
	PriceBlank         int // printed, but left for the owner to type
	Wrong              []string
}

func key(name, size string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " ") + " | " + strings.Join(strings.Fields(size), " "))
}

func grade(want []string, got domain.MenuDraft) (s score) {
	read := map[string]string{}
	for _, x := range got.Items {
		if len(x.Variants) == 0 {
			read[key(x.Name, "")] = x.Price
		}
		for _, v := range x.Variants {
			read[key(x.Name, v.Name)] = v.Price
		}
	}
	for _, line := range want {
		parts := append(strings.Split(line, "|"), "", "")
		k, price := key(parts[0], parts[1]), strings.TrimSpace(parts[2])
		s.Want++
		if price != "" {
			s.Prices++
		}
		have, ok := read[k]
		delete(read, k)
		switch {
		case !ok:
			s.Missed = append(s.Missed, k)
			continue
		case have == price && price != "":
			s.PriceRight++
		case have == "" && price != "":
			s.PriceBlank++
		case have != price: // wrong, or made up where none is printed
			s.Wrong = append(s.Wrong, fmt.Sprintf("%s: read %s, printed %q", k, have, price))
		}
		s.Found++
	}
	for k := range read {
		s.Extra = append(s.Extra, k)
	}
	return s
}

func main() {
	apiKey := os.Getenv("ANTHROPIC_API_KEY")
	if apiKey == "" || len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: ANTHROPIC_API_KEY=… menueval case.json…")
		os.Exit(2)
	}
	prices, err := aispend.ParsePrices(os.Getenv("AI_PRICES"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	model := os.Getenv("ASSISTANT_MODEL")
	if model == "" {
		model = config.DefaultAssistantModel
	}
	bad := false
	for _, path := range os.Args[1:] {
		if err := run(os.Stdout, path, apiKey, model, prices); err != nil {
			fmt.Printf("%s: FAILED: %v\n\n", path, err)
			bad = true
		}
	}
	if bad {
		os.Exit(1)
	}
}

func run(out io.Writer, path, apiKey, model string, prices aispend.Prices) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var c menuCase
	if err := json.Unmarshal(raw, &c); err != nil {
		return err
	}
	var in, answer int64
	usage := option.WithMiddleware(func(r *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		resp, err := next(r)
		if err != nil || resp.StatusCode != http.StatusOK {
			return resp, err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
		var u struct {
			Usage struct {
				In  int64 `json:"input_tokens"`
				Out int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(body, &u) == nil {
			in, answer = in+u.Usage.In, answer+u.Usage.Out
		}
		return resp, err
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	began := time.Now()
	var files [][]byte
	for _, f := range c.Files {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(path), f))
		if err != nil {
			return err
		}
		files = append(files, b)
	}
	src, _, err := services.MenuSourceOf(ctx, menufetch.Fetcher{}.Get, c.URL, files)
	if err != nil {
		return err
	}
	draft, err := assistant.NewClaude(apiKey, model, usage).ReadMenu(ctx, src)
	took := time.Since(began)
	if err != nil {
		return fmt.Errorf("after %.1fs: %w", took.Seconds(), err)
	}
	s := grade(c.Items, draft)
	cost := prices.For(model).Millicents(in, answer)
	fallback := ""
	if !prices.Has(model) {
		fallback = " (at the fallback price; set AI_PRICES for the real one)"
	}
	fmt.Fprintf(out, "%s\n  model    %s\n  time     %.1fs (target 90s)\n  tokens   %d in, %d out\n  cost     $%.4f%s\n", c.Name, model, took.Seconds(), in, answer, float64(cost)/100000, fallback)
	fmt.Fprintf(out, "  products %d of %d found, %d not on the menu\n  prices   %d of %d right, %d left blank, %d wrong\n", s.Found, s.Want, len(s.Extra), s.PriceRight, s.Prices, s.PriceBlank, len(s.Wrong))
	for label, list := range map[string][]string{"missed": s.Missed, "not on the menu": s.Extra, "wrong price": s.Wrong, "note": draft.Notes} {
		for _, x := range list {
			fmt.Fprintf(out, "    %s: %s\n", label, x)
		}
	}
	fmt.Fprintln(out)
	return nil
}
