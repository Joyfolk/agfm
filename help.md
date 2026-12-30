# agfm keys

Digits work as function keys, except in a search: `5` is F5, `0` is F10.

| Key | Action |
|---|---|
| Tab | other panel; a single panel gets the second one, but not in an overlay |
| Enter, Backspace | open, go up |
| Space or Insert, `*`, Esc | select, invert, clear |
| letters or `/` | find by name |
| F2 | rename; with several files selected, edit the list of their names |
| F3 | view; for a directory: its size |
| F4 | edit |
| `!` | actions for the selected files, by their type |
| `+` | select what the other panel lacks or has in another version; files of the same size and date count as the same, directories go by name |
| F5, F6 | copy, move to the other panel; a single panel asks where. Two directories of one name can be merged |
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

The mouse works too: click, double click, wheel, the key bar. Hold Shift to select text, or turn the mouse off
with `,`.

Enter goes into an archive as into a directory, nested ones too. F3, Enter and Ctrl+Q work on its files, F5
copies them out. For a pkg use `!`, Browse the package.

A zip, tar or tar.gz can be changed, unless it lies in another archive: F5 and F6 in the other panel put files
into it, F8 deletes them from it, but not the last one. agfm writes a new archive and moves the old one to the Trash. `!`, Compress makes a new archive. Extended
attributes and Finder tags do not go into archives.

The settings are in `~/.config/agfm/config.toml`: programs and actions by file type, colors, time format.
