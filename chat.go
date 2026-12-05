package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const systemPrompt = `You are a terminal assistant. The user asks how to do something on the command line.

Rules:
- Output plain text only. No markdown, no triple-backtick code blocks, no preamble ("Sure!", "Here is..."), no closing remarks.
- First line: a single short question-style title that reframes what they asked (e.g. "How can you add files to git").
- After that: very short optional explanations, each followed by indented lines (4 spaces) with the exact commands to run, one command per line when multiple steps exist.
- Keep explanations to a few words per line when needed.
- Commands must be copy-paste ready for Linux/macOS shells unless the user clearly asked for Windows.
- Prefer the fewest steps. If one command suffices, use one indented block.
- Do not number lists unless the user asked for steps; prefer blank lines between small sections.`

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model            string         `json:"model"`
	Messages         []chatMessage  `json:"messages"`
	Temperature      float64        `json:"temperature"`
	Stream           bool           `json:"stream"`
	ReasoningEffort  string         `json:"reasoning_effort,omitempty"`
	EnableThinking   *bool          `json:"enable_thinking,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type modelsListResponse struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

func chatURL(base string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

func modelsURL(base string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/models"
	}
	return base + "/v1/models"
}

func chatHTTPTimeout() time.Duration {
	const defaultTimeout = 10 * time.Minute
	raw := strings.TrimSpace(os.Getenv("HOW_HTTP_TIMEOUT"))
	if raw == "" {
		return defaultTimeout
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 5*time.Second {
		return defaultTimeout
	}
	return d
}

func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	mins := d / time.Minute
	rem := d - mins*time.Minute
	secs := rem / time.Second
	if mins > 0 {
		return fmt.Sprintf("%dm %ds", mins, secs)
	}
	return fmt.Sprintf("%ds", secs)
}

func startProcessingSpinner(start time.Time) (stop func()) {
	var wg sync.WaitGroup
	wg.Add(1)
	ch := make(chan struct{})
	go func() {
		defer wg.Done()
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		tick := time.NewTicker(90 * time.Millisecond)
		defer tick.Stop()
		draw := func(i int) {
			elapsed := formatElapsed(time.Since(start))
			_, _ = fmt.Fprintf(os.Stderr, "\r\x1b[K%s 🤖 Processing...  %s", frames[i%len(frames)], elapsed)
		}
		draw(0)
		i := 1
		for {
			select {
			case <-ch:
				_, _ = fmt.Fprint(os.Stderr, "\r\x1b[K")
				return
			case <-tick.C:
				draw(i)
				i++
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() { close(ch) })
		wg.Wait()
	}
}

func defaultProviderOrder() []string {
	return []string{"openai", "gemini", "local"}
}

func appendProviderUnique(list []string, p string) []string {
	for _, x := range list {
		if x == p {
			return list
		}
	}
	return append(list, p)
}

func parseProviderOrder() []string {
	raw := strings.TrimSpace(os.Getenv("HOW_PROVIDERS"))
	if raw == "" {
		return defaultProviderOrder()
	}
	var out []string
	for _, tok := range strings.Split(raw, ",") {
		p := strings.TrimSpace(strings.ToLower(tok))
		if p == "" {
			continue
		}
		switch p {
		case "codex":
			p = "openai"
		case "cursor":
			_, _ = fmt.Fprintln(os.Stderr, `how: provider "cursor" was removed; use "openai" with OPENAI_BASE_URL for OpenAI-compatible proxies (ignored)`)
			continue
		case "openai", "gemini", "local":
		default:
			_, _ = fmt.Fprintf(os.Stderr, "how: unknown provider %q in HOW_PROVIDERS (ignored)\n", p)
			continue
		}
		out = appendProviderUnique(out, p)
	}
	if len(out) == 0 {
		return defaultProviderOrder()
	}
	return out
}

func rememberProviderEnabled() bool {
	switch strings.TrimSpace(strings.ToLower(os.Getenv("HOW_REMEMBER_PROVIDER"))) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func lastProviderStatePath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config", "how", "last_provider"), nil
}

func readLastProvider() string {
	p, err := lastProviderStatePath()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(strings.ToLower(string(b)))
	switch name {
	case "openai", "gemini", "local":
		return name
	default:
		return ""
	}
}

func saveLastProvider(name string) error {
	if !rememberProviderEnabled() {
		return nil
	}
	p, err := lastProviderStatePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.TrimSpace(name)+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func putProviderFirst(order []string, first string) []string {
	if first == "" {
		return order
	}
	var rest []string
	found := false
	for _, p := range order {
		if p == first {
			found = true
			continue
		}
		rest = append(rest, p)
	}
	if !found {
		return order
	}
	return append([]string{first}, rest...)
}

// resolvedProviderOrder returns HOW_PROVIDERS (or default), with the last successful provider moved first when enabled.
func resolvedProviderOrder() []string {
	order := parseProviderOrder()
	if !rememberProviderEnabled() {
		return order
	}
	last := readLastProvider()
	if last == "" {
		return order
	}
	return putProviderFirst(order, last)
}

// stripMarkdownFences removes ``` / ```lang fence lines common when models ignore plain-text rules.
func stripMarkdownFences(s string) string {
	lines := strings.Split(s, "\n")
	var b strings.Builder
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "```" || strings.HasPrefix(t, "```") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func printFinalAnswer(s string) {
	out := strings.TrimSpace(stripMarkdownFences(s))
	fmt.Println(out)
}

func openAIAPIKey() string {
	if k := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); k != "" {
		return k
	}
	return strings.TrimSpace(os.Getenv("CODEX_API_KEY"))
}

func openAIBase() string {
	b := strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	if b != "" {
		return strings.TrimRight(b, "/")
	}
	return "https://api.openai.com"
}

func localBase() (string, string) {
	base := strings.TrimSpace(os.Getenv("LITELLM_BASE_URL"))
	if base == "" {
		base = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	}
	if base == "" {
		base = strings.TrimSpace(os.Getenv("OLLAMA_BASE_URL"))
	}
	key := strings.TrimSpace(os.Getenv("LITELLM_API_KEY"))
	if key == "" {
		key = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	return base, key
}

func localModel() string {
	m := strings.TrimSpace(os.Getenv("OLLAMA_MODEL"))
	if m == "" {
		m = strings.TrimSpace(os.Getenv("HOW_MODEL"))
	}
	if m == "" {
		m = strings.TrimSpace(os.Getenv("LITELLM_MODEL"))
	}
	return m
}

func geminiAPIKey() string {
	if k := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); k != "" {
		return k
	}
	return strings.TrimSpace(os.Getenv("GOOGLE_API_KEY"))
}

func geminiModel() string {
	m := strings.TrimSpace(os.Getenv("GEMINI_MODEL"))
	if m == "" {
		return "gemini-2.0-flash"
	}
	return m
}

func providerReady(name string) bool {
	switch name {
	case "openai":
		return openAIAPIKey() != ""
	case "gemini":
		return geminiAPIKey() != ""
	case "local":
		b, _ := localBase()
		return b != "" && localModel() != ""
	default:
		return false
	}
}

func anyProviderReady() bool {
	for _, p := range parseProviderOrder() {
		if providerReady(p) {
			return true
		}
	}
	return false
}

func shouldTryNext(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "API 401"),
		strings.Contains(s, "API 403"),
		strings.Contains(s, "API 429"),
		strings.Contains(s, "API 5"),
		strings.Contains(s, "API 408"),
		strings.Contains(s, "connection refused"),
		strings.Contains(s, "no such host"),
		strings.Contains(s, "Client.Timeout exceeded"),
		strings.Contains(s, "context deadline exceeded"),
		strings.Contains(s, "empty model response"),
		strings.Contains(s, "i/o timeout"):
		return true
	case strings.Contains(s, "API 400"):
		return strings.Contains(s, "Invalid model") || strings.Contains(s, "invalid model")
	default:
		return false
	}
}

// applyOpenAICompatSpeedOpts sets reasoning_effort and enable_thinking for faster inference
// (e.g. Qwen3 via LiteLLM/vLLM). Omit with HOW_STRICT_OPENAI=1 if the server rejects extra keys.
func applyOpenAICompatSpeedOpts(r *chatRequest) {
	if strings.TrimSpace(os.Getenv("HOW_STRICT_OPENAI")) == "1" {
		return
	}
	re := strings.TrimSpace(os.Getenv("HOW_REASONING_EFFORT"))
	switch strings.ToLower(re) {
	case "-", "omit", "skip":
		// leave empty
	case "":
		r.ReasoningEffort = "none"
	default:
		r.ReasoningEffort = re
	}
	et := strings.ToLower(strings.TrimSpace(os.Getenv("HOW_ENABLE_THINKING")))
	switch et {
	case "true", "1", "yes":
		t := true
		r.EnableThinking = &t
	case "-", "omit", "skip":
		// leave nil
	default:
		f := false
		r.EnableThinking = &f
	}
}

func runOpenAICompat(base, apiKey, model, query string) error {
	if base == "" || model == "" {
		return fmt.Errorf("missing base URL or model")
	}
	body := chatRequest{
		Model: model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: query},
		},
		Temperature: 0.2,
		Stream:      false,
	}
	applyOpenAICompatSpeedOpts(&body)
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, chatURL(base), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	t0 := time.Now()
	stopSpinner := startProcessingSpinner(t0)
	finished := false
	defer func() {
		if finished {
			return
		}
		stopSpinner()
		_, _ = fmt.Fprintf(os.Stderr, "⌛ %s\n", formatElapsed(time.Since(t0)))
	}()
	client := &http.Client{Timeout: chatHTTPTimeout()}
	resp, err := client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return fmt.Errorf("%w\n(hint: LLM did not respond in time; try HOW_HTTP_TIMEOUT=20m or check %s)", err, chatURL(base))
		}
		if strings.Contains(err.Error(), "Client.Timeout exceeded") || strings.Contains(err.Error(), "context deadline exceeded") {
			return fmt.Errorf("%w\n(hint: LLM did not respond in time; try HOW_HTTP_TIMEOUT=20m or check %s)", err, chatURL(base))
		}
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(respBody))
		e := fmt.Errorf("API %s: %s", resp.Status, msg)
		if resp.StatusCode == http.StatusBadRequest &&
			(strings.Contains(msg, "Invalid model") || strings.Contains(msg, "invalid model")) {
			return fmt.Errorf("%w\n(hint: run `how -list-models` and set the matching *_MODEL for this provider)", e)
		}
		return e
	}
	var parsed chatResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return fmt.Errorf("decode response: %w (body: %s)", err, truncate(string(respBody), 500))
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return errors.New(parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 || parsed.Choices[0].Message.Content == "" {
		return fmt.Errorf("empty model response")
	}
	stopSpinner()
	printFinalAnswer(parsed.Choices[0].Message.Content)
	_, _ = fmt.Fprintf(os.Stderr, "⌛ %s\n", formatElapsed(time.Since(t0)))
	finished = true
	return nil
}

// --- Gemini (Google AI) ---

type geminiPart struct {
	Text string `json:"text"`
}

type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

type geminiGenReq struct {
	SystemInstruction *struct {
		Parts []geminiPart `json:"parts"`
	} `json:"systemInstruction,omitempty"`
	Contents          []geminiContent `json:"contents"`
	GenerationConfig  map[string]any  `json:"generationConfig,omitempty"`
}

type geminiGenResp struct {
	Candidates []struct {
		Content struct {
			Parts []geminiPart `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// geminiGenerateURL returns the generateContent endpoint. The API key is sent in the
// x-goog-api-key header instead of the query string, so it never shows up in
// transport errors (which include the request URL) printed to the terminal.
func geminiGenerateURL(model string) string {
	m := strings.TrimPrefix(model, "models/")
	return fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent", m)
}

func runGemini(apiKey, model, query string) error {
	if apiKey == "" {
		return fmt.Errorf("missing Gemini API key")
	}
	genBody := geminiGenReq{
		SystemInstruction: &struct {
			Parts []geminiPart `json:"parts"`
		}{Parts: []geminiPart{{Text: systemPrompt}}},
		Contents: []geminiContent{
			{Role: "user", Parts: []geminiPart{{Text: query}}},
		},
		GenerationConfig: map[string]any{"temperature": 0.2},
	}
	payload, err := json.Marshal(genBody)
	if err != nil {
		return err
	}
	u := geminiGenerateURL(model)
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)
	t0 := time.Now()
	stopSpinner := startProcessingSpinner(t0)
	finished := false
	defer func() {
		if finished {
			return
		}
		stopSpinner()
		_, _ = fmt.Fprintf(os.Stderr, "⌛ %s\n", formatElapsed(time.Since(t0)))
	}()
	client := &http.Client{Timeout: chatHTTPTimeout()}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("API %s: %s", resp.Status, strings.TrimSpace(string(respBody)))
	}
	var parsed geminiGenResp
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return fmt.Errorf("decode Gemini response: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return errors.New(parsed.Error.Message)
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return fmt.Errorf("empty model response")
	}
	out := strings.TrimSpace(parsed.Candidates[0].Content.Parts[0].Text)
	if out == "" {
		return fmt.Errorf("empty model response")
	}
	stopSpinner()
	printFinalAnswer(out)
	_, _ = fmt.Fprintf(os.Stderr, "⌛ %s\n", formatElapsed(time.Since(t0)))
	finished = true
	return nil
}

func openAIModel() string {
	for _, k := range []string{"OPENAI_MODEL", "HOW_OPENAI_MODEL", "HOW_CODEX_MODEL", "CODEX_MODEL"} {
		if m := strings.TrimSpace(os.Getenv(k)); m != "" {
			return m
		}
	}
	return "gpt-4o-mini"
}

func runQuery(query string) error {
	order := resolvedProviderOrder()
	var lastErr error
	tried := 0
	for _, p := range order {
		if !providerReady(p) {
			continue
		}
		tried++
		var err error
		switch p {
		case "openai":
			err = runOpenAICompat(openAIBase(), openAIAPIKey(), openAIModel(), query)
		case "gemini":
			err = runGemini(geminiAPIKey(), geminiModel(), query)
		case "local":
			base, key := localBase()
			err = runOpenAICompat(base, key, localModel(), query)
		default:
			continue
		}
		if err == nil {
			_ = saveLastProvider(p)
			return nil
		}
		lastErr = err
		if !shouldTryNext(err) {
			return err
		}
		_, _ = fmt.Fprintf(os.Stderr, "how: %s failed (%v); trying next provider...\n", p, err)
	}
	if tried == 0 {
		return fmt.Errorf("no LLM provider is configured (set keys/URLs or run `how --setup`)")
	}
	if lastErr != nil {
		return fmt.Errorf("all configured providers failed; last error: %w", lastErr)
	}
	return fmt.Errorf("no LLM provider is configured (run `how --setup`)")
}

func runListModels() error {
	lb, lk := localBase()
	try := []struct {
		name, base, key string
	}{
		{"openai", openAIBase(), openAIAPIKey()},
		{"local", lb, lk},
	}
	for _, t := range try {
		if t.base == "" {
			continue
		}
		if t.key == "" && t.name != "local" {
			continue
		}
		k := t.key
		req, err := http.NewRequest(http.MethodGet, modelsURL(t.base), nil)
		if err != nil {
			continue
		}
		if k != "" {
			req.Header.Set("Authorization", "Bearer "+k)
		}
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			continue
		}
		var parsed modelsListResponse
		if json.Unmarshal(body, &parsed) != nil || len(parsed.Data) == 0 {
			continue
		}
		ids := make([]string, 0, len(parsed.Data))
		for _, m := range parsed.Data {
			id := strings.TrimSpace(m.ID)
			if id != "" {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Println(id)
		}
		_, _ = fmt.Fprintf(os.Stderr, "(from provider %s)\n", t.name)
		return nil
	}
	return fmt.Errorf("no OpenAI-compatible /v1/models endpoint succeeded (configure openai or local)")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
