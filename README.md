# quickclaude (qc)

Quick, one-shot questions to Claude from the command line. For when you don't
know how to do something in the shell and want a fast answer without opening
a chat window.

```
$ qc how do I find files modified in the last 24 hours
```
```
find . -mtime -1
```

Pipe command output in as context:

```
$ some_command 2>&1 | qc why did this fail
```

## Install

Requires Go 1.21+ and an Anthropic API key.

```
make install        # builds and installs `quickclaude` + a `qc` symlink to ~/.local/bin
```

Override the install location with `PREFIX`:

```
make install PREFIX=/usr/local/bin
```

Make sure the install directory is on your `PATH`.

## Auth

`qc` reads credentials the same way every Anthropic SDK does: `ANTHROPIC_API_KEY`
in the environment, or a profile from `ant auth login` if you have the
[Anthropic CLI](https://platform.claude.com/docs/en/api/sdks/cli) installed.

```
export ANTHROPIC_API_KEY=sk-ant-...
```

## Usage

```
qc <question>
qc "how do I find files modified in the last 24 hours"
some_command 2>&1 | qc why did this fail
```

Flags:

| Flag | Default | Description |
|---|---|---|
| `-m`, `-model` | `claude-sonnet-5` | model to use |
| `-e`, `-effort` | `low` | reasoning effort: `low`, `medium`, `high`, `xhigh`, `max` |
| `-max-tokens` | `1024` | maximum tokens in the response |
| `-system` | | extra instructions appended to the system prompt |
| `-no-stream` | | wait for the full response instead of streaming it |
| `-version` | | print the version and exit |

Defaults for `-model`, `-effort`, and `-max-tokens` can also be set via
`QUICKCLAUDE_MODEL`, `QUICKCLAUDE_EFFORT`, and `QUICKCLAUDE_MAX_TOKENS`.

Answers stream by default and default to low reasoning effort, since the
whole point is a fast answer to a quick question — use `-e medium` or
higher, or a bigger model, if you want more careful answers.
