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
(WCAG 2.2 AA) and rejects a colour literal anywhere else, and every token, style class or
text that nothing uses.

| Token | Light | Dark | Use |
|---|---|---|---|
| `--rail` | `#f1f4f8` | `#0e131b` | sidebar; `--rail-glass` is its translucent form on macOS |
| `--page` | `#fcfdfe` | `#131923` | content |
| `--raised` | `#ffffff` | `#1d2531` | dialogs, menus, notices, fields, buttons |
| `--hover` | `#f1f4f8` | `#1a212d` | hovered row, opaque because the row actions sit on it |
| `--selected` | `#dfebfb` | `#17304f` | current or selected row, filter, tab, menu entry |
| `--line` | `#e2e6ec` | `#263040` | hairlines, progress track |
| `--line-button` | `#c3c9d2` | `#435064` | button border |
| `--line-strong` | `#7d8694` | `#7886a0` | outline of fields and checkboxes, at least 3:1 |
| `--ink` | `#131a24` | `#e9edf3` | primary text |
| `--ink-2` | `#4a5463` | `#a9b3c2` | secondary text, icons |
| `--ink-3` | `#5a6474` | `#98a3b5` | labels, hints, progress that does not move |
| `--accent` | `#1266db` | `#1266db` | fill of the primary button, switch and checkbox |
| `--accent-hover` | `#0f56bb` | `#0f5ac3` | hovered primary button |
| `--on-accent` | `#ffffff` | `#ffffff` | text on `--accent` and `--danger-fill` |
| `--accent-ink` | `#0b52b8` | `#7db6ff` | focus outline, running progress, graph, text actions |
| `--accent-tint` | `#e2edfc` | `#152a45` | update banner, information line, graph area |
| `--danger` | `#b92c2c` | `#ff8a80` | failure text and icons |
| `--danger-fill` | `#b92c2c` | `#b73a34` | destructive button |
| `--danger-tint` | `#fbeceb` | `#3a2020` | hovered destructive menu entry |
| `--warn` | `#8a5200` | `#e9b04f` | missing-file warning, armed sleep or shutdown |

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
  failed downloads is the only coloured count. The graph covers at least 20 s and has now
  at its right edge. While a sleep or shutdown is armed, a line above Settings says so and
  can cancel it.
- The list has one 36 px header. It holds the column labels, and with a selection the bulk
  actions replace them in place, so nothing below moves.
- All and Active are grouped: Downloading, Queued, Failed, Paused, Completed. Group
  headers are 28 px high and sticky.
- The smallest window is 820 × 500. Every control stays inside it.

## Components

- **Row.** On the grid of the header: checkbox, file, status, size. A running download is
  60 px high, because it has a progress bar as wide as the row on a second line, with the
  percentage under the size. Every other row is one line of 44 px. The status column gives
  what the group header does not: speed and time left, why and when a retry comes, the
  percentage reached, the day it finished, or the failure. Row actions appear on hover, on
  focus and on the current row, over the size. A failure takes the place of the size too,
  because its reason is long. In a list narrower than 720 px the size joins the status and
  two actions stay visible.
- **Progress.** A native `<progress>`, 4 px high, only on running rows, and indeterminate
  when the size is unknown.
- **Long lists.** Only the rows near the viewport and the current row exist. The height of
  a row follows from its status alone (`heightOf` in `TaskList.tsx` and `.row` in the
  styles state it), so every place is known without measuring. `aria-setsize` and
  `aria-posinset` give the real numbers. Progress renders only its own row, and rows never
  animate to a new place.
- **Buttons.** 32 px, or 28 px when small. A dialog has at most one primary button. Ghost
  buttons have no border and are for toolbars and rows.
- **Fields.** 32 px with a `--line-strong` outline and a visible label. The focus outline
  is 2 px of `--accent-ink`, here and everywhere else.
- **Menu.** One primitive for the header and the rows: arrow keys, Home, End, type-ahead,
  Escape, and Tab to close. It stays inside the window and gives the focus back. A choice
  that lasts, such as what happens when the queue finishes, is a labelled group of radio
  entries.
- **Dialog.** A native `<dialog>` with a plain dim backdrop, a title, a scrolling body and
  a fixed footer. When the element that had the focus is gone, the focus goes to the current
  row, or else to the search.
- **Notices.** One stack, bottom right: at most three messages and one clipboard offer.
  Errors and offers stay until dismissed. Other messages leave after 4 s and wait while
  hovered, focused, behind a dialog, or while the window is in the background.
- **Several links.** All are added in one call, with a count while it runs. Afterwards the
  dialog lists only the refused ones, editable and each with its reason. With none it
  closes. If it was closed meanwhile, a notice leads back to them until they were seen.
  Links that the service did not take stay in the form until they are sent or given up. A
  link that arrives during the call opens as a new download after it, or is offered in a
  notice if the dialog is closed by then.
- **Cursor.** It follows a download that moves to another group nearby by itself. When the
  user pauses, resumes or retries one, or a download leaves the view or moves far, it stays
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
