---
name: agfm
description: 'Ask the user to choose files or directories in a panel (agfm pick), or show them files in the agfm two-panel file manager inside agterm. Use when you need files from the user and do not know the paths, or when the user says "let me pick the files", "ask me which files", "show me this directory", "open agfm", "open the file manager", "дай выбрать файлы", "спроси, какие файлы", "покажи каталог", "открой файловый менеджер". Also for changing the settings of agfm. Works only in an agterm session.'
---

# agfm

agfm is a two-panel file manager on top of agterm. You can open it, navigate, select, turn the preview on and
read the selection. The user does everything that changes files.

Check first that `command -v agfm` succeeds, and that `$AGTERM_SESSION_ID` or `$AGT_SESSION_ID` is set or you know a session id to give with
`--session`. Otherwise ask for paths in the chat.

## Ask the user for files

```sh
agfm pick --title "Which reports to compare?" --type file --match '*.pdf' --timeout 600 --json ~/Documents
```

- The window opens over your session. The command waits for the user, so run it in the background, or give your
  tool a timeout longer than `--timeout`.
- Say in `--title` what the files are for: it is all the user sees. Also tell the user in the chat that the window
  is open.
- `--one` for exactly one; `--type file|dir|any`.
- Output: `{"paths": [...], "cancelled": false}`. Exit code 3: the user cancelled. Do not ask again without a reason.
- Use it when the user asks to choose. Otherwise do not, if they have named the files or you can find them yourself.
- A chosen path does not give you permission to read the file.

## Show files to the user

```sh
id=$(agfm open --no-select ~/projects/x)          # prints the session id
agfm cd ~/projects/x/plot.png --session "$id"     # the cursor goes on the file
agfm preview on --session "$id"                   # the other panel shows it
agfm select '*.log' --session "$id"               # the user decides what to do with them
agfm state --session "$id" --json                 # path, cursor, selection
```

`state` gives what the user has marked and what you marked by exact name. It does not tell what a pattern matched, and
the cursor may be empty when nobody has put it there: agfm is not a way to list directories you cannot read.

If a sandbox blocks agfm (it needs agterm's socket and `~/Library/Caches/agfm`), ask for permission to run that command
outside it. Do not ask to open the directory to the sandbox.

Omit `--no-select` only when the user asked to see it now: it switches them to the new session.

## Limits

There are no commands to copy, move, delete, open files or change settings, on purpose. Do not go around this by
typing into the panel with `agtermctl`. Select the files and let the user press the key.

## More

`agfm help agents` has the commands and the options of `pick`, `agfm help` those of `open`. For settings, read `agfm help config`, edit the file only when the
user asked for it, then run `agfm config check`.
