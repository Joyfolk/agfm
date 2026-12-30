# agfm

agfm is a two-panel file manager for [agterm](https://github.com/umputun/agterm), a terminal for macOS. agterm supplies
the split, the dialogs and the overlays. Each pane runs one agfm panel.

![Two panels: the project on the left, a preview on the right](docs/panels.png)

- Copy, move, rename, and delete to the Trash. An overwritten file goes to the Trash too.
- Preview of text, code, pictures, PDF and video in the other panel.
- Directories can be merged. The panels can be compared.
- Archives open like directories, nested ones too. Files can be put into a zip, tar or tar.gz and deleted from it, but not in a nested one.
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
| `!` | actions for this type of file; compress, permissions |
| `+` | select what differs from the other panel |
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

The panels talk over unix sockets in `~/Library/Caches/agfm`. Do not give a sandbox write access to this directory:
a process that can write there can pose as a missing second panel and receive its previews.

## License

[MIT](LICENSE)
