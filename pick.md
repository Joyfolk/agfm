agfm pick: ask the user to choose files. Prints the chosen paths, one per line.

  agfm pick [OPTIONS] [START]

The user gets a panel over the session, chooses, and the command returns. It waits as long as the user
needs, so an agent should run it in the background or give --timeout. The caller learns only what the user
chose; nothing can be selected in this window from outside, and it changes no files.

Options:
  --title TEXT     what the files are for; shown above the list
  --type T         any (default), file or dir
  --match PATTERN  show only files with such names, '*.pdf'; directories stay visible
  --one            exactly one
  --session ID     over which agterm session. Default: the current one
  --size N         percent of the session, default 85
  --timeout SEC    give up and close the window. Default: wait
  --json           {"paths": [...], "cancelled": false}
  -0               end paths with NUL instead of a newline, for names with newlines

Keys: Enter opens a directory; on a file it finishes the choice. Space marks, also in several
directories; 5 finishes with the marked files, or with the one under the cursor. 3 shows the file, Backspace goes up, 0 cancels.

Exit codes: 0 chosen, 1 error or timeout, 2 wrong usage, 3 the user cancelled.
