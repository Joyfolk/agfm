# agfm for agents

agfm shows files to the user in two panels of an agterm session. You can open it, move it to a place, select
files and turn the preview on, and read what the user has selected. Everything that changes files or settings
or starts programs is done by the user, in the panel. Do not look for a way around this; ask the user.

```sh
id=$(agfm open --no-select ~/Downloads ~/projects)   # in the background; prints the session id
agfm cd ~/Downloads/report.zip/ --session $id        # into an archive
agfm select '*.pdf' --session $id                    # the user can now press F5 to copy them out
agfm cd ~/projects/x/plot.png --session $id          # the cursor goes on the file
agfm preview on --session $id                        # the other panel shows it
agfm state --session $id --json                      # path, cursor, selection
```

To get files from the user, ask them to choose. It opens a window over your session and prints the paths:

```sh
agfm pick --title "Which reports to compare?" --type file --match '*.pdf' ~/Documents
```

Run it in the background or with `--timeout`: the user may take minutes. Exit code 3 means they cancelled; do
not ask again without a reason. A chosen path says nothing about your right to read the file.

- Give `--session` to the commands for an open panel: without it they go to the current session or the only open agfm.
- `cd` clears the selection.
- `open` without `--no-select` switches the user to the new session. Do that only when they asked to see it.
- `state` leaves out what only a pattern matched, and the name under a cursor that nobody has placed: agfm does not list directories for you.
- Paths are for `open`, `cd` and `pick`; the other commands take names in the current directory of the panel.
- The settings: `agfm help config`. Changing the config file needs the user's request, because it holds commands
  that run on their behalf.
