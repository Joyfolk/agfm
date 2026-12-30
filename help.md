# agfm keys

Digits work as function keys, except in a search: `5` is F5, `0` is F10.

| Key | Action |
|---|---|
| Tab | other panel; a single panel gets the second one, but not in an overlay |
| Enter, Backspace | open, go up |
| Space or Insert, `*`, Esc | select, invert, clear |
| letters or `/` | find by name |
| F2 | rename |
| F3 | view; for a directory: its size |
| F4 | edit |
| `!` | actions for the selected files, by their type |
| F5, F6 | copy, move to the other panel; a single panel asks where |
| F7, F8 | new directory, move to the Trash |
| F9 | recent directories, or type a path |
| F10 | quit both panels |
| `,` | columns, hidden files, key bar |
| `;` | sorting of this panel |
| `.` | show or hide hidden files |
| `~`, `=` | home; open this directory in the other panel |
| Ctrl+Q or Shift+F3 | the other panel shows the file under the cursor, pictures, PDF and video included; Tab goes there, arrows scroll it, Esc ends it. A single panel shows it itself |
| Ctrl+E or F12 | edit the settings; they apply when the editor closes |
| Ctrl+U | swap the panels |
| Ctrl+O | scratch shell, Cmd+J hides it |
| Ctrl+D | turn this panel into a shell in its directory; `agfm` there turns it back |

Enter goes into an archive as into a directory, nested ones too. It is read-only: F3, Enter and Ctrl+Q
work on its files, F5 copies them out. For a pkg use `!`, Browse the package.

The settings are in `~/.config/agfm/config.toml`: programs and actions by file type, colors, time format.
