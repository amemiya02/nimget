# NimGet visual design

This file covers how the desktop app (`app/frontend`) looks and moves. The browser
extension (`extension/popup.css`) copies the colour tokens. The root `DESIGN.md` is the
engineering contract, and product facts live in the root `PRODUCT.md`.

## Principles

- Glanceable first. Running downloads come first, and every row answers the same
  questions in the same columns.
- Quiet by default. Structure comes from hairlines, alignment and type weight.
- Colour appears only where something moves or where the user must act.
- Each fact is stated once. A row gives its status in words, not also as a badge, a tint
  and an edge bar.

## Tokens

`src/styles.css` is the single source. Colours exist only in its two token blocks.
`theme.ts` resolves the theme into `data-resolved-theme`, because WKWebView on macOS 13
has no `light-dark()`. `tests/styles.spec.ts` checks the contrast of the pairs in use
(WCAG 2.2 AA) and rejects a colour literal anywhere else.

| Token | Light | Dark | Use |
|---|---|---|---|
| `--rail` | `#f3f2ef` | `#131416` | sidebar; `--rail-glass` is its translucent form on macOS |
| `--page` | `#fbfaf9` | `#18191c` | content |
| `--raised` | `#ffffff` | `#222429` | dialogs, menus, notices, fields, buttons |
| `--hover` | `#f3f2ef` | `#1f2124` | hovered row, opaque because the row actions sit on it |
| `--selected` | `#e3efec` | `#1c312d` | current or selected row, filter, tab, menu entry |
| `--line` | `#e7e5e0` | `#2a2c31` | hairlines, progress track |
| `--line-button` | `#c9c8c4` | `#484b52` | button border |
| `--line-strong` | `#88847b` | `#767a83` | outline of fields and checkboxes, at least 3:1 |
| `--ink` | `#1b1a18` | `#eceded` | primary text |
| `--ink-2` | `#55524c` | `#a8abb1` | secondary text, icons |
| `--ink-3` | `#6a675f` | `#9196a0` | labels, hints, progress that does not move |
| `--accent` | `#0d7a6b` | `#12806f` | fill of the primary button, switch and checkbox |
| `--accent-hover` | `#0a665a` | `#0f7060` | hovered primary button |
| `--on-accent` | `#ffffff` | `#ffffff` | text on `--accent` and `--danger-fill` |
| `--accent-ink` | `#0a6558` | `#5fcfbb` | focus outline, running progress, graph, text actions |
| `--accent-tint` | `#e3f0ed` | `#17302c` | update banner, information line, graph area |
| `--danger` | `#b92c2c` | `#ff8a80` | failure text and icons |
| `--danger-fill` | `#b92c2c` | `#b73a34` | destructive button |
| `--danger-tint` | `#fbeceb` | `#3a2020` | hovered destructive menu entry |
| `--warn` | `#8a5200` | `#e9b04f` | missing-file warning |
| `--warn-tint` | `#fbf1e0` | `#33291a` | background for a warning, not used yet |

`--dim`, `--shadow-menu`, `--shadow-dialog` and `--chevron` also differ by theme.

| Scale | Values |
|---|---|
| Space | 4, 8, 12, 16, 24, 32 px |
| Type | 11 minor labels, 12 notes and labels, 13 body and rows, 15 dialog titles, 18 page title, 24 total speed |
| Weight | 400, 550, 650 |
| Radius | `--r-field` 4 px, `--r` 6 px (buttons, notices), `--r-dialog` 10 px (dialogs, menus) |
| Motion | `--state` 120 ms, `--entry` 180 ms, one easing |

The typeface is Geist Variable (SIL OFL, bundled), then the system face, with PingFang SC
or Microsoft YaHei for Chinese. Changing figures use tabular numerals. The monospaced
face is for links, paths and codes.

## Layout

- The sidebar is 208 px wide. Its controls keep their height and only the filters scroll.
  In a window lower than 600 px the total speed is one line without a graph. The count of
  failed downloads is the only coloured count.
- The list has one 36 px header. It holds the column labels, and with a selection the bulk
  actions replace them in place, so nothing below moves.
- All and Active are grouped: Downloading, Queued, Failed, Paused, Completed. Group
  headers are 28 px high and sticky.
- The smallest window is 820 × 500. Every control stays inside it.

## Components

- **Row.** 48 px high, on the grid of the header: checkbox, file, progress, speed, time,
  size. The file column stops at 720 px and progress takes the rest. The note under the
  name states the status once, then the facts. Row actions appear on hover, focus and
  selection, on the row's own background over time and size. In a list narrower than
  720 px, speed, time and size move into the note and two actions stay visible.
- **Progress.** A native `<progress>`, 4 px high: accent while running, neutral otherwise,
  indeterminate when the size is unknown, and absent on completed rows.
- **Long lists.** 100 rows are mounted, and more follow on scrolling or by keyboard.
  Progress renders only its own row, and rows never animate to a new place.
- **Buttons.** 32 px, or 28 px when small. A dialog has at most one primary button. Ghost
  buttons have no border and are for toolbars and rows.
- **Fields.** 32 px with a `--line-strong` outline and a visible label. The focus outline
  is 2 px of `--accent-ink`, here and everywhere else.
- **Menu.** One primitive for the header and the rows: arrow keys, Home, End, type-ahead,
  Escape, and Tab to close. It stays inside the window and gives the focus back.
- **Dialog.** A native `<dialog>` with a plain dim backdrop, a title, a scrolling body and
  a fixed footer. When the element that had the focus is gone, the focus goes to the current
  row, or else to the search.
- **Notices.** One stack, bottom right: at most three messages and one clipboard offer.
  Errors and offers stay until dismissed. Other messages leave after 4 s and wait while
  hovered, focused, behind a dialog, or while the window is in the background.
- **Cursor.** It follows a download that moves to another group by itself. When the user
  pauses, resumes or retries one, or a download leaves the view, the cursor stays in place
  and takes the nearest row, so several can be handled in turn. The focus goes along, and
  to the search only when no row is left. The list scrolls to it only after the user's own
  action, because they may be reading elsewhere.
- **States.** Loading shows six skeleton rows and no count. A stopped service replaces the
  list with what to do and the error text. "No downloads yet" appears only for a queue
  that is loaded and empty.
- **Settings.** Theme and language preview at once and revert on Cancel. Everything else
  waits for Save, because a half-typed proxy would stop running transfers.

Shadows belong to floating layers only. There are no gradients, glows, pulses or blurred
backdrops; the translucent sidebar on macOS is the window's own material. With
`prefers-reduced-motion`, durations are close to zero and the indeterminate bar is slow.
