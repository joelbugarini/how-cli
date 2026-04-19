package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

func loadConfigFile(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.IndexByte(line, '=')
		if i <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:i])
		val := strings.TrimSpace(line[i+1:])
		if key == "" {
			continue
		}
		out[key] = val
	}
	return out, nil
}

// applyEnvFromMap sets keys from m only when the process environment does not already define them.
func applyEnvFromMap(m map[string]string) error {
	for k, v := range m {
		if _, ok := os.LookupEnv(k); ok {
			continue
		}
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}

// globalConfigPath returns the user-wide config file (~/.config/how/config).
func globalConfigPath() (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config", "how", "config"), nil
}

func useLocalConfigFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("HOW_LOCAL_CONFIG"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// loadMergedConfig reads KEY=value files in order; later files override earlier keys.
// Default: only ~/.config/how/config (global user config). Optional: ./config.md when
// includeProject is true or HOW_LOCAL_CONFIG=1. Explicit -c is merged last.
// Shell environment always wins over files.
func loadMergedConfig(explicitConfig string, includeProject bool) error {
	global, err := globalConfigPath()
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	var paths []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}
	add(global)
	if includeProject || useLocalConfigFromEnv() {
		add("config.md")
	}
	if explicitConfig != "" {
		add(explicitConfig)
	}
	merged := make(map[string]string)
	for _, p := range paths {
		m, err := loadConfigFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%s: %w", p, err)
		}
		for k, v := range m {
			merged[k] = v
		}
	}
	return applyEnvFromMap(merged)
}

func readLine(in *bufio.Reader, prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	s, err := in.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

func readSecret(in *bufio.Reader, prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	s, err := in.ReadString('\n')
	return strings.TrimSpace(s), err
}

func appendConfigLine(path, key, value string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s=%s\n", key, value)
	return err
}

func runWizard(outPath string) error {
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "how — setup wizard")
	fmt.Fprintln(os.Stderr, "──────────────────")
	fmt.Fprintln(os.Stderr, "This writes KEY=value lines to:", outPath)
	fmt.Fprintln(os.Stderr, "That file is your global config for all directories (optional ./config.md: --project-config or HOW_LOCAL_CONFIG=1).")
	fmt.Fprintln(os.Stderr, "Shell environment variables always override the file.")
	fmt.Fprintln(os.Stderr, "")

	in := bufio.NewReader(os.Stdin)
	yn := func(prompt string) bool {
		s, _ := readLine(in, prompt+" [y/N]: ")
		return strings.EqualFold(s, "y") || strings.EqualFold(s, "yes")
	}

	// OpenAI
	fmt.Fprintln(os.Stderr, "1) OpenAI — platform API (cloud models, Codex-capable model ids, or any OpenAI-compatible base URL).")
	fmt.Fprintln(os.Stderr, "   API keys: https://platform.openai.com/api-keys")
	fmt.Fprintln(os.Stderr, "   Codex on the same API: https://developers.openai.com/codex/guides/api-key")
	if yn("   Configure OpenAI?") {
		key, err := readSecret(in, "   Paste OPENAI_API_KEY: ")
		if err != nil || key == "" {
			fmt.Fprintln(os.Stderr, "   (skipped)")
		} else {
			if err := appendConfigLine(outPath, "OPENAI_API_KEY", key); err != nil {
				return err
			}
			defm, _ := readLine(in, "   Model id [gpt-4o-mini]: ")
			if defm != "" {
				if err := appendConfigLine(outPath, "OPENAI_MODEL", defm); err != nil {
					return err
				}
			}
			fmt.Fprintln(os.Stderr, "   Saved.")
		}
	}

	// Gemini
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "2) Google Gemini — Google AI Studio API key.")
	fmt.Fprintln(os.Stderr, "   Create a key: https://aistudio.google.com/app/apikey")
	if yn("   Configure Gemini?") {
		key, err := readSecret(in, "   Paste GEMINI_API_KEY (or use GOOGLE_API_KEY): ")
		if err != nil || key == "" {
			fmt.Fprintln(os.Stderr, "   (skipped)")
		} else {
			if err := appendConfigLine(outPath, "GEMINI_API_KEY", key); err != nil {
				return err
			}
			gm, _ := readLine(in, "   Model id [gemini-2.0-flash]: ")
			if gm != "" {
				if err := appendConfigLine(outPath, "GEMINI_MODEL", gm); err != nil {
					return err
				}
			}
			fmt.Fprintln(os.Stderr, "   Saved.")
		}
	}

	// Local / LiteLLM
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "3) Local LLM — LiteLLM, Ollama bridge, or any OpenAI-compatible /v1 server.")
	fmt.Fprintln(os.Stderr, "   Used last by default so cloud keys are preferred when set.")
	if yn("   Configure local / LiteLLM?") {
		u, _ := readLine(in, "   LITELLM_BASE_URL (or OLLAMA_BASE_URL): ")
		if u != "" {
			if err := appendConfigLine(outPath, "LITELLM_BASE_URL", strings.TrimSpace(u)); err != nil {
				return err
			}
		}
		if yn("   Add LITELLM_API_KEY?") {
			k, err := readSecret(in, "   LITELLM_API_KEY: ")
			if err == nil && k != "" {
				_ = appendConfigLine(outPath, "LITELLM_API_KEY", k)
			}
		}
		md, _ := readLine(in, "   OLLAMA_MODEL / LiteLLM model id: ")
		if md != "" {
			if err := appendConfigLine(outPath, "OLLAMA_MODEL", md); err != nil {
				return err
			}
		}
		fmt.Fprintln(os.Stderr, "   Saved.")
	}

	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Optional: set HOW_PROVIDERS=comma-separated order, e.g.")
	fmt.Fprintln(os.Stderr, "  HOW_PROVIDERS=gemini,openai,local")
	fmt.Fprintln(os.Stderr, "Default order: openai,gemini,local (local last).")
	fmt.Fprintln(os.Stderr, "OpenAI-compatible proxies: set OPENAI_BASE_URL + OPENAI_API_KEY + OPENAI_MODEL.")
	fmt.Fprintln(os.Stderr, "After a successful run, the working provider is saved and tried first next time (~/.config/how/last_provider).")
	fmt.Fprintln(os.Stderr, "Disable with: HOW_REMEMBER_PROVIDER=0")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Done. Run: how \"your question\"")
	return nil
}

func defaultUserConfigPath() (string, error) {
	return globalConfigPath()
}

func main() {
	configPath := flag.String("c", "", "extra config file merged last (overrides ~/.config/how/config). Env always wins.")
	projectConfig := flag.Bool("project-config", false, "also merge ./config.md after global (or set HOW_LOCAL_CONFIG=1)")
	listModels := flag.Bool("list-models", false, "print model ids from GET /v1/models (OpenAI-compatible) and exit")
	setup := flag.Bool("setup", false, "interactive wizard to write ~/.config/how/config")
	flag.Parse()

	explicit := strings.TrimSpace(*configPath)
	if err := loadMergedConfig(explicit, *projectConfig); err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}

	if *setup {
		out, err := defaultUserConfigPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := runWizard(out); err != nil {
			fmt.Fprintln(os.Stderr, "wizard:", err)
			os.Exit(1)
		}
		return
	}

	if *listModels {
		if err := runListModels(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: how [-c file] [-project-config] [-list-models] [-setup] <question>")
		fmt.Fprintln(os.Stderr, "       Config: ~/.config/how/config (global). Optional ./config.md: -project-config or HOW_LOCAL_CONFIG=1")
		fmt.Fprintln(os.Stderr, "       HOW_PROVIDERS=openai,gemini,local (default; last success is tried first)")
		fmt.Fprintln(os.Stderr, "       HOW_REMEMBER_PROVIDER=0 to disable ~/.config/how/last_provider")
		fmt.Fprintln(os.Stderr, "       OpenAI-compat: default reasoning_effort=none, enable_thinking=false (set HOW_STRICT_OPENAI=1 to omit)")
		os.Exit(2)
	}

	if !anyProviderReady() {
		fmt.Fprintln(os.Stderr, "No provider is configured. Run:  how --setup")
		os.Exit(1)
	}

	query := strings.TrimSpace(strings.Join(args, " "))
	if err := runQuery(query); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
