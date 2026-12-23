# NimGet brand guide

The mark is a kingfisher in a dive: it goes straight in and comes up with the catch. Its
bill is the download arrow. All vector sources are in `app/branding/`.

## Files

| Path | Use |
|---|---|
| `nimget.svg` | App icon, 1024 × 1024: Dock, taskbar, installer |
| `tray-template.svg` | macOS menu bar glyph: one colour, the eye is a hole |
| `kit/masters/` | Source of each version |
| `kit/symbol/` | The bird alone, plus favicons and web app icons |
| `kit/horizontal/`, `kit/stacked/` | Bird and name, with transparent PNGs |
| `kit/wordmark/` | Name alone |

Every SVG is plain filled paths, without text, strokes, clips or filters.

Which version to use:

- **Light background:** `color`. Its throat is Sky, because a white one would disappear.
- **Dark background:** `kit/horizontal/nimget-horizontal-dark` or
  `kit/masters/nimget-symbol-dark.svg`, with lighter blues and a pale bill. For the stacked
  logo and the name alone, use `white`.
- **One colour:** `black`, `white` or `mono-1266db`.
- **Photo or busy background:** the app icon, which brings its own tile.
- **32 px and smaller:** `nimget-app-icon-small.svg` or `nimget-symbol-small.svg`. They have a
  larger eye without a pupil, a heavier bill, and no wing or throat.

## Colours

| Name | Hex | Use |
|---|---|---|
| Kingfisher blue | `#1266DB` | Head and back; the accent of the interface in both themes |
| Wing blue | `#0A46A3` | Folded wing |
| Breast orange | `#FF8534` | Belly; logo only |
| Sky | `#D9EBFF` | App icon tile |
| Bill navy | `#0B1F3F` | Bill and pupil |
| White | `#FFFFFF` | Throat and eye |

On dark backgrounds: blue `#4C9BFF`, wing `#2B78E4`, orange `#FF8E45`, bill `#E8F0FB`.
The name is `#131A24` on light and `#E9EDF3` on dark.

Orange stays out of the interface. Red and amber already mean failure and warning there, and
orange sits between them. The interface tokens are in `app/frontend/DESIGN.md`.

## Space and size

- Keep a clear space of a quarter of the bird's height on every side.
- Smallest width: 96 px for the horizontal logo, 72 px for the stacked logo, 16 px for the icon.

## Type

The name is outlined from Geist at weight 650 (SIL Open Font License). Use the files; do not
retype it. The interface typeface is described in `app/frontend/DESIGN.md`.

## Do not

- Stretch, rotate, mirror or recolour the bird. The bill always points down and to the right.
- Add shadows, outlines, glows or gradients.
- Change the spacing between the bird and the name.
- Scale the detailed drawing down to 32 px or less.

## Exports

Render these again when a master changes.

| File | Size |
|---|---|
| `app/build/appicon.png` | 1024 |
| `app/build/windows/icon.ico` | 16, 32, 48, 64, 128, 256 (32-bit BMP) |
| `app/build/darwin/icons.icns` | 16 to 1024 |
| `app/frontend/public/nimget.png` | 64, small drawing (shown at 24) |
| `app/icons/tray.png` | 32 |
| `app/icons/tray-template.png` | 88 |
| `extension/icons/icon-{16,32,48,128}.png` | as named |

At 16 to 64 px the eye is moved onto the pixel grid, by less than one pixel.

No trademark or similar-logo search has been done for this mark.
