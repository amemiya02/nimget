# NimGet visual design: Daylight departure board

The visual system for the desktop app (`app/frontend`) and the browser extension
(`extension/popup.css`). The root `DESIGN.md` is the engineering contract; this file
covers only how NimGet looks and moves. Product facts live in the root `PRODUCT.md`.

## Idea

The queue reads like a departures board: what is leaving now, what is waiting, and
when each file arrives. Users glance at the window and leave, so every row answers
the same questions in fixed columns: status, file, progress (with time left under
the bar), and speed. Warm stone and graphite carry everything; one teal accent
marks what is moving. Status colours appear only on status.

## Colour

Tokens live in `src/styles.css` on `:root`. Dark values are defined twice, under
`prefers-color-scheme: dark` (system) and `:root[data-theme="dark"]` (explicit
choice). The extension uses the same values through `light-dark()`.

| Token | Light | Dark | Job |
|---|---|---|---|
| `--bg` | `#f9f8f6` | `#161719` | content pane |
| `--sidebar` | `#f1efeb` | `#111214` | navigation rail |
| `--surface` / `--raised` | `#fdfcfa` | `#1c1d20` / `#232428` | cards, dialogs, menus |
| `--text` / `--text-2` / `--text-3` | `#1c1b18` / `#56534c` / `#68645c` | `#ecedee` / `#a9acb2` / `#8b8e95` | primary, secondary, quiet text (all ≥ 4.5:1 on `--bg` and `--selected`) |
| `--border` / `--border-strong` | `#e5e2dc` / `#d3cfc7` | `#2a2c30` / `#3a3c41` | hairlines, control outlines |
| `--selected` / `--row-hover` | `#ebe8e2` / `#f2f0ec` | `#24262a` / `#1c1d20` | solid row states (actions sit on them) |
| `--accent` | `#0f7b6c` | `#4cbfaa` | primary buttons, progress, focus, running |
| `--accent-text` / `--accent-soft` | `#0b6a5d` / `#e2f1ed` | `#6fd3c1` / teal 14% | running tag, speed figures |
| `--green` / `--red` / `--amber` | `#2f6f37` / `#c42d2d` / `#965a00` | `#86d095` / `#ff8077` / `#f0b350` | completed, failed, high priority |

No surface is pure white or black. Chrome is neutral; the accent never decorates:
icon tiles in empty states, dialogs, and the clipboard card stay neutral, and only
status tones (failed, warning, done) tint theirs. Native controls pick up the palette
through `accent-color`, `scrollbar-color`, `caret-color`, and `::selection`.

## Type

Geist Variable (SIL OFL, bundled from `@fontsource-variable/geist`), falling back
to Segoe UI Variable / SF and then PingFang SC or Microsoft YaHei for Chinese.
The extension uses the system stack to stay small.

| Role | Size / weight |
|---|---|
| Body, rows | 13.5px / 400–550 |
| Secondary, notes, tags | 12–12.5px |
| Page title | 19px / 650, -0.02em |
| Dialog title | 16px / 650 |
| Board figure (total speed) | 28px / 650, -0.03em |

Every figure (bytes, speed, time, counts) uses `font-variant-numeric: tabular-nums`.
Monospace (system `ui-monospace`) for URLs, cURL text, the pairing code, version
strings, and the board's column labels (10.5px, uppercase, +0.06em).

## The board

- One CSS grid serves the column labels and every row (`.task-columns`, `.row`).
- `.list` is a size container. At 720px and wider, rows lay out as
  `checkbox · status · file · progress/arrival · speed · size`; narrower, each row
  stacks name, bar, and a facts line. DOM order never changes, so each text exists
  once (tests rely on it) and `.row-facts` switches to `display: contents`.
- Status is a small square-cornered tag (`--r-sm`): filled dot for running,
  completed, and failed; a ring for queued and paused.
- Progress is a native `<progress>` labelled by the file name, styled through
  `::-webkit-progress-value` / `::-moz-progress-bar`; unknown sizes use the
  indeterminate state, slowed under reduced motion.
- Hover, focus, or selection swaps the size figure for quick actions, which sit on
  a solid background and may extend left over the speed cell.

## Components

- Radii: 5px (`--r-sm`), 7px (`--r`), 10px (`--r-lg`, dialogs, menus, cards). Nothing
  rounder, except progress tracks and switches.
- Hierarchy comes from hairlines and surface steps. Shadows only lift floating
  layers (menus, toasts, dialogs) and stay tight. No backdrop blur in content; the
  macOS window translucency behind the sidebar is the platform's, not ours.
- Buttons 32px, radius 7px; primary is teal, danger red; small 28px. Pressing
  drops a button 1px, with no transition.
- Fields 34px with a teal focus ring (`0 0 0 3px --accent-ring`).
- `<select>` opts into `appearance: base-select` where supported, with a themed
  picker; elsewhere a native select with a drawn chevron.
- Dialogs are native `<dialog>` opened with `showModal()`. Entry fades with
  `@starting-style`; the small rise runs only without reduced motion.
- Menus keep their ARIA menu roles; hover and focus use `--selected`, and
  destructive items tint red instead of filling.

## Motion

150–200ms state transitions on `cubic-bezier(0.16, 1, 0.3, 1)`. Progress fills
ease to their new width. No decorative pulses. `prefers-reduced-motion` cuts
durations to near zero.
