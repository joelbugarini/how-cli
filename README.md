# how

`how` is a small terminal tool that asks an LLM how to do something on the command line. Answers are plain text: a short title line, then brief notes and indented commands you can copy and paste (Linux/macOS by default).

## Requirements

- [Go](https://go.dev/dl/) 1.22 or newer

## Build

```bash
go build -o how .
```

Install on your `PATH` (optional):

```bash
go install .
```

## Quick start

1. **Configure credentials** (writes `~/.config/how/config`):

   ```bash
   how --setup
   ```

2. **Ask a question** (arguments are joined into one prompt):

   ```bash
   how add all files in this folder to git
   ```

If nothing is configured, run `how --setup` or set the environment variables below.

## Configuration

Configuration is merged in this order; **shell environment always overrides files**:

1. `~/.config/how/config` (global `KEY=value` lines, `#` comments allowed)
2. Optional `./config.md` in the current project when you pass `-project-config` or set `HOW_LOCAL_CONFIG=1` (`true` / `1` / `yes` / `on`)
3. An extra file from `-c /path/to/file` (merged last among files)

## Providers

Supported backends:

| Provider | Typical variables |
|----------|-------------------|
| **OpenAI** (and OpenAI-compatible APIs) | `OPENAI_API_KEY` (or `CODEX_API_KEY`), optional `OPENAI_BASE_URL`, `OPENAI_MODEL` |
| **Google Gemini** | `GEMINI_API_KEY` or `GOOGLE_API_KEY`, optional `GEMINI_MODEL` (default `gemini-2.0-flash`) |
| **Local / LiteLLM / Ollama bridge** | `LITELLM_BASE_URL` or `OLLAMA_BASE_URL` (and optional `OPENAI_BASE_URL`), `OLLAMA_MODEL` (or `HOW_MODEL` / `LITELLM_MODEL`), optional `LITELLM_API_KEY` |

Default try order is **openai → gemini → local**. After a successful run, the working provider is stored in `~/.config/how/last_provider` and tried first next time (disable with `HOW_REMEMBER_PROVIDER=0`). Override order with `HOW_PROVIDERS`, for example:

```bash
export HOW_PROVIDERS=gemini,openai,local
```

## Useful flags and env

| Flag / env | Purpose |
|------------|---------|
| `-c FILE` | Merge an extra `KEY=value` file last |
| `-project-config` | Also load `./config.md` |
| `-list-models` | List model IDs from a working OpenAI-compatible `GET /v1/models` (OpenAI or local) |
| `HOW_HTTP_TIMEOUT` | HTTP client timeout (default 10m), e.g. `20m` |
| `HOW_STRICT_OPENAI=1` | Omit extra OpenAI-compat fields some servers reject |
| `HOW_REASONING_EFFORT` / `HOW_ENABLE_THINKING` | Tune OpenAI-compat speed options (see usage in `how` with no args) |
