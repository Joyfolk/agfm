# agfm

agfm is a two-panel file manager for [agterm](https://github.com/umputun/agterm), a terminal for macOS. agterm supplies
the split, the dialogs and the overlays. Each pane runs one agfm panel.

![Two panels: the project on the left, a preview on the right](docs/panels.png)

- Copy, move, rename, and delete to the Trash. An overwritten file goes to the Trash too.
- Preview of text, code, pictures, PDF and video in the other panel.
- Archives open like directories, nested ones too. They are read-only.
- Viewers, editors, actions and colors by file type, in one config file.
- AI agents can show you files, or ask you to choose some. They cannot change files through agfm.

## Install

You need macOS 15 or later and agterm with its command line tool (**Help > Install Command Line Tool** in agterm).

Download the binary, for Apple silicon and Intel:

```sh
mkdir -p ~/bin && cd "$(mktemp -d)" &&
curl -fLO https://github.com/Joyfolk/agfm/releases/latest/download/agfm-macos-universal.tar.gz &&
tar -xzf agfm-macos-universal.tar.gz agfm && mv agfm ~/bin/
```

If `~/bin` is not in your PATH, add `export PATH="$HOME/bin:$PATH"` to `~/.zshrc` and open a new shell.

The binary is not notarized by Apple. If you download it with a browser, macOS blocks it. Remove the mark from the
unpacked file with `xattr -d com.apple.quarantine ~/bin/agfm`.

Or build it, with Go 1.26 or later:

```sh
git clone https://github.com/Joyfolk/agfm && cd agfm
make install                         # builds and links ~/bin/agfm
```

## Use

Run these in agterm:

```sh
agfm                                 # two panels in a new session
agfm ~/Downloads ~/projects          # left and right directory
agfm --single                        # one panel
agfm --overlay                       # one panel over the current session
```

To open it with a key, add a line to `~/.config/agterm/keymap.conf`:

```
command "Files" ctrl+a>f ~/bin/agfm
```

The most used keys. Digits work as function keys: `5` is F5.

| Key | Action |
|---|---|
| Tab | other panel |
| Enter, Backspace | open, go up |
| Space | select |
| letters | find by name |
| `3`, `4` | view, edit |
| `5`, `6` | copy, move to the other panel |
| `7`, `8` | new directory, move to the Trash |
| `!` | actions for this type of file |
| Ctrl+Q | preview in the other panel |
| `,` and Ctrl+E | columns, settings |
| `1`, `0` | all keys, quit |

All keys: [help.md](help.md). Settings: [config.md](config.md), in `~/.config/agfm/config.toml`.

## Agents

An agent can ask you to choose files. The command waits and prints the chosen paths:

```sh
agfm pick --title "Which files to review?" --type file ~/projects/agfm
```

![The window in which the user chooses files](docs/pick.png)

An agent can also open agfm, go to a directory, select files, turn the preview on and read what you selected. It cannot
copy, move, delete, start programs or change settings: an agent may run in a sandbox, and agfm runs outside it.
See `agfm help agents`.

The skill in [skill/agfm](skill/agfm/SKILL.md) tells Claude Code and Codex when to use this. `make install-skill` links
it into `~/.claude/skills` and `~/.codex/skills`, for the agents you have. An existing directory is left alone.

## Design

- `ops.go`: file operations. Nothing is deleted except to the Trash; an overwritten target goes there too.
  A copy is written in a temporary directory (`.agfm-*.partial`) and renamed when complete. Directories are
  replaced, not merged. A move to another volume is a copy, then the source goes to the Trash.
- `peer.go`: the panels talk over unix sockets in `~/Library/Caches/agfm`, one per session and role.
  Any process of the user can write there, so a request can only navigate, select, focus, preview and read the state.
  A preview command from the user's settings runs only for a file on which the user has put the cursor.
  The panels do not prove to each other who they are: a process that can write to this directory can pose as a missing
  second panel and receive its previews. Do not give a sandbox write access there.
- `preview.go`: Ctrl+Q makes one panel send its current path, and the other panel draws the content. Cloud files
  that are not downloaded are not read.
- `archive.go`: archives as read-only trees, through the system `tar`. Files are extracted one by one into a
  temporary directory, which is deleted on leaving the archive unless an application got a file from it.
- `picture.go`: a Quick Look thumbnail, drawn with the kitty graphics protocol and Unicode placeholders.
- `actions.go`: kinds of files and the `!` menu. A new kind or action needs only the config.
- `pick.go`: `agfm pick`. The window has its own socket, which gives the answer to the process that asked.
- `commands.go`: the commands for other processes, one table for running, checking and help. `cli.go` is the client.
- `config.go`: a configured command runs through `/bin/sh` with the path as an argument, never as code.
- `agterm.go`: calls to `agtermctl`. A split cannot start with a command, so the launcher types it into
  the new shell. An existing split is never typed into.
- `AGFM_AGTERMCTL` replaces the `agtermctl` binary, for tests with canned dialog answers.

## Development

`make test` runs the tests, `make race-test` with the race detector, `make cover` with coverage. `make lint` runs go vet,
staticcheck, golangci-lint and govulncheck; the Makefile sets the versions of the last three. Dependencies are in
`vendor`: run `make tidy` after changing them. Pushing a tag `v*` publishes a release.

`AGFM_TEST_VOLUMES="/Volumes/A /Volumes/B" make test` also tests moves between volumes. A must be case-sensitive with
hard links, B case-insensitive. The test works in new directories that it deletes.

## Not done

Byte progress, directory merge, mouse, writing into archives, ssh, permissions.

## License

[MIT](LICENSE)
