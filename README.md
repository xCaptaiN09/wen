# wen

![wen preview](assets/preview.png)

Terminal coding agent written in Go.

## Requirements

- Go 1.27.4+
- Chromium (for session login)
- `wl-paste` (optional, for Wayland clipboard image paste)

## Build and Install

```sh
go build -o wen ./cmd/wen
install -Dm755 wen ~/.local/bin/wen
```

## Usage

Sign in, then start an interactive session:

```sh
wen login
wen
```

If the service rejects a saved session with HTTP 401, run `wen login` again.

### CLI Commands and Flags

| Command / Flag | Description |
| --- | --- |
| `wen` | Start an interactive session |
| `wen -p "<prompt>"` | Run a single one-shot prompt |
| `wen login` | Authenticate and save local session |
| `wen resume [id]` | Resume an earlier chat |
| `wen chats` | List recent chats |
| `wen models` | List available models |
| `wen model [id]` | Print or set the default model |
| `wen status` | Show session and usage status |
| `-m, --model <id>` | Override model for the session |
| `-y, --yes` | Auto-approve file writes and shell commands |
| `--effort <fast, auto, think>` | Set reasoning effort |
| `--hide-thinking` / `--show-thinking` | Toggle thinking output visibility |

### Interactive Commands

- `/status` - Show account, usage, model, effort, and undo count
- `/models [id|#]` - Switch model interactively
- `/effort [fast|auto|think]` - Change reasoning effort
- `/thinking [on|off]` - Show or hide thinking output
- `/undo` - Revert the last `write_file` or `edit_file`
- `/compact` - Summarize conversation into a fresh chat
- `/attach <path>` - Attach an image for the next prompt
- `/clear` - Clear all pending image attachments
- `/resume [id|#]` - Switch to a previous chat
- `/ps` - List shell commands executed in this session
- `/new` - Start a new chat
- `/auto` - Toggle tool auto-approval
- `/help` - Show built-in help
- `/exit` - Exit and print resume ID

### Input and Shortcuts

- `@file` - Autocomplete and attach project files inline
- `!command` - Run a shell command directly without a model turn
- `Ctrl+V` - Paste clipboard image or text
- `Ctrl+X` - Remove the last attached image without clearing text
- Drag and drop - Drop an image path into the prompt to attach
- `Esc` or `Ctrl+C` (streaming) - Cancel the active response
- `Ctrl+C` (at prompt) - Clear input (press twice to exit)
- `AGENTS.md` / `WEN.md` - Automatically loaded from the working directory

## License

MIT
