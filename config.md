# agfm settings

There are two files:

- `~/.config/agfm/config.toml` is to be edited: programs, actions, kinds of files, colors,
  the time format, the shell, the archive limit. `$XDG_CONFIG_HOME` is respected. Without the file the
  defaults work.
- `~/Library/Application Support/agfm/view.json` is written by agfm: columns, sorting, hidden files. Do not
  edit it; use the keys `,` `;` `.`.

## How to change a setting

1. `agfm config` creates the file from the template if there is none, and prints its path.
2. Edit it. The file has the sections `[colors]` and `[kinds]` already: add lines to them. A second heading of
   the same section is an error in TOML. `[[files]]` blocks go to the end and can repeat.
3. `agfm config check` tells whether it is valid. An unknown setting is an error too.
4. `agfm config explain NAME` shows what a file name gets: kind, color, programs, actions.

Open panels apply the file within a second. With an error in it they show the message and keep the previous
settings. In a panel, Ctrl+E opens the file in the editor.

## Rules for files

A `[[files]]` block covers names by pattern (`match = ["*.go"]`), by kind (`kind = ["images"]`), or by either when
it has both. Case does not matter in patterns; names of kinds are lower case as listed. `agfm config template` lists the built-in kinds; `[kinds]` replaces them or adds new ones.

| Field | Meaning |
|---|---|
| `open` | Enter |
| `view` | F3 |
| `edit` | F4 |
| `preview` | text for the other panel (Ctrl+Q); must be fast and only print |
| `color` | of the name; goes before the color of the kind |
| `actions` | entries of the `!` menu: `{ name = "...", run = "...", wait = true }` |

For `open`, `view`, `edit`, `preview` and `color` the first matching block that sets the field wins, in the order
of the file, then the defaults. Actions of all matching blocks are joined; the first one with a name wins.

## Commands in rules

- A command is a `/bin/sh` line. It runs in a terminal over the session.
- `!` in front: without a terminal, for GUI programs. If it fails, its output goes to the status line.
- `preview` always runs without a terminal; what it prints is shown. For a file that another process has opened in the
  panel, the built-in preview is used instead.
- `{}` is the file, in an action all the selected files. Without `{}` they go last. Do not put quotes around `{}`.
- `$AGFM_OTHER` is the directory of the other panel; a single panel asks for one. In `preview` it is not set to that.
- `wait = true` keeps the output of an action on the screen until Enter; not for `!`.
- Instead of a command: `@image`, `@markdown`, `@html` (open, view), `@picture`, `@archive` (preview), `@browse` (open:
  enter an archive), `@menu` (open: show the actions), `@extract`, `@compress`, `@chmod` (actions).

## Example

```toml
big_archive = "500M"

[colors]
code = "#7aa2f7"
notes = "13"

[kinds]
notes = ["todo*", "*.note"]

[[files]]
kind = ["code", "config"]
open = "nvim"
edit = "!zed"

[[files]]
kind = ["images"]
actions = [
  { name = "To JPEG in the other panel", run = "!for f in {}; do o=\"$AGFM_OTHER/$(basename \"${f%.*}\").jpg\"; [ -e \"$o\" ] && exit 1; sips -s format jpeg \"$f\" --out \"$o\" || exit 1; done" },
]
```
